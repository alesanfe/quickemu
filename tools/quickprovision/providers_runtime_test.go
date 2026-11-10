// providers_extra_test.go — offline coverage of the mainstream-OS
// providers: autounattend/preseed/desktop-autoinstall rendering,
// provider selection per catalog OS, completion modes, interactive
// step trimming and the serial-marker wait.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// --- inference + metadata ----------------------------------------------
func TestSeedServerDoneEndpoint(t *testing.T) {
	dir := t.TempDir()
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	// GET on /done is rejected — only the webhook POST may mark.
	if resp, err := http.Get(fmt.Sprintf(
		"http://127.0.0.1:%d/done", port)); err != nil || resp.StatusCode == 204 {
		t.Fatalf("GET /done must not mark: %v %v", resp.StatusCode, err)
	} else {
		resp.Body.Close()
	}
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/done", port),
		"application/json", strings.NewReader(`{"status":"ok"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /done rc=%d", resp.StatusCode)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".install-done"))
	if err != nil || !strings.Contains(string(b), "ok") {
		t.Fatalf("marker file: %v %s", err, b)
	}
}

func TestSerialTapWrite(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("unix sockets unsupported")
	}
	defer l.Close()
	got := make(chan string, 1)
	go func() {
		c, _ := l.Accept()
		b := make([]byte, 64)
		n, _ := c.Read(b)
		got <- string(b[:n])
	}()
	tap := &serialTap{}
	if err := tap.write("x"); err == nil {
		t.Fatal("write with no conn must fail")
	}
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	tap.set(c)
	if err := tap.write("hello\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		if s != "hello\n" {
			t.Fatalf("got %q", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("write never received")
	}
	tap.set(nil)
	if err := tap.write("x"); err == nil {
		t.Fatal("write after disconnect must fail")
	}
}

// --- preseed prepare: ISO layout + http server ---------------------------

// TestExtractBootfilesDebianLayout builds a fake netinst ISO (the
// d-i kernel lives under install.amd/) and extracts from it — the
// path the preseed provider's prepare takes.
func TestExtractBootfilesDebianLayout(t *testing.T) {
	dir := t.TempDir()
	kdir := filepath.Join(dir, "src", "install.amd")
	os.MkdirAll(kdir, 0o755)
	for _, n := range []string{"vmlinuz", "initrd.gz"} {
		os.WriteFile(filepath.Join(kdir, n), []byte(n+"-data"), 0o644)
	}
	iso := filepath.Join(dir, "netinst.iso")
	if err := writeFilesISO(iso, "d-i", map[string]string{
		"/install.amd/vmlinuz":   filepath.Join(kdir, "vmlinuz"),
		"/install.amd/initrd.gz": filepath.Join(kdir, "initrd.gz"),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := extractBootfiles(iso, "install.amd", dir,
		[]string{"vmlinuz", "initrd.gz"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"vmlinuz", "initrd.gz"} {
		b, err := os.ReadFile(got[n])
		if err != nil || string(b) != n+"-data" {
			t.Fatalf("%s: %v", n, err)
		}
	}
}

// TestSeedHTTPServer: the loopback file server a d-i guest reaches
// via slirp's 10.0.2.2 gateway.
func TestSeedHTTPServer(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "preseed.cfg"), []byte("d-i x"), 0o644)
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if port <= 0 {
		t.Fatal("port")
	}
	// Serve check via the HTTP client against loopback.
	r, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/preseed.cfg")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil || string(b) != "d-i x" {
		t.Fatalf("fetch: %q %v", b, err)
	}
}

// --- serial-marker completion -------------------------------------------

func TestAwaitSerialMarker(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = dir
	os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("boot noise\ncurtin: Installation finished.\n"), 0o644)
	if r.e == nil {
		r.e = newEmitter("t", "vm", dir, dir, true)
	}
	// Marker present → immediate match; no pidfile → waitPIDGone is nil.
	if err := r.awaitSerialMarker(context.Background(),
		`Installation (finished|complete)`, 30*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestAwaitSerialMarkerTimeout(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = dir
	if r.e == nil {
		r.e = newEmitter("t", "vm", dir, dir, true)
	}
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte("booting\n"), 0o644)
	err := r.awaitSerialMarker(context.Background(),
		"never-matches", 1500*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "not seen") {
		t.Fatalf("expected marker timeout, got %v", err)
	}
}

// --- guix / netbsd renderers -------------------------------------------

// --- ISO/newc helpers ---------------------------------------------------

func TestPadTo(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("abc")
	padTo(&b, 4)
	if b.Len() != 4 {
		t.Fatalf("padTo len=%d want 4", b.Len())
	}
	padTo(&b, 4) // already aligned — no-op
	if b.Len() != 4 {
		t.Fatalf("aligned padTo len=%d", b.Len())
	}
}

func TestWriteNewcEntry(t *testing.T) {
	var b bytes.Buffer
	writeNewcEntry(&b, "cmdline.txt", []byte("quiet"), 0o644)
	out := b.String()
	if !strings.HasPrefix(out, "070701") {
		t.Fatal("missing newc magic")
	}
	if !strings.Contains(out, "cmdline.txt\x00") {
		t.Fatal("missing NUL-terminated name")
	}
	if !strings.HasSuffix(strings.TrimRight(out, "\x00"), "quiet") {
		t.Fatalf("missing data payload: %q", out[len(out)-16:])
	}
	if b.Len()%4 != 0 {
		t.Fatalf("newc entry not 4-aligned: %d", b.Len())
	}
}

func TestAlpineRelease(t *testing.T) {
	for in, want := range map[string]string{
		"/x/alpine-virt-3.22.7-x86_64.iso":  "v3.22",
		"alpine-standard-3.19.1-x86_64.iso": "v3.19",
		"alpine.iso":                        "latest-stable",
	} {
		if got := alpineRelease(in); got != want {
			t.Fatalf("alpineRelease(%q)=%q want %q", in, got, want)
		}
	}
}

func TestListISODirMissing(t *testing.T) {
	if _, err := listISODir("/nonexistent.iso", "boot"); err == nil {
		t.Fatal("expected error for missing ISO")
	}
	if _, err := alpineKernelFlavor("/nonexistent.iso"); err == nil {
		t.Fatal("expected error for missing ISO")
	}
}

// --- fetchFile / run resume ---------------------------------------------

func TestFetchFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.Error(w, "nope", http.StatusNotFound)
			return
		}
		w.Write([]byte("payload"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	dest := filepath.Join(dir, "f.bin")
	if err := fetchFile(srv.URL+"/ok", dest); err != nil {
		t.Fatalf("fetchFile: %v", err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "payload" {
		t.Fatalf("content=%q", b)
	}
	if err := fetchFile(srv.URL+"/missing", dest); err == nil {
		t.Fatal("404 must error")
	}
}

func TestLatestUnfinishedRun(t *testing.T) {
	dir := t.TempDir()
	if _, err := latestUnfinishedRun(dir); err == nil {
		t.Fatal("empty dir must error")
	}
	// Two runs: older running, newer completed → the running one wins.
	qp := filepath.Join(dir, ".quickprovision")
	for _, r := range []struct {
		id     string
		status string
	}{
		{"run-a", "running"},
		{"run-b", "completed"},
	} {
		rd := filepath.Join(qp, r.id)
		os.MkdirAll(rd, 0o755)
		b, _ := json.Marshal(runState{RunID: r.id, Profile: "p.conf", Status: r.status})
		os.WriteFile(filepath.Join(rd, "state.json"), b, 0o644)
	}
	st, err := latestUnfinishedRun(dir)
	if err != nil || st.RunID != "run-a" {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

// --- misc edges ----------------------------------------------------------

func TestExtractCandidatesSkipsShort(t *testing.T) {
	// Candidate lists shorter than [dir, file...] are skipped; with no
	// usable candidate the result is (nil, nil).
	got, err := extractCandidates("x.iso", t.TempDir(), [][]string{{"boot"}})
	if got != nil || err != nil {
		t.Fatalf("got=%v err=%v", got, err)
	}
}

func TestWatchHostDiskDisabled(t *testing.T) {
	t.Setenv("QE_MIN_HOST_FREE_MB", "0")
	r := &runCtx{workdir: t.TempDir()}
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { r.watchHostDisk(ctx, cancel); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("disabled watchdog must return promptly")
	}
}

// --- serial steering (offline) ------------------------------------------

// driveSerialScript's resume short-circuit: serial.log already shows
// the install command → it should wait for poweroff, not re-send.
func TestDriveSerialScriptResume(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("curl -sf http://10.0.2.2:9/install.sh | sh\n"), 0o644)
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p}
	// No <vm>.pid file → waitPIDGone returns nil immediately.
	if err := driveSerialScript(context.Background(), r,
		serialPrompt{prompt: "# "}); err != nil {
		t.Fatalf("resume: %v", err)
	}
}

// The full send path: prompt present in serial.log, serial tap on a
// net.Pipe — the guest-visible command must carry install.sh.
func TestDriveSerialScriptSendsInstallCmd(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte("~ # "), 0o644)
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	tap := &serialTap{}
	tap.set(c1)
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, ser: tap, artPort: 4242}
	errCh := make(chan error, 1)
	go func() {
		errCh <- driveSerialScript(context.Background(), r, serialPrompt{prompt: "#"})
	}()
	got := make([]byte, 256)
	c2.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, err := c2.Read(got)
	if err != nil {
		t.Fatalf("serial read: %v", err)
	}
	cmd := string(got[:n])
	if !strings.Contains(cmd, "install.sh | sh") || !strings.Contains(cmd, "4242") {
		t.Fatalf("guest cmd %q lacks install.sh/port", cmd)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("driveSerialScript: %v", err)
	}
}

func TestSerialTapDisconnected(t *testing.T) {
	tap := &serialTap{}
	if err := tap.write("x"); err == nil {
		t.Fatal("nil conn must error, not silently drop")
	}
}
