// proxmox_ai_test.go — acquisition layer for proxmox-auto-install-
// assistant: cache resolution, PATH/cache/binary discovery order,
// .deb pool resolution with dist fallback, transport error matrix
// and the prepare-iso argument contract (fake binaries, no network).
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// ---- stub helpers ---------------------------------------------------------

func stubProxmoxAIEnv(t *testing.T) {
	t.Helper()
	saved := struct {
		bin   string
		cache string
		cli   *http.Client
		dists []string
	}{proxmoxAIBinPath, proxmoxAICacheDir, proxmoxAIHTTPClient, proxmoxAIDebDists}
	proxmoxAIBinPath = ""
	proxmoxAICacheDir = ""
	proxmoxAIHTTPClient = &http.Client{Timeout: 10 * time.Second}
	proxmoxAIDebDists = []string{"trixie", "bookworm"}
	t.Cleanup(func() {
		proxmoxAIBinPath = saved.bin
		proxmoxAICacheDir = saved.cache
		proxmoxAIHTTPClient = saved.cli
		proxmoxAIDebDists = saved.dists
	})
}

// rewriteTransport points every request at target — the pool URLs
// are hardcoded to download.proxmox.com, so tests reroute the whole
// client at an httptest server instead of touching DNS.
type rewriteTransport struct{ target *url.URL }

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r2 := req.Clone(req.Context())
	r2.URL.Scheme = rt.target.Scheme
	r2.URL.Host = rt.target.Host
	r2.Host = rt.target.Host
	return http.DefaultTransport.RoundTrip(r2)
}

// failTransport refuses every request instantly — tests that must
// reach the fetch path without touching the real Proxmox pool use
// it instead of depending on network reachability.
type failTransport struct{}

func (failTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("offline test transport")
}

func clientFor(t *testing.T, srv *httptest.Server) *http.Client {
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: rewriteTransport{target: u},
	}
}

func writeExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// ---- proxmoxAICache ---------------------------------------------------------

func TestProxmoxAICacheOverride(t *testing.T) {
	stubProxmoxAIEnv(t)
	proxmoxAICacheDir = "/tmp/custom-ai-cache"
	if got := proxmoxAICache(); got != "/tmp/custom-ai-cache" {
		t.Fatalf("cache=%q", got)
	}
}

func TestProxmoxAICacheDefault(t *testing.T) {
	stubProxmoxAIEnv(t)
	got := proxmoxAICache()
	if !strings.Contains(got, "quickprovision") ||
		!strings.HasSuffix(got, "proxmox-auto-install-assistant") {
		t.Fatalf("unexpected cache path %q", got)
	}
}

func TestProxmoxAICacheTempFallback(t *testing.T) {
	stubProxmoxAIEnv(t)
	// No HOME and no XDG_CACHE_HOME → UserCacheDir fails → TempDir.
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	got := proxmoxAICache()
	if !strings.HasPrefix(got, os.TempDir()) {
		t.Fatalf("fallback cache=%q want under %s", got, os.TempDir())
	}
}

// ---- proxmoxAutoInstallAssistant discovery order ----------------------------

func TestProxmoxAIAssistantOverride(t *testing.T) {
	stubProxmoxAIEnv(t)
	proxmoxAIBinPath = "/nonexistent/custom-assistant"
	got, err := proxmoxAutoInstallAssistant()
	if err != nil {
		t.Fatalf("override must skip discovery: %v", err)
	}
	if got != "/nonexistent/custom-assistant" {
		t.Fatalf("got %q", got)
	}
}

func TestProxmoxAIAssistantPathHit(t *testing.T) {
	stubProxmoxAIEnv(t)
	dir := t.TempDir()
	writeExec(t, filepath.Join(dir, "proxmox-auto-install-assistant"), "#!/bin/sh\n")
	t.Setenv("PATH", dir) // PATH beats the cache
	got, err := proxmoxAutoInstallAssistant()
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(dir, "proxmox-auto-install-assistant") {
		t.Fatalf("got %q", got)
	}
}

