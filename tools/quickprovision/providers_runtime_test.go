// providers_runtime_test.go — offline tests of the mainstream-OS
// providers: autounattend/preseed/desktop-autoinstall rendering,
// provider selection per catalog OS, completion modes, interactive
// step trimming and the serial-marker wait.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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

// TestExtractNixosBootfiles: the installer ISO ships several kernels
// under boot/nix/store/<store-path>/ and each kernel's initrd lives in
// a *different* store dir that only shares the version extension with
// it (…-6.18.63 ↔ …-initrd-linux-6.18.63). Picking basenames
// independently could pair the LTS kernel with the newest initrd —
// assert the pair comes back version-matched.
func TestExtractNixosBootfiles(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	put := func(rel, data string) string {
		p := filepath.Join(src, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(data), 0o644)
		return p
	}
	iso := filepath.Join(dir, "nixos.iso")
	err := writeFilesISO(iso, "NIXOS", map[string]string{
		"/boot/nix/store/aaa-linux-6.18.63/bzImage":       put("k63", "kernel-6.18"),
		"/boot/nix/store/bbb-initrd-linux-6.18.63/initrd": put("i63", "initrd-6.18"),
		"/boot/nix/store/ccc-linux-7.3.4/bzImage":         put("k73", "kernel-7.3"),
		"/boot/nix/store/ddd-initrd-linux-7.3.4/initrd":   put("i73", "initrd-7.3"),
		"/isolinux/isolinux.cfg": put("cfg",
			"APPEND init=/nix/store/xxx-nixos-system/init root=fstab loglevel=4\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := extractNixosBootfiles(iso, dir)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"bzImage": "kernel-", "initrd": "initrd-"} {
		b, err := os.ReadFile(got[k])
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if !strings.HasPrefix(string(b), want) {
			t.Fatalf("%s = %q, want prefix %q", k, b, want)
		}
	}
	// both must come from the same kernel version group
	kb, _ := os.ReadFile(got["bzImage"])
	ib, _ := os.ReadFile(got["initrd"])
	if strings.HasSuffix(string(kb), "6.18") != strings.HasSuffix(string(ib), "6.18") {
		t.Fatalf("mismatched pair: %q + %q", kb, ib)
	}
	if args := nixosBootArgs(iso); !strings.Contains(args, "root=fstab") ||
		!strings.Contains(args, "init=/nix/store/") {
		t.Fatalf("boot args: %q", args)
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
	// AUT-SER-001: a real "already started" run necessarily fetched —
	// echo alone no longer counts.
	os.WriteFile(filepath.Join(dir, "http.log"),
		[]byte("2026-01-01T00:00:00Z GET /install.sh 200\n"), 0o644)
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

// AUT-SER-001: a dropped keystroke ('curl'→'ur') echoes a line that
// contains "install.sh|sh" yet never fetches — the driver must
// resend the command once, then fail fast instead of sitting at a
// shell prompt for the whole install timeout.
func TestDriveSerialScriptResendsLostCommand(t *testing.T) {
	old := seedFetchGrace
	seedFetchGrace = 300 * time.Millisecond
	defer func() { seedFetchGrace = old }()

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte(
		"root@x ~ # ur -sf http://10.0.2.2:9/install.sh | sh\n"+
			"sh: ur: command not found\nroot@x ~ # "), 0o644)
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	tap := &serialTap{}
	tap.set(c1)
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, ser: tap, artPort: 9}

	errCh := make(chan error, 1)
	go func() {
		errCh <- driveSerialScript(context.Background(), r,
			serialPrompt{prompt: `#`})
	}()
	// First wire write must be the resend — the typo'd echo does not
	// count as started (no /install.sh fetch in http.log). net.Pipe is
	// synchronous: each ser.write needs its own read.
	got := readSerial(t, c2)
	if !strings.Contains(got, "curl -sf") || !strings.Contains(got, "install.sh") {
		t.Fatalf("resend %q lacks the install command", got)
	}
	got2 := readSerial(t, c2)
	if !strings.Contains(got2, "curl -sf") {
		t.Fatalf("second wire write %q is not the resend", got2)
	}
	// Guest still never fetches → bounded failure, not a timeout.
	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "never fetched") {
			t.Fatalf("err=%v want never-fetched failure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("lost command did not fail fast")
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
	got := make([]byte, 1024)
	c2.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, err := c2.Read(got)
	if err != nil {
		t.Fatalf("serial read: %v", err)
	}
	cmd := string(got[:n])
	if !strings.Contains(cmd, "install.sh") || !strings.Contains(cmd, "4242") {
		t.Fatalf("guest cmd %q lacks install.sh/port", cmd)
	}
	if !strings.Contains(cmd, "qp-install.sh") ||
		!strings.Contains(cmd, "--speed-time") {
		t.Fatalf("guest cmd %q lacks the stall-proof fetch shape", cmd)
	}
	fakeSeedFetch(t, r)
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

// --- initramfs injection (offline, synthetic newc.gz) ---------------------

func TestInjectInitramfsFile(t *testing.T) {
	// Build a minimal gzip'd newc archive as the starting initrd.
	var arc bytes.Buffer
	writeNewcEntry(&arc, "seed", []byte("orig"), 0o444)
	writeNewcEntry(&arc, "TRAILER!!!", nil, 0)
	padTo(&arc, 512)
	dir := t.TempDir()
	initrd := filepath.Join(dir, "initrd.img")
	f, _ := os.Create(initrd)
	zw := gzip.NewWriter(f)
	zw.Write(arc.Bytes())
	zw.Close()
	f.Close()

	if err := injectInitramfsFile(initrd, "qemu-ifup",
		[]byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("inject: %v", err)
	}
	// Reopen + gunzip: the new entry and trailer must both be there.
	rf, _ := os.Open(initrd)
	zr, err := gzip.NewReader(rf)
	if err != nil {
		t.Fatalf("re-gzip: %v", err)
	}
	raw, _ := io.ReadAll(zr)
	s := string(raw)
	if !strings.Contains(s, "qemu-ifup") || !strings.Contains(s, "#!/bin/sh\n") ||
		!strings.Contains(s, "seed") || !strings.Contains(s, "orig") {
		t.Fatalf("archive missing content: %q", s)
	}
	if len(raw)%512 != 0 {
		t.Fatalf("archive not 512-padded: %d", len(raw))
	}
}

func TestInjectInitramfsFileErrors(t *testing.T) {
	if err := injectInitramfsFile("/nonexistent.img", "x", nil, 0); err == nil {
		t.Fatal("missing file must error")
	}
	bad := filepath.Join(t.TempDir(), "bad.img")
	os.WriteFile(bad, []byte("not gzip"), 0o644)
	if err := injectInitramfsFile(bad, "x", nil, 0); err == nil {
		t.Fatal("non-gzip must error")
	}
}

// --- cmdResume error paths -----------------------------------------------

// emitErr exits the process, so the error paths run in a child.
func TestCmdResumeErrors(t *testing.T) {
	if os.Getenv("QP_RESUME_SUB") == "1" {
		cmdResume(nil) // emitErr exits 1 before returning
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestCmdResumeErrors")
	cmd.Env = append(os.Environ(), "QP_RESUME_SUB=1")
	err := cmd.Run()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 1 {
		t.Fatalf("child err=%v want exit 1", err)
	}
}

// --- per-OS serial drivers (offline serial.log fixtures) ------------------

// newSerialRun builds a runCtx wired for offline serial steering: the
// prompt is pre-seeded in serial.log, the tap is a net.Pipe whose far
// end the test reads as the "guest".
func newSerialRun(t *testing.T, logSeed string) (*runCtx, net.Conn, context.Context) {
	t.Helper()
	dir := t.TempDir()
	if logSeed != "" {
		os.WriteFile(filepath.Join(dir, "serial.log"),
			[]byte(logSeed+"\n"), 0o644)
	}
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	c1, c2 := net.Pipe()
	t.Cleanup(func() { c1.Close(); c2.Close() })
	tap := &serialTap{}
	tap.set(c1)
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p, ser: tap, artPort: 1234}
	// t.Context() over context.Background(): the driver's dialog
	// goroutine must die with the test — a broken exchange otherwise
	// leaks driveInstall for the whole install-timeout window and the
	// suite's stragglers read as a hang.
	return r, c2, t.Context()
}

// fakeSeedFetch records the guest's install.sh pull in the seed
// request log — driveSerialScript verifies the fetch actually
// happened before treating the typed command as accepted (AUT-SER-001).
func fakeSeedFetch(t *testing.T, r *runCtx) {
	t.Helper()
	os.WriteFile(filepath.Join(r.artDir, "http.log"),
		[]byte("2026-01-01T00:00:00Z GET /install.sh 200\n"), 0o644)
}

func readSerial(t *testing.T, c net.Conn) string {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(20 * time.Second))
	got := make([]byte, 1024)
	n, err := c.Read(got)
	if err != nil {
		t.Fatalf("serial read: %v", err)
	}
	return string(got[:n])
}

// Every driveSerialScript-backed driver must turn a realistic prompt
// line into the fetch-and-run of install.sh.
func TestSerialDriversSharedPath(t *testing.T) {
	drivers := []struct {
		name    string
		d       serialDriver
		logLine string
		marker  string // doneMarker the fake guest must echo post-fetch
	}{
		{"arch", &archPacstrap{}, "root@archiso ~ #", ""},
		{"calculate", &calculateClinstall{}, "root@cllive ~]#", ""},
		{"gentoo", &gentooStage3{}, "livecd ~ #", ""},
		{"guix", &guixSerial{}, "root@guix ~]#", ""},
		{"nixos", &nixosSerial{}, "root@nixos:~#", ""},
		{"slackware", &slackwareLive{}, "root@slackware:~#", "__SLACKWARE_SETUP_DONE__"},
		{"solus", &solusClone{}, "sh-5.2# ", "QP-SOLUS-DONE"},
		{"void", &voidXbps{}, "root@void-live ~]#", ""},
		{"flatcar", &flatcarIgnition{}, "core@flatcar ~$", "is installed on"},
	}
	for _, d := range drivers {
		t.Run(d.name, func(t *testing.T) {
			r, c2, ctx := newSerialRun(t, d.logLine)
			errCh := make(chan error, 1)
			go func() { errCh <- d.d.driveInstall(ctx, r) }()
			cmd := readSerial(t, c2)
			if d.name == "slackware" {
				// slackware overrides sp.fetch with a streaming
				// wget — the legacy pipe shape stays.
				if !strings.Contains(cmd, "install.sh | sh") {
					t.Fatalf("cmd %q lacks install.sh", cmd)
				}
			} else if !strings.Contains(cmd, "qp-install.sh") {
				t.Fatalf("cmd %q lacks the stall-proof fetch file", cmd)
			}
			if d.marker != "" {
				// doneMarker providers gate poweroff on the guest
				// printing the success marker — the fake echoes it.
				appendSerial(t, r, d.marker)
			}
			fakeSeedFetch(t, r)
			if err := <-errCh; err != nil {
				t.Fatalf("driveInstall: %v", err)
			}
		})
	}
}

// FreeBSD's menu dance: nav keys at the boot menu, root at the login,
// then the fetch command.
func TestFreeBSDDriveInstall(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "Welcome to FreeBSD Installer <Install> <Live CD>")
	errCh := make(chan error, 1)
	go func() { errCh <- (&freebsdShell{}).driveInstall(ctx, r) }()

	if got := readSerial(t, c2); !strings.Contains(got, "\x1b[B") {
		t.Fatalf("nav keys %q", got)
	}
	appendSerial(t, r, "login:")
	if got := readSerial(t, c2); got != "root\n" {
		t.Fatalf("login reply %q", got)
	}
	appendSerial(t, r, "root@fbsd #")
	if got := readSerial(t, c2); !strings.Contains(got, "install.sh | sh") ||
		!strings.Contains(got, "fetch -qo") {
		t.Fatalf("fetch cmd %q", got)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// NetBSD's sysinst shortcuts: 'e' Utility menu, 'a' /bin/sh, then the
// static-IP + ftp fetch line.
func TestNetBSDDriveInstall(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "Install NetBSD to hard disk")
	errCh := make(chan error, 1)
	go func() { errCh <- (&netbsdSets{}).driveInstall(ctx, r) }()

	if got := readSerial(t, c2); got != "e\r" {
		t.Fatalf("utility-menu key %q", got)
	}
	// The utility submenu draws a lettered shell row — the driver
	// reads the letter off the menu and activates it with CR.
	appendSerial(t, r, "a: Configure network\nb: Run /bin/sh")
	if got := readSerial(t, c2); got != "b\r" {
		t.Fatalf("shell key %q", got)
	}
	appendSerial(t, r, "#")
	if got := readSerial(t, c2); !strings.Contains(got, "install.sh") ||
		!strings.Contains(got, "10.0.2.2") {
		t.Fatalf("netbsd cmd %q", got)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// OpenBSD autoinstall: 'a' picks (A)utoinstall, then the install.conf
// URL is typed at the response-file prompt.
func TestOpenBSDDriveInstall(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "(A)utoinstall")
	// driveInstall ends by killing the guest itself (serial-marker
	// completion) — shutdownVM needs prov/kp wired for the test run.
	r.prov = &openbsdAutoinstall{}
	r.kp = &keypair{}
	errCh := make(chan error, 1)
	go func() { errCh <- (&openbsdAutoinstall{}).driveInstall(ctx, r) }()

	if got := readSerial(t, c2); got != "a\n" {
		t.Fatalf("autoinstall key %q", got)
	}
	appendSerial(t, r, "Response file:")
	if got := readSerial(t, c2); !strings.Contains(got, "install.conf") {
		t.Fatalf("conf url %q", got)
	}
	// driveInstall now rides out the whole unattended run — the seed
	// server must stay up while the guest fetches install.conf, so the
	// driver only returns on the real completion marker.
	appendSerial(t, r, "rebooting...")
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// drainSerial accumulates tap writes until the buffer contains want —
// for drivers that emit many small paced writes (the loader-menu
// SPACE spam) where one readSerial per step doesn't apply.
func drainSerial(t *testing.T, c net.Conn, want string) string {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(60 * time.Second))
	var b strings.Builder
	buf := make([]byte, 4096)
	for !strings.Contains(b.String(), want) {
		n, err := c.Read(buf)
		if err != nil {
			t.Fatalf("drain %q: %v (got %q)", want, err, b.String())
		}
		b.Write(buf[:n])
	}
	return b.String()
}

// HardenedBSD: SPACE pauses the loader countdown (30 paced writes),
// '5' flips the console to serial-only, '2' picks single-user, RETURN
// accepts the default shell path, then the tmpfs+dhclient+fetch line
// runs install.sh. The DONE marker ends it; FAIL must surface.
func TestHardenedBSDShellDriveInstall(t *testing.T) {
	run := func(t *testing.T, marker string, wantErr string) {
		r, c2, ctx := newSerialRun(t, "Autoboot in 10 seconds")
		errCh := make(chan error, 1)
		go func() { errCh <- (&hardenedBSDShell{}).driveInstall(ctx, r) }()

		// 30×SPACE pause spam + '5' console toggle + '2' single-user.
		got := drainSerial(t, c2, "5")
		if n := strings.Count(got, " "); n < 30 {
			t.Fatalf("pause spam %d spaces in %q", n, got)
		}
		if got := readSerial(t, c2); got != "2" {
			t.Fatalf("single-user key %q", got)
		}
		// pathname prompt → RETURN → root@ shell → fetch command.
		appendSerial(t, r, "Enter pathname of shell or [Enter] for /bin/sh:")
		if got := readSerial(t, c2); got != "\r" {
			t.Fatalf("shell-path reply %q", got)
		}
		appendSerial(t, r, "root@hbsd #")
		cmd := readSerial(t, c2)
		for _, want := range []string{"tmpfs", "dhclient vtnet0",
			"install.sh", "10.0.2.2:1234"} {
			if !strings.Contains(cmd, want) {
				t.Fatalf("hbsd cmd missing %s: %q", want, cmd)
			}
		}
		appendSerial(t, r, marker)
		err := <-errCh
		if wantErr == "" && err != nil {
			t.Fatalf("driveInstall: %v", err)
		}
		if wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
			t.Fatalf("want err %q got %v", wantErr, err)
		}
	}

	t.Run("done", func(t *testing.T) {
		run(t, "__HBSD_INSTALL_DONE__", "")
	})
	t.Run("fail", func(t *testing.T) {
		run(t, "__HBSD_INSTALL_FAIL__fetch", "install failed")
	})
}

// Resume path: a serial.log that already shows install.sh ran skips
// straight to waiting for the guest to exit — no menu dance.
func TestHardenedBSDShellResume(t *testing.T) {
	r, _, ctx := newSerialRun(t, "fetch ran install.sh fine")
	if err := (&hardenedBSDShell{}).driveInstall(ctx, r); err != nil {
		t.Fatalf("resume: %v", err)
	}
}

// Ultramarine live-anaconda: login as liveuser, prove the shell with a
// quoted marker, then curl install.sh + bash it. The script runs
// anaconda under a stall watchdog and falls back to rpm --root — the
// guest powers off itself on success (__UM_INSTALL_DONE__), so the
// driver only waits for qemuPID death or a __UM_INSTALL_FAIL__ marker.
func TestUltramarineLiveDriveInstall(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "ultramarine login:")
	errCh := make(chan error, 1)
	go func() { errCh <- (&ultramarineLive{}).driveInstall(ctx, r) }()

	// getty prompt seeded in serial.log → liveuser login
	// (password-less) → empty-Enter for a possible Password:
	// prompt → RDY probe.
	if got := readSerial(t, c2); got != "liveuser\n" {
		t.Fatalf("login reply %q", got)
	}
	if got := readSerial(t, c2); got != "\n" {
		t.Fatalf("empty-password enter %q", got)
	}
	if got := readSerial(t, c2); !strings.Contains(got, "__UM_''RDY__") {
		t.Fatalf("rdy probe %q", got)
	}
	appendSerial(t, r, "__UM_RDY__")
	cmd := readSerial(t, c2)
	for _, want := range []string{"install.sh", "10.0.2.2:1234", "sudo -S bash"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("um cmd missing %s: %q", want, cmd)
		}
	}
	// Guest finishes and powers off — qemuPID death is the success
	// signal now (no more UMRC/sync;poweroff exchange).
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	r.qemuPID.Store(int64(dead.ProcessState.Pid()))
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// A __UM_INSTALL_FAIL__ marker in serial.log must surface as an error
// with the fail reason tail — not be mistaken for a clean poweroff.
func TestUltramarineLiveDriveInstallFail(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "ultramarine login:")
	errCh := make(chan error, 1)
	go func() { errCh <- (&ultramarineLive{}).driveInstall(ctx, r) }()

	for _, want := range []string{"liveuser\n", "\n"} {
		if got := readSerial(t, c2); got != want {
			t.Fatalf("login reply %q want %q", got, want)
		}
	}
	readSerial(t, c2) // RDY probe
	appendSerial(t, r, "__UM_RDY__")
	readSerial(t, c2) // install.sh fetch cmd
	appendSerial(t, r, "__UM_INSTALL_FAIL__ norpms")
	if err := <-errCh; err == nil ||
		!strings.Contains(err.Error(), "norpms") {
		t.Fatalf("fail marker not surfaced: %v", err)
	}
}

// appendSerial simulates the guest printing more output: tailSerial's
// writer appends to serial.log and the wait loop re-reads it.
func appendSerial(t *testing.T, r *runCtx, s string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(r.artDir, "serial.log"),
		os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("append serial: %v", err)
	}
	defer f.Close()
	f.WriteString(s + "\n")
}

