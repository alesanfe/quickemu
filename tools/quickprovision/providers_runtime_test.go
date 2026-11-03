// providers_extra_test.go — offline coverage of the mainstream-OS
// providers: autounattend/preseed/desktop-autoinstall rendering,
// provider selection per catalog OS, completion modes, interactive
// step trimming and the serial-marker wait.
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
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