func TestProxmoxAIAssistantCacheHit(t *testing.T) {
	stubProxmoxAIEnv(t)
	cache := t.TempDir()
	proxmoxAICacheDir = cache
	t.Setenv("PATH", t.TempDir()) // empty PATH → LookPath fails
	bin := filepath.Join(cache, "proxmox-auto-install-assistant")
	writeExec(t, bin, "#!/bin/sh\n")
	got, err := proxmoxAutoInstallAssistant()
	if err != nil {
		t.Fatal(err)
	}
	if got != bin {
		t.Fatalf("got %q", got)
	}
}

func TestProxmoxAIAssistantCacheNotExecutable(t *testing.T) {
	stubProxmoxAIEnv(t)
	cache := t.TempDir()
	proxmoxAICacheDir = cache
	t.Setenv("PATH", t.TempDir())
	// 0644 → cache file exists but is not runnable → must fall
	// through to fetch, which fails fast offline.
	os.WriteFile(filepath.Join(cache, "proxmox-auto-install-assistant"),
		[]byte("x"), 0o644)
	proxmoxAIHTTPClient = &http.Client{Transport: failTransport{}}
	if _, err := proxmoxAutoInstallAssistant(); err == nil {
		t.Fatal("non-executable cache entry must not be used")
	}
}

// ---- fetchProxmoxAIAssistant --------------------------------------------------

// proxmoxPoolServer serves the Debian pool layout: listings per
// dist, the .deb only under bookworm to exercise dist fallback.
func proxmoxPoolServer(t *testing.T, debPayload []byte) *httptest.Server {
	t.Helper()
	debName := "proxmox-auto-install-assistant_1.2.3-1_amd64.deb"
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "binary-amd64/"):
			if strings.Contains(r.URL.Path, "/trixie/") {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `<html><a href="%s">%s</a></html>`, debName, debName)
		case strings.HasSuffix(r.URL.Path, debName):
			w.Write(debPayload)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestFetchProxmoxAIAssistantFull(t *testing.T) {
	stubProxmoxAIEnv(t)
	cache := t.TempDir()
	srv := proxmoxPoolServer(t, makeTestDebb(t, []byte("#!/bin/sh\necho ai\n")))
	defer srv.Close()
	proxmoxAIHTTPClient = clientFor(t, srv)

	if err := fetchProxmoxAIAssistant(cache); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	bin := filepath.Join(cache, "proxmox-auto-install-assistant")
	st, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&0o111 == 0 {
		t.Fatal("fetched binary must be executable")
	}
	body, _ := os.ReadFile(bin)
	if !strings.Contains(string(body), "echo ai") {
		t.Fatalf("extracted payload wrong: %q", body)
	}
}

func TestFetchProxmoxAIAssistantNoDeb(t *testing.T) {
	stubProxmoxAIEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html>no debs here</html>")
	}))
	defer srv.Close()
	proxmoxAIHTTPClient = clientFor(t, srv)

	err := fetchProxmoxAIAssistant(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no .deb found") {
		t.Fatalf("err=%v", err)
	}
}

func TestFetchProxmoxAIAssistantDebDownloadFails(t *testing.T) {
	stubProxmoxAIEnv(t)
	debName := "proxmox-auto-install-assistant_1.2.3-1_amd64.deb"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "binary-amd64/") {
			fmt.Fprintf(w, `<a href="%s">x</a>`, debName)
			return
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	proxmoxAIHTTPClient = clientFor(t, srv)

	err := fetchProxmoxAIAssistant(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "download") {
		t.Fatalf("err=%v", err)
	}
}