// flatcarIgnition joins the shared driveSerialScript table entry below.
// openwrtSerial's three-step: wake the console, flip lan to dhcp, then
// the retry-loop wget run line.
func TestOpenwrtDriveInstall(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "press Enter to activate")
	errCh := make(chan error, 1)
	go func() { errCh <- (&openwrtSerial{}).driveInstall(ctx, r) }()
	if got := readSerial(t, c2); got != "\n" {
		t.Fatalf("wake key %q", got)
	}
	appendSerial(t, r, "root@OpenWrt:~#")
	if got := readSerial(t, c2); !strings.Contains(got, "10.0.2.15") ||
		!strings.Contains(got, "uci") {
		t.Fatalf("openwrt static cmd %q", got)
	}
	if got := readSerial(t, c2); !strings.Contains(got, "install.sh") ||
		!strings.Contains(got, "wget") {
		t.Fatalf("openwrt cmd %q", got)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// RouterOS first-login dialog: admin, blank stock password, license
// 'n', password twice, then fetch/import/shutdown and the y/n confirm.
// Prompts are appended as the dialog consumes them — serial matching
// is ordered, each CLI prompt re-prints like the real console, and a
// fetch's "status:" line is the terminal frame the provider waits on.
// Every reply ends in CR — RouterOS's line editor ignores LF.
func TestRouterosDriveInstall(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "MikroTik Login:")
	errCh := make(chan error, 1)
	go func() { errCh <- (&routerosChr{}).driveInstall(ctx, r) }()

	if got := readSerial(t, c2); got != "admin\r" {
		t.Fatalf("login reply %q", got)
	}
	appendSerial(t, r, "Password:")
	if got := readSerial(t, c2); got != "\r" {
		t.Fatalf("blank password reply %q", got)
	}
	appendSerial(t, r, "Do you want to see the software license? [Y/n]:")
	if got := readSerial(t, c2); got != "n\r" {
		t.Fatalf("license reply %q", got)
	}
	appendSerial(t, r, "new password>")
	if got := readSerial(t, c2); got != "Qp#vm\r" {
		t.Fatalf("password reply %q", got)
	}
	appendSerial(t, r, "repeat new password>")
	if got := readSerial(t, c2); got != "Qp#vm\r" {
		t.Fatalf("confirm reply %q", got)
	}
	appendSerial(t, r, "[admin@MikroTik] >")
	if got := readSerial(t, c2); !strings.Contains(got, "/tool fetch") ||
		!strings.Contains(got, "qp.pub") {
		t.Fatalf("pubkey fetch %q", got)
	}
	appendSerial(t, r, "status: finished\n[admin@MikroTik] >")
	if got := readSerial(t, c2); !strings.Contains(got, "inst.rsc") {
		t.Fatalf("rsc fetch %q", got)
	}
	appendSerial(t, r, "status: finished\n[admin@MikroTik] >")
	if got := readSerial(t, c2); !strings.Contains(got, "/import file-name=inst.rsc") {
		t.Fatalf("import %q", got)
	}
	appendSerial(t, r, "[admin@MikroTik] >")
	if got := readSerial(t, c2); !strings.Contains(got, "/system shutdown") {
		t.Fatalf("shutdown %q", got)
	}
	appendSerial(t, r, "Power off? [y/N]:")
	if got := readSerial(t, c2); got != "y\r" {
		t.Fatalf("confirm %q", got)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// VyOS's blind dialog end to end: the transcript is appended as the
// dialog consumes it — [edit] prints once on `configure`, the '#'
// prompt re-prints after every set, and the op '~$' prompt gates
// `install image`.
func TestVyosDriveInstall(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "vyos login:")
	r.kp = &keypair{pub: "ssh-ed25519 TESTKEY"}
	r.p.Identity.Username = "tester"
	errCh := make(chan error, 1)
	go func() { errCh <- (&vyosLive{}).driveInstall(ctx, r) }()

	exchange := func(prompt, want string) {
		t.Helper()
		if prompt != "" {
			appendSerial(t, r, prompt)
		}
		if got := readSerial(t, c2); got != want {
			t.Fatalf("after %q reply=%q want %q", prompt, got, want)
		}
	}
	exchange("", "vyos\n")
	exchange("Password:", "vyos\n")
	exchange("vyos@vyos:~$", "configure\n")
	exchange("[edit]\nvyos@vyos#",
		"set interfaces ethernet eth0 address dhcp\n")
	exchange("vyos@vyos#", "set service ssh\n")
	exchange("vyos@vyos#", "set system host-name vyos\n")
	exchange("vyos@vyos#",
		"set system login user vyos authentication public-keys qp type ssh-ed25519\n")
	exchange("vyos@vyos#",
		"set system login user vyos authentication public-keys qp key TESTKEY\n")
	// Profile user rides the same config into the image.
	exchange("vyos@vyos#",
		"set system login user tester authentication public-keys qp type ssh-ed25519\n")
	exchange("vyos@vyos#",
		"set system login user tester authentication public-keys qp key TESTKEY\n")
	exchange("vyos@vyos#", "set system login user tester level admin\n")
	exchange("vyos@vyos#", "commit\n")
	exchange("vyos@vyos#", "save\n")
	exchange("vyos@vyos#", "discard\n")
	exchange("vyos@vyos#", "exit\n")
	exchange("vyos@vyos:~$", "install image\n")
	exchange("Would you like to continue? [y/N] ", "y\n")
	// The middle questions arrive in release-dependent order — the
	// provider answers them in a loop until the password prompt.
	exchange("What would you like to name this image? (Default: 2026.10.27) ", "\n")
	exchange("Partition table? (Default: Auto) ", "\n")
	exchange("Which one should be used for installation? (Default: /dev/vda) ", "\n")
	exchange("Installation will delete all data on the drive. Continue? [y/N] ", "y\n")
	exchange("partition size? (Default: 100%) ", "\n")
	exchange("copy current config? [Y/n] ", "y\n")
	exchange("Please enter a password for the \"vyos\" user: ", "vyos\n")
	exchange("Please confirm password for the \"vyos\" user: ", "vyos\n")
	exchange("GRUB drive? (Default: /dev/vda) ", "\n")
	exchange("vyos@vyos:~$", "sudo poweroff\n")
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}