func TestFetchProxmoxAIAssistantCorruptDeb(t *testing.T) {
	stubProxmoxAIEnv(t)
	// Listing resolves but the "deb" is not an ar archive.
	srv := proxmoxPoolServer(t, []byte("this is not a deb"))
	defer srv.Close()
	proxmoxAIHTTPClient = clientFor(t, srv)

	err := fetchProxmoxAIAssistant(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "extract") {
		t.Fatalf("err=%v", err)
	}
}

// ---- proxmoxAIGet transport matrix -------------------------------------------

func TestProxmoxAIGetStatuses(t *testing.T) {
	stubProxmoxAIEnv(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "body")
	})
	mux.HandleFunc("/notfound", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/err", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	proxmoxAIHTTPClient = srv.Client()

	body, err := proxmoxAIGet(srv.URL + "/ok")
	if err != nil || string(body) != "body" {
		t.Fatalf("200: body=%q err=%v", body, err)
	}
	if _, err := proxmoxAIGet(srv.URL + "/notfound"); err == nil ||
		!strings.Contains(err.Error(), "404") {
		t.Fatalf("404 err=%v", err)
	}
	if _, err := proxmoxAIGet(srv.URL + "/err"); err == nil ||
		!strings.Contains(err.Error(), "500") {
		t.Fatalf("500 err=%v", err)
	}
}

func TestProxmoxAIGetTimeout(t *testing.T) {
	stubProxmoxAIEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
	}))
	defer srv.Close()
	proxmoxAIHTTPClient = &http.Client{Timeout: 30 * time.Millisecond}

	if _, err := proxmoxAIGet(srv.URL); err == nil {
		t.Fatal("slow server must hit client timeout")
	}
}

func TestProxmoxAIGetEOF(t *testing.T) {
	stubProxmoxAIEnv(t)
	// Hijack and close mid-response → transport-level error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		c, _, _ := hj.Hijack()
		c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nshort"))
		c.Close()
	}))
	defer srv.Close()
	proxmoxAIHTTPClient = srv.Client()

	if _, err := proxmoxAIGet(srv.URL); err == nil {
		t.Fatal("truncated body must error")
	}
}

func TestProxmoxAIGetTLSFailure(t *testing.T) {
	stubProxmoxAIEnv(t)
	// TLS server with a self-signed cert + default client → x509 error.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "x")
	}))
	defer srv.Close()
	proxmoxAIHTTPClient = http.DefaultClient

	if _, err := proxmoxAIGet(srv.URL); err == nil ||
		!strings.Contains(err.Error(), "certificate") {
		t.Fatalf("TLS err=%v", err)
	}
}

// ---- decompressTar / extractProxmoxAIBin edges ---------------------------------

func TestDecompressTarFormats(t *testing.T) {
	payload := []byte("tar-bytes")

	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	zw.Write(payload)
	zw.Close()
	if got, err := decompressTar(gzBuf.Bytes()); err != nil ||
		!bytes.Equal(got, payload) {
		t.Fatalf("gzip: %v", err)
	}

	var zsBuf bytes.Buffer
	zsw, _ := zstd.NewWriter(&zsBuf)
	zsw.Write(payload)
	zsw.Close()
	if got, err := decompressTar(zsBuf.Bytes()); err != nil ||
		!bytes.Equal(got, payload) {
		t.Fatalf("zstd: %v", err)
	}

	if got, err := decompressTar(payload); err != nil ||
		!bytes.Equal(got, payload) {
		t.Fatalf("uncompressed passthrough: %v", err)
	}

	if _, err := decompressTar([]byte{0x1f, 0x8b, 0xff, 0xff}); err == nil {
		t.Fatal("corrupt gzip must fail")
	}
}

func TestDecompressTarXZ(t *testing.T) {
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skip("xz binary not on PATH")
	}
	var buf bytes.Buffer
	cmd := exec.Command("xz", "-zc")
	cmd.Stdin = strings.NewReader("xz-payload")
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("xz roundtrip failed: %v", err)
	}
	_ = buf
	if got, err := decompressTar(out); err != nil ||
		string(got) != "xz-payload" {
		t.Fatalf("xz: got=%q err=%v", got, err)
	}
}

func TestExtractProxmoxAIBinEdges(t *testing.T) {
	// Truncated ar: magic only, no members.
	if _, err := extractProxmoxAIBin([]byte("!<arch>\n")); err == nil {
		t.Fatal("empty ar must fail")
	}
	// Garbage input.
	if _, err := extractProxmoxAIBin([]byte("not an ar archive at all............")); err == nil {
		t.Fatal("garbage must fail")
	}
	// ar with data.tar but tar lacks the binary member.
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	tw.WriteHeader(&tar.Header{
		Name: "./usr/bin/other-tool", Mode: 0o755,
		Size: 3, Typeflag: tar.TypeReg})
	tw.Write([]byte("bin"))
	tw.Close()
	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	zw.Write(tarBuf.Bytes())
	zw.Close()
	var deb bytes.Buffer
	deb.WriteString("!<arch>\n")
	writeArMember(&deb, "data.tar.gz", gzBuf.Bytes())
	if _, err := extractProxmoxAIBin(deb.Bytes()); err == nil ||
		!strings.Contains(err.Error(), "binary not found") {
		t.Fatalf("err=%v", err)
	}
}

// ---- prepareProxmoxISO -----------------------------------------------------------

func TestPrepareProxmoxISOArgs(t *testing.T) {
	stubProxmoxAIEnv(t)
	dir := t.TempDir()

	// Fake assistant records its argv; fake xorriso satisfies LookPath.
	argsFile := filepath.Join(dir, "args.txt")
	assistant := filepath.Join(dir, "assistant.sh")
	writeExec(t, assistant, fmt.Sprintf(
		"#!/bin/sh\nprintf '%%s\\n' \"$@\" > %s\n", argsFile))
	writeExec(t, filepath.Join(dir, "xorriso"), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", dir)
	proxmoxAIBinPath = assistant

	srcISO := filepath.Join(dir, "src.iso")
	answer := filepath.Join(dir, "answer.toml")
	firstBoot := filepath.Join(dir, "firstboot.sh")
	outISO := filepath.Join(dir, "out.iso")
	for _, f := range []string{srcISO, answer, firstBoot} {
		os.WriteFile(f, []byte("x"), 0o644)
	}

	if err := prepareProxmoxISO(srcISO, answer, firstBoot, outISO, dir); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	got := string(args)
	for _, want := range []string{
		"prepare-iso", "src.iso", "--fetch-from", "iso",
		"--answer-file", "answer.toml", "--on-first-boot",
		"firstboot.sh", "--output", "out.iso", "--tmp",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("args missing %q:\n%s", want, got)
		}
	}
}

func TestPrepareProxmoxISOError(t *testing.T) {
	stubProxmoxAIEnv(t)
	dir := t.TempDir()
	assistant := filepath.Join(dir, "assistant.sh")
	writeExec(t, assistant, "#!/bin/sh\necho 'iso rewrite failed' >&2\nexit 3\n")
	writeExec(t, filepath.Join(dir, "xorriso"), "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", dir)
	proxmoxAIBinPath = assistant

	err := prepareProxmoxISO("a.iso", "b.toml", "c.sh", "d.iso", dir)
	if err == nil || !strings.Contains(err.Error(), "iso rewrite failed") {
		t.Fatalf("err=%v — stderr must surface", err)
	}
}

func TestPrepareProxmoxISOMissingXorriso(t *testing.T) {
	stubProxmoxAIEnv(t)
	proxmoxAIBinPath = "/bin/true"
	t.Setenv("PATH", t.TempDir()) // no xorriso anywhere
	if err := prepareProxmoxISO("a", "b", "c", "d", t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "xorriso") {
		t.Fatalf("err=%v", err)
	}
}

// silence unused-import warnings if helpers shift
var _ = io.Discard
var _ = net.IPv4len
