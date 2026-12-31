// flow_test.go — the pipeline paths that need siblings and SSH.
// Real dev-tree binaries resolve via qelib.FindTool (bin/ +
// tools/<mod>/ on PATH), the ops journal is the genuine
// quickemu-ops store, launches spawn real qemu-system processes,
// and end-to-end rows talk to real sshd inside docker guests with
// the matching package-manager userland. The in-process SSH
// server below remains for the guest-phase branch tests, where
// scripted responses ARE the fixture under test.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// fakeTool installs an executable script named <name> in a per-test
// temp dir prepended to PATH so qelib.FindTool resolves it via
// LookPath. Writing next to the test binary raced: parallel tests
// overwrote each other's fake while it was executing (ETXTBSY) and
// cleanup removed a sibling another test still needed.
func fakeTool(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestToolOutRun(t *testing.T) {
	fakeTool(t, "fakesib", `echo "line1"
echo "line2"
printf '%s' "tail-no-newline"`)
	out, err := toolOut(context.Background(), "fakesib", "x")
	if err != nil || !strings.Contains(out, "line1") {
		t.Fatalf("toolOut %q %v", out, err)
	}
	var lines []string
	if err := toolRun(context.Background(), t.TempDir(), "fakesib", func(l string) {
		lines = append(lines, l)
	}); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || lines[0] != "line1" || lines[2] != "tail-no-newline" {
		t.Fatalf("streamed %v", lines)
	}
	// nil callback also drains.
	if err := toolRun(context.Background(), t.TempDir(), "fakesib", nil); err != nil {
		t.Fatal(err)
	}
	// missing sibling → FindTool error propagates.
	if _, err := toolOut(context.Background(), "no-such-tool-zzz"); err == nil {
		t.Fatal("missing tool must fail")
	}
	if err := toolRun(context.Background(), t.TempDir(), "no-such-tool-zzz", nil); err == nil {
		t.Fatal("missing tool must fail")
	}
	// non-zero exit propagates.
	fakeTool(t, "failsib", "exit 3")
	if _, err := toolOut(context.Background(), "failsib"); err == nil {
		t.Fatal("rc!=0 must propagate")
	}
}

// realOpsOnce resolves the REAL quickemu-ops binary once per test
// binary: the dev-tree build artifact when present, else a fresh
// `go build` into a temp dir. The ops journal is a plain file store
// under <vmdir>/ops/ — cheap enough to exercise for real in unit
// tests; only failure injection still uses a stub (fakeTool).
var realOpsOnce = sync.OnceValues(func() (string, error) {
	const rel = "../quickemu-ops/quickemu-ops"
	if st, err := os.Stat(rel); err == nil && st.Mode()&0o111 != 0 {
		return filepath.Abs(rel)
	}
	if _, err := exec.LookPath("go"); err != nil {
		return "", fmt.Errorf("go toolchain not on PATH")
	}
	dir, err := os.MkdirTemp("", "qe-ops-testbin")
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, "quickemu-ops")
	if b, err := exec.Command("go", "build", "-o", out, "../quickemu-ops").CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build quickemu-ops: %v\n%s", err, b)
	}
	return out, nil
})

// opsBin returns the resolved real quickemu-ops path.
func opsBin(t *testing.T) string {
	t.Helper()
	bin, err := realOpsOnce()
	if err != nil {
		t.Skipf("real quickemu-ops unavailable: %v", err)
	}
	return bin
}

// realOps puts the genuine quickemu-ops first on PATH so
// qelib.FindTool's PATH fallback resolves it — the same journal
// store `quickemu --status` and Quickgui read.
func realOps(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", filepath.Dir(opsBin(t))+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestOpsBridge(t *testing.T) {
	realOps(t)
	dir := t.TempDir()
	id, err := opNew(dir, "vm")
	if err != nil || id == "" {
		t.Fatalf("opNew %q %v", id, err)
	}
	// The genuine binary minted a real journal entry.
	jf := filepath.Join(dir, "ops", id+".json")
	if _, err := os.Stat(jf); err != nil {
		t.Fatalf("journal entry missing: %v", err)
	}
	opSet(dir, id, "running", 40)
	opDone(dir, id)
	if b, _ := os.ReadFile(jf); !strings.Contains(string(b), `"state":"completed"`) {
		t.Fatalf("journal not completed: %s", b)
	}
	opFail(dir, id, "E", "m")
	// failing sibling: opNew surfaces the error.
	fakeTool(t, "quickemu-ops", "exit 9")
	if _, err := opNew(dir, "vm"); err == nil {
		t.Fatal("ops failure must propagate")
	}
}

func TestCmdStatusCancel(t *testing.T) {
	realOps(t)
	dir := t.TempDir()
	// A real journal entry for status/cancel to act on.
	id, err := opNew(dir, "vm")
	if err != nil {
		t.Fatalf("opNew: %v", err)
	}
	if rc := cmdStatus([]string{"--vmdir", dir, "--id", id}); rc != 0 {
		t.Fatalf("status rc=%d", rc)
	}
	if rc := cmdCancel([]string{"--vmdir", dir, "--id", id}); rc != 0 {
		t.Fatalf("cancel rc=%d", rc)
	}
	// cmdCancel drives the real set --state cancelled transition —
	// the journal must read cancelRequested, what the runner polls.
	b, _ := os.ReadFile(filepath.Join(dir, "ops", id+".json"))
	if !strings.Contains(string(b), "cancelRequested") {
		t.Fatalf("journal not cancelRequested: %s", b)
	}
}

// dispatch exercises every step id against a fully-staged runCtx —
// everything that can complete offline completes, the VM-dependent
// ones take their error branches (closed ssh port, missing qemu).
func TestDispatchSteps(t *testing.T) {
	// Real toolchain with qemu-system deliberately off PATH: the
	// genuine quickemu binary still runs and fails for the real
	// reason (backend missing), so every VM-dependent step takes its
	// error branch — no stubbed exit code.
	dirs := realToolchain(t)
	t.Setenv("PATH", strings.Join(dirs, string(os.PathListSeparator)))
	realOps(t)
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	// The fake run has no live guest — its "poweroff" is instant, so
	// shrink the dwell floor or await-install reads it as an early
	// crash (QP-COMP-003).
	oldDwell := minPoweroffDwell
	minPoweroffDwell = time.Nanosecond
	defer func() { minPoweroffDwell = oldDwell }()
	ctx := context.Background()

	steps := map[string]bool{ // id → expect success offline
		"resolve": true, "acquire-image": true, "prepare": true,
		"await-install": true, "reconfigure": true, "provision": false,
		"verify": true, "shutdown": true, "seal": true,
		"launch": false, "launch-install": false,
	}
	for id, ok := range steps {
		err := r.dispatch(ctx, id)
		if ok && err != nil {
			t.Fatalf("step %s: %v", id, err)
		}
		if !ok && err == nil {
			t.Fatalf("step %s should fail without a guest", id)
		}
	}
	// wait-ssh honours ctx cancellation (a live ctx would poll for the
	// whole ssh_timeout window).
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.dispatch(cctx, "wait-ssh"); err == nil {
		t.Fatal("wait-ssh must fail on cancelled ctx")
	}
	// verify with declared checks → sshDial fails without a guest.
	r.p.Verify = append(r.p.Verify, VerifyCheck{Name: "v", Run: "true"})
	if err := r.dispatch(ctx, "verify"); err == nil {
		t.Fatal("verify must fail without ssh")
	}
}

// acquire with no conf runs the REAL quickget pipeline — a genuine
// catalog lookup and ~20MiB cirros download (WAN-gated).
func TestAcquireDownload(t *testing.T) {
	realToolchain(t)
	if _, err := exec.LookPath("quickget"); err != nil {
		t.Skip("real quickget entrypoint unavailable")
	}
	if !tcpReachable("download.cirros-cloud.net:443", 8*time.Second) {
		t.Skip("cirros CDN unreachable — the real download needs WAN")
	}
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	workdir := t.TempDir()
	r.workdir = workdir
	r.confPath = ""
	r.vmDir = ""
	r.p.System.OS = "cirros"
	r.p.System.Release = "0.6.3"
	r.p.Machine.DiskSize = "10G"
	if err := r.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.vmName, "cirros-") ||
		!strings.HasSuffix(r.confPath, ".conf") {
		t.Fatalf("acquire %s %s", r.confPath, r.vmName)
	}
	if confGet(r.confPath, "disk_size") != "10G" {
		t.Fatal("disk_size override not applied")
	}
}

// acquire surfaces a REAL quickget failure: an OS the catalog
// doesn't know exits nonzero on a local lookup — no WAN needed.
func TestAcquireDownloadFailsReal(t *testing.T) {
	realToolchain(t)
	if _, err := exec.LookPath("quickget"); err != nil {
		t.Skip("real quickget entrypoint unavailable")
	}
	r, _ := testRunCtx(t)
	r.artDir = filepath.Join(t.TempDir(), "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter("r2", "", "", r.artDir, true)
	defer r.e.close()
	r.workdir = t.TempDir()
	r.confPath = ""
	r.p.System.OS = "no-such-os-qp-e2e"
	r.p.System.Release = ""
	if err := r.acquire(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "quickget") {
		t.Fatalf("acquire %v", err)
	}
}

func TestLaunch(t *testing.T) {
	realToolchain(t)
	for _, tool := range []string{"qemu-img", "qemu-system-x86_64"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	realOps(t)
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	// Real launch: quickemu derives the <name>/ payload dir from
	// <name>.conf, so the conf gets a genuine qemu-img disk and
	// vmDir points where the real pidfile lands.
	vmDir := filepath.Join(dir, "vm")
	os.MkdirAll(vmDir, 0o755)
	r.vmDir = vmDir
	// boot=legacy pins the spawn smoke off firmware availability:
	// qemu 11.x bottles ship edk2-x86_64-code.fd WITHOUT the
	// edk2-i386-vars.fd their own firmware descriptor references, so
	// EFI x86_64 guests cannot boot on brew-qemu macOS hosts at all.
	// The contract here is the spawn/pidfile/reap lifecycle — firmware
	// selection is covered by the quickemu-launch firmware tests.
	os.WriteFile(r.confPath, []byte(
		"guest_os=\"linux\"\nboot=\"legacy\"\ndisk_img=\"vm/vm.qcow2\"\ndisplay=\"none\"\n"), 0o600)
	stageRealDisk(t, filepath.Join(vmDir, "vm.qcow2"), "qcow2")
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	t.Cleanup(func() { reapVM(t, vmDir, "vm") })
	if err := r.launch(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Real failure leg: a conf path that doesn't exist makes the
	// genuine launcher exit nonzero — the same wrap any real
	// quickemu failure takes.
	r.confPath = filepath.Join(dir, "does-not-exist.conf")
	if err := r.launch(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "quickemu --vm") {
		t.Fatalf("launch %v", err)
	}
}

// --- in-process SSH guest ------------------------------------------------

// sshTestServer is a minimal sshd: accepts any public key (or any
// password when PasswordCallback is set), answers "session"+"exec"
// requests through handler(cmd)→(stdout,rc) — or handlerIO(cmd,stdin)
// when the test needs the piped stdin — and drains stdin so
// `tee`-style writes complete. conns counts accepted transports for
// retry/wait assertions.
type sshTestServer struct {
	l         net.Listener
	signer    ssh.Signer
	conns     atomic.Int32
	handler   func(string) (string, int)
	handlerIO func(string, []byte) (string, int)
	// rejectSessions makes the server refuse session channel opens —
	// auth still succeeds, so client NewSession calls surface their
	// error branches (sshExec/sshWrite/sshRunStdin).
	rejectSessions atomic.Bool
}

func startSSHServer(t *testing.T, handler func(string) (string, int)) *sshTestServer {
	t.Helper()
	return startSSHServerBanner(t, handler, "")
}

// startSSHServerIO is startSSHServer with stdin visibility — the
// handler sees the bytes the client piped into the session (sshWrite,
// sshRunStdin), which the discard-draining variant cannot assert on.
func startSSHServerIO(t *testing.T, handler func(string, []byte) (string, int), banner string) *sshTestServer {
	t.Helper()
	s := startSSHServerBanner(t, nil, banner)
	s.handlerIO = handler
	return s
}

// startSSHServerBanner serves SSH with an explicit server banner —
// RouterOS (ROSSSH) and Windows OpenSSH (OpenSSH_for_Windows)
// guests classify on it, so dialect tests need a banner the Go
// server doesn't emit on its own.
func startSSHServerBanner(t *testing.T, handler func(string) (string, int), banner string) *sshTestServer {
	t.Helper()
	return startSSHServerAuth(t, handler, banner, false)
}

// startSSHServerPassword is the password-auth variant — guests whose
// bootstrap account is password-only (cocoon-macos) dial this way.
// The default server stays pubkey-only so bad-auth tests still fail.
func startSSHServerPassword(t *testing.T, handler func(string) (string, int)) *sshTestServer {
	t.Helper()
	return startSSHServerAuth(t, handler, "", true)
}

func startSSHServerAuth(t *testing.T, handler func(string) (string, int), banner string, allowPass bool) *sshTestServer {
	t.Helper()
	return startSSHServerAuthMode(t, handler, banner, allowPass, false)
}

// startSSHServerKI serves keyboard-interactive auth ONLY — the client
// must answer the challenge through its KeyboardInteractive callback,
// the path cocoon-macos's sshDialPassword exercises in production.
func startSSHServerKI(t *testing.T, handler func(string) (string, int)) *sshTestServer {
	t.Helper()
	return startSSHServerAuthMode(t, handler, "", false, true)
}

func startSSHServerAuthMode(t *testing.T, handler func(string) (string, int), banner string, allowPass, kiOnly bool) *sshTestServer {
	t.Helper()
	_, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(sk)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		ServerVersion: banner,
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		},
	}
	if kiOnly {
		cfg.PasswordCallback = nil
		cfg.PublicKeyCallback = nil
		cfg.KeyboardInteractiveCallback = func(ssh.ConnMetadata, ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		}
	} else if allowPass {
		cfg.PasswordCallback = func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		}
	}
	cfg.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &sshTestServer{l: l, signer: signer, handler: handler}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			s.conns.Add(1)
			go s.serve(cfg, conn)
		}
	}()
	t.Cleanup(func() { l.Close() })
	return s
}

// dispatch routes an exec to whichever handler the test installed —
// handlerIO wins when set (it sees the drained stdin).
func (s *sshTestServer) dispatch(cmd string, stdin []byte) (string, int) {
	if s.handlerIO != nil {
		return s.handlerIO(cmd, stdin)
	}
	return s.handler(cmd)
}

func (s *sshTestServer) serve(cfg *ssh.ServerConfig, conn net.Conn) {
	sconn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sconn.Close()
	go ssh.DiscardRequests(reqs)
	for ch := range chans {
		if ch.ChannelType() != "session" || s.rejectSessions.Load() {
			ch.Reject(ssh.UnknownChannelType, "only session")
			continue
		}
		c, rqs, err := ch.Accept()
		if err != nil {
			continue
		}
		go func(c ssh.Channel, rqs <-chan *ssh.Request) {
			defer c.Close()
			for rq := range rqs {
				switch rq.Type {
				case "exec":
					var p struct{ Value string }
					ssh.Unmarshal(rq.Payload, &p)
					rq.Reply(true, nil)
					// The client always ends stdin with a channel
					// eof (empty reader included) — drain it fully
					// before replying or Run reports a mid-write EOF.
					var stdin bytes.Buffer
					io.Copy(&stdin, c)
					out, rc := s.dispatch(p.Value, stdin.Bytes())
					fmt.Fprint(c, out)
					c.SendRequest("exit-status", false,
						ssh.Marshal(struct{ Status uint32 }{uint32(rc)}))
					return
				case "pty-req", "shell":
					rq.Reply(rq.Type == "shell", nil)
				default:
					rq.Reply(false, nil)
				}
			}
		}(c, rqs)
	}
}

func (s *sshTestServer) port() int {
	return s.l.Addr().(*net.TCPAddr).Port
}

func TestSSHExecWrite(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "fails") {
			return "bad\n", 4
		}
		return "ok:" + cmd + "\n", 0
	})
	k, _ := genKeypair("")
	c, err := sshDial(srv.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	out, rc, err := sshExec(c, "echo hi")
	if err != nil || rc != 0 || !strings.Contains(out, "ok:") {
		t.Fatalf("exec %q %d %v", out, rc, err)
	}
	_, rc, err = sshExec(c, "it fails")
	if err != nil || rc != 4 {
		t.Fatalf("rc %d %v", rc, err)
	}
	if err := sshWrite(c, "/tmp/f", "0644", []byte("data")); err != nil {
		t.Fatal(err)
	}
}

func TestWaitSSHSuccess(t *testing.T) {
	srv := startSSHServer(t, func(string) (string, int) { return "", 0 })
	k, _ := genKeypair("")
	e := newEmitter("r", "", "", "", true)
	if err := waitSSH(context.Background(), e, srv.port(), "u", k,
		5*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestDetectPkgMgr(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "apk") {
			return "", 0
		}
		return "", 1
	})
	k, _ := genKeypair("")
	c, err := sshDial(srv.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if pm := detectPkgMgr(c); pm != "apk" {
		t.Fatalf("pm %q", pm)
	}
}

func TestProvisionVerifyShutdown(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		switch {
		case strings.Contains(cmd, "it fails"):
			return "bad\n", 4
		case strings.Contains(cmd, "apt-get"), strings.Contains(cmd, "apk"),
			strings.Contains(cmd, "dnf"), strings.Contains(cmd, "pacman"):
			if strings.Contains(cmd, "command -v") {
				if strings.Contains(cmd, "apk") {
					return "", 0 // apk present
				}
				return "", 1
			}
			return "installed\n", 0
		case strings.Contains(cmd, "command -v rc-service"):
			return "", 1 // systemd guest — no OpenRC
		case strings.Contains(cmd, "command -v sudo"):
			return "", 0 // sudo present
		case strings.Contains(cmd, "cloud-init"):
			return "", 0
		case strings.Contains(cmd, "checkme"):
			return "expected-output\n", 0
		case strings.Contains(cmd, "poweroff"), strings.Contains(cmd, "halt"):
			return "", 0
		}
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Provision.Packages = []string{"htop"}
	r.p.Provision.Services = []string{"svc1"}
	src := filepath.Join(dir, "src.txt")
	os.WriteFile(src, []byte("payload"), 0o600)
	r.p.Provision.Files = append(r.p.Provision.Files, struct {
		Source      string `toml:"source"`
		Destination string `toml:"destination"`
		Mode        string `toml:"mode"`
		Owner       string `toml:"owner"`
	}{Source: src, Destination: "/etc/dst.txt", Mode: "0600", Owner: "root:root"})
	r.p.Provision.Commands = append(r.p.Provision.Commands, ProvCommand{Name: "c1", Run: "true"}, ProvCommand{Name: "c2", Run: "id", As: "nobody"})
	if err := r.provision(context.Background()); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(ran, "|")
	for _, want := range []string{"apk add", "systemctl enable --now 'svc1'",
		"tee '/etc/dst.txt'", "chown 'root:root'", "sudo -u 'nobody'"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("guest never saw %q in %s", want, joined)
		}
	}
	// a failing command aborts the run.
	r.p.Provision.Commands = append(r.p.Provision.Commands, ProvCommand{Name: "bad", Run: "it fails"})
	if err := r.provision(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "bad") {
		t.Fatalf("command failure %v", err)
	}

	// verify: pass on expect-substring, fail collects names.
	r2, dir2 := testRunCtx(t)
	r2.artDir = filepath.Join(dir2, "art")
	os.MkdirAll(r2.artDir, 0o755)
	r2.e = newEmitter("r2", r2.vmName, r2.vmDir, r2.artDir, true)
	defer r2.e.close()
	r2.sshPort = srv.port()
	r2.p.Verify = append(r2.p.Verify,
		VerifyCheck{Name: "ok", Run: "checkme", Expect: "expected"},
		VerifyCheck{Name: "bad", Run: "it fails"})
	if err := r2.verify(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "bad") {
		t.Fatalf("verify %v", err)
	}
	r2.p.Verify = r2.p.Verify[:1]
	if err := r2.verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	// empty verify → instant nil.
	r2.p.Verify = nil
	if err := r2.verify(context.Background()); err != nil {
		t.Fatal(err)
	}

	// shutdown over live ssh + dead pidfile → completes.
	r.sshPort = srv.port()
	if err := r.shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Alpine guests carry OpenRC, not systemd — services must go through
// rc-update/rc-service, detected via `command -v rc-service`.
func TestProvisionOpenRC(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		switch {
		case strings.Contains(cmd, "uname -s"):
			return "Linux\n", 0 // POSIX guest — uname answers
		case strings.Contains(cmd, "command -v rc-service"):
			return "", 0 // OpenRC guest
		case strings.Contains(cmd, "command -v sudo"):
			return "", 0
		case strings.Contains(cmd, "command -v apk"):
			return "", 0 // apk = the detected package manager
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Provision.Services = []string{"qemu-guest-agent"}
	if err := r.provision(context.Background()); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(ran, "|")
	for _, want := range []string{"rc-update add 'qemu-guest-agent' default",
		"rc-service 'qemu-guest-agent' start"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("guest never saw %q in %s", want, joined)
		}
	}
	// detectSvcMgr probes `command -v systemctl` (rc≠0) before it
	// reaches rc-service — the word may appear in ran; what must
	// never appear is an actual systemctl invocation.
	if strings.Contains(joined, "systemctl enable") || strings.Contains(joined, "systemctl is-") {
		t.Fatalf("OpenRC guest must not see a systemctl invocation: %s", joined)
	}
}

// A guest where sudo never lands (cloud-init skipped the package
// stage) still proceeds — the wait warns instead of hanging forever.
func TestProvisionSudoAbsent(t *testing.T) {
	old := sudoPollInterval
	sudoPollInterval = time.Millisecond
	t.Cleanup(func() { sudoPollInterval = old })
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "command -v") {
			return "", 1 // nothing installed — no sudo, no PM, no rc-service
		}
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Provision.Packages = []string{"htop"}
	start := time.Now()
	if err := r.provision(context.Background()); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("sudo wait did not honour the shrunken interval")
	}
}

// --- run() end-to-end ----------------------------------------------------

// e2eOSMatrix lists real catalog OSes that all infer the
// nocloud-image provider. Every row launches through the genuine
// `quickemu --vm` → qemu-system path against a real qemu-img-built
// disk AND talks to a real sshd inside a docker container whose
// userland carries the matching package manager — apt/dnf/zypper/
// pacman/apk are detected for real, not scripted. The staged conf
// takes acquire's reuse fast-path — real downloads are covered by
// TestRunEndToEndRealBoot (cirros) and the gated qespec matrix.
// cirros itself has no faithful container image; its all-real lane
// is the boot test. The rows cover every inference branch (explicit
// whitelist, staticProviders, *-cloud suffix); opensuse-microos
// borrows the openSUSE Leap userland since microos ships no
// container — the zypper dialect it exercises is genuine.
var e2eOSMatrix = []struct {
	os, release, diskExt string
	guest                guestSpec
}{
	{"amazonlinux", "2023", "qcow2", guestSpec{"amazonlinux:2023", dnfInstallSSH}},             // whitelist, dnf
	{"opensuse-microos", "latest", "qcow2", guestSpec{"opensuse/leap:15.6", zypperInstallSSH}}, // staticProviders, zypper
	{"ubuntu-cloud", "24.04", "qcow2", guestSpec{"ubuntu:24.04", aptInstallSSH}},               // -cloud suffix, apt
	{"fedora-cloud", "42", "qcow2", guestSpec{"fedora:42", dnfInstallSSH}},                     // -cloud suffix, dnf
	{"opensuse-cloud", "15.6", "qcow2", guestSpec{"opensuse/leap:15.6", zypperInstallSSH}},     // -cloud suffix, zypper
	{"arch-cloud", "latest", "qcow2", guestSpec{"archlinux:latest", archInstallSSH}},           // -cloud suffix, pacman
	{"alpine-cloud", "v3.24", "qcow2", guestSpec{"alpine:3.24", `apk add --no-cache openssh`}}, // -cloud suffix, apk
}

// stagedWorkdir returns a workdir holding a reusable VM conf so
// run()'s acquire takes the fast path. The fixture mirrors a real
// `quickget` download layout: <workdir>/<os>-<release>/ payload dir
// plus <os>-<release>.conf beside it.
func stagedWorkdir(t *testing.T, osName, release, diskExt string) (workdir, vmDir string) {
	t.Helper()
	// NOT t.TempDir(): its path embeds the full test+subtest name,
	// and long OS names (opensuse-microos-latest) push the .s/
	// socket paths past the 107-byte unix limit — launch refuses.
	workdir, err := os.MkdirTemp("", "qe-e2e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(workdir) })
	name := osName + "-" + release
	vmDir = filepath.Join(workdir, name)
	os.MkdirAll(vmDir, 0o755)
	os.WriteFile(filepath.Join(workdir, name+".conf"),
		[]byte("guest_os=\"linux\"\ndisk_img=\""+name+"/"+name+"."+diskExt+"\"\n"), 0o600)
	return workdir, vmDir
}

// runProfile builds a profile for a real catalog os/release pair.
// The provider stays unpinned on purpose: inference must resolve it
// (every matrix row lands on nocloud-image) — the same path a real
// user's profile takes.
func runProfile(t *testing.T, osName, release string, sshPort int, extra string) *Profile {
	p, err := loadProfile(writeProfile(t, fmt.Sprintf(`
[system]
os = %q
release = %q
[machine]
ssh_port = %d
ram = "512M"
[automation]
ssh_timeout_min = 3
%s`, osName, release, sshPort, extra)))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// stageRealDisk writes the genuine disk image the staged conf's
// disk_img names: qemu-img-built bytes physically larger than
// quickemu-launch's ~1.5MiB unused-disk heuristic, so the real
// launcher treats it as an installed system disk rather than
// demanding install media.
func stageRealDisk(t *testing.T, path, ext string) {
	t.Helper()
	args := []string{"create", "-f", ext}
	if ext == "qcow2" {
		args = append(args, "-o", "preallocation=full")
	}
	args = append(args, path, "4M")
	if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
		t.Fatalf("qemu-img %v: %v: %s", args, err, out)
	}
}

// reapVM kills the qemu a finished subtest left behind. Every
// non-panic exit already shuts the guest down through the run's own
// finalize/shutdown path — this only catches a t.Fatal mid-step.
// The pidfile can only name this run's process (fresh tempdir).
func reapVM(t *testing.T, vmDir, vmName string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(vmDir, vmName+".pid"))
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

func TestRunEndToEnd(t *testing.T) {
	// The whole toolchain is real: bin/+tools/ binaries on PATH,
	// quickemu-ops journals on disk, every row's launch step spawns
	// an actual qemu-system process, and the SSH peer is a real
	// sshd inside a docker container with the matching package-
	// manager userland — nothing canned.
	realToolchain(t)
	if raceEnabled {
		// Seven sequential rows of real qemu+docker+sshd under the race
		// detector exceed any sane package timeout on starved runners —
		// subprocess wall-clock dominates and buys no Go-level race
		// coverage over what the serial/unit tests already give.
		t.Skip("real-subprocess matrix excluded under -race")
	}
	for _, tool := range []string{"docker", "qemu-img", "qemu-system-x86_64"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	realOps(t)
	matrix := e2eOSMatrix
	if runtime.GOARCH == "arm64" {
		// Every row boots a qemu-system-x86_64 TCG guest — on arm64
		// runners that is full cross-emulation and seven sequential
		// rows overrun any reasonable package timeout. Three rows
		// still cover three distinct package managers (dnf/zypper/
		// apt) so the arm host path stays exercised end-to-end.
		matrix = matrix[:3]
	}
	for _, tc := range matrix {
		t.Run(tc.os+"-"+tc.release, func(t *testing.T) {
			// Sequential on purpose: port probes (ssh_port,
			// VNC display, SPICE, remapped hostfwd) are
			// bind-then-release — parallel rows could draw the
			// same port and collide inside QEMU.
			workdir, vmDir := stagedWorkdir(t, tc.os, tc.release, tc.diskExt)
			name := tc.os + "-" + tc.release
			stageRealDisk(t, filepath.Join(vmDir, name+"."+tc.diskExt), tc.diskExt)
			t.Cleanup(func() { reapVM(t, vmDir, name) })
			guest := startDistroGuest(t, workdir, tc.guest)
			// Containers have no unprivileged user — root login
			// is the identity, same as the docker-guest test.
			p := runProfile(t, tc.os, tc.release, guest.port,
				"\n[identity]\nusername = \"root\"")
			if p.Automation.Provider != "nocloud-image" {
				t.Fatalf("%s inferred provider %q, want nocloud-image",
					name, p.Automation.Provider)
			}
			prov, err := pickProvider(p)
			if err != nil {
				t.Fatal(err)
			}
			// The container guest publishes sshd on ssh_port, so
			// QEMU's port_forwards hostfwd must land elsewhere —
			// same remap the docker-guest test uses.
			if rc := runSteps(p, t.TempDir(), workdir, false, false, nil,
				remapForwardProvider{prov}); rc != 0 {
				t.Fatalf("run rc=%d", rc)
			}
		})
	}
}

func TestRunCancelAtBoundary(t *testing.T) {
	realOps(t)
	workdir, vmDir := stagedWorkdir(t, "cirros", "0.6.2", "raw")
	// The run aborts at the first step boundary — SSH is never
	// dialed, so a throwaway port stands in for ssh_port.
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	p := runProfile(t, "cirros", "0.6.2", port, "")
	// Real ops journal: the genuine binary mints the entry and marks
	// it cancelled — the same store `quickprovision cancel` writes.
	// A fresh run can't know its random op id up front, so the test
	// resumes with a checkpoint carrying it (runSteps' prior seam).
	bin := opsBin(t)
	runOps := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(bin, args...).CombinedOutput(); err != nil {
			t.Fatalf("quickemu-ops %v: %v\n%s", args, err, out)
		}
	}
	const opID = "qp-cancel-e2e"
	runOps("new", "--vmdir", vmDir, "--type", "quickprovision",
		"--vm", "cirros-0.6.2", "--id", opID)
	runOps("cancel", "--vmdir", vmDir, "--id", opID)
	// Resume needs the run's keypair in its artifacts dir — seed a
	// real one so loadKeypair passes and the step loop is reached.
	runID := "cancel-boundary"
	artDir := filepath.Join(vmDir, ".quickprovision", runID)
	os.MkdirAll(artDir, 0o755)
	if _, err := genKeypair(artDir); err != nil {
		t.Fatal(err)
	}
	prior := &runState{
		RunID: runID, Profile: p.sourcePath, Workdir: workdir,
		SSHPort: port, OpID: opID, Provider: "nocloud-image",
		ConfPath:       filepath.Join(workdir, "cirros-0.6.2.conf"),
		CompletedIndex: 0, Status: "running",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	// The first step boundary sees the cancelled journal and aborts.
	if rc := runSteps(p, t.TempDir(), workdir, true, false, prior, nil); rc != 1 {
		t.Fatalf("cancelled run rc=%d", rc)
	}
}

// An anaconda abort powers off exactly like a finished install — the
// completion wait returns nil and only the serial failure banner
// distinguishes them. serialFailLine is the post-completion rescans
// that turns that false success into a real error.
func TestSerialFailLine(t *testing.T) {
	dir := t.TempDir()
	pat := `mandatory spokes are not completed` +
		`|installation was stopped due to an error`

	// Missing log → clean (nothing to condemn).
	if got := serialFailLine(dir, pat); got != "" {
		t.Fatalf("missing serial.log matched %q", got)
	}
	// Clean log → clean.
	os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("anaconda progress 100%\nreboot: Power down\n"), 0o644)
	if got := serialFailLine(dir, pat); got != "" {
		t.Fatalf("clean serial matched %q", got)
	}
	// Abort banner → first matching line returned.
	os.WriteFile(filepath.Join(dir, "serial.log"), []byte(
		"dracut: switching root\n"+
			"The installation was stopped due to an error which "+
			"occurred while running in non-interactive cmdline mode.\n"+
			"Power down\n"), 0o644)
	got := serialFailLine(dir, pat)
	if !strings.Contains(got, "installation was stopped") {
		t.Fatalf("fail banner not found, got %q", got)
	}
}

// launch-installed must not hand quickemu a pristine disk: an
// installer that aborted but powered off anyway leaves ~1.5MiB, and
// the launcher rejects it with a cryptic no-media error. The guard
// fails the run at the step boundary with the real cause.
func TestCheckInstalledDisk(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	disk := filepath.Join(dir, "vm", "disk.qcow2")
	os.MkdirAll(filepath.Dir(disk), 0o755)

	write := func(size int64) {
		os.WriteFile(conf, []byte("disk_img=\"vm/disk.qcow2\"\n"), 0o644)
		f, err := os.Create(disk)
		if err != nil {
			t.Fatal(err)
		}
		f.Truncate(size)
		f.Close()
	}

	// Empty-ish disk → error naming the real cause.
	write(1024)
	r := &runCtx{confPath: conf}
	if err := r.checkInstalledDisk(); err == nil ||
		!strings.Contains(err.Error(), "empty") {
		t.Fatalf("tiny disk must fail, got %v", err)
	}
	// Written disk → pass.
	write(installedDiskUnusedMax + 1)
	if err := r.checkInstalledDisk(); err != nil {
		t.Fatalf("written disk must pass, got %v", err)
	}
	// Missing disk file → pass (launcher's own error path).
	os.Remove(disk)
	if err := r.checkInstalledDisk(); err != nil {
		t.Fatalf("missing disk must defer to launcher, got %v", err)
	}
}

// TestVerifyDependenciesSeverityRetries: the typed check model —
// needs→blocked (a dead ssh-alive must not phantom-fail the rest),
// warning severity never fails the run, retries re-attempt a flaky
// command before declaring it failed.
func TestVerifyDependenciesSeverityRetries(t *testing.T) {
	var ranMu sync.Mutex
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ranMu.Lock()
		ran = append(ran, cmd)
		n := strings.Count(strings.Join(ran, "|"), "flaky")
		ranMu.Unlock()
		switch {
		case strings.Contains(cmd, "it fails"):
			return "bad\n", 4
		case strings.Contains(cmd, "flaky"):
			// fail the first flaky call, pass on the retry — `ran`
			// already includes this call when the switch runs.
			if n <= 1 {
				return "", 1
			}
			return "ok\n", 0
		case strings.Contains(cmd, "checkme"):
			return "expected-output\n", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Verify = []VerifyCheck{
		{Name: "ssh-alive", Run: "it fails"},
		{Name: "hostname", Run: "checkme", Needs: []string{"ssh-alive"}},
		{Name: "tools", Run: "checkme", Needs: []string{"hostname"}},
		{Name: "disk-space", Run: "it fails", Severity: "warning"},
		{Name: "flaky", Run: "flaky", Retries: 2},
	}
	err := r.verify(context.Background())
	if err == nil || !strings.Contains(err.Error(), "ssh-alive") {
		t.Fatalf("required ssh-alive failure must fail the run: %v", err)
	}
	if strings.Contains(err.Error(), "hostname") ||
		strings.Contains(err.Error(), "disk-space") {
		t.Fatalf("blocked/warning checks must not join the failure: %v", err)
	}
	// hostname/tools were blocked — their commands never executed.
	joined := strings.Join(ran, "|")
	if strings.Count(joined, "checkme") != 0 {
		t.Fatalf("blocked checks must not execute: %s", joined)
	}
	// flaky: first attempt failed, retry (second exec) passed.
	if got := strings.Count(joined, "flaky"); got != 2 {
		t.Fatalf("retries=2 must re-attempt — ran flaky %d times", got)
	}
	// warning-only failures leave the run alive.
	r.p.Verify = []VerifyCheck{
		{Name: "disk-space", Run: "it fails", Severity: "warning"},
	}
	if err := r.verify(context.Background()); err != nil {
		t.Fatalf("warning severity must not fail the run: %v", err)
	}
	// verify-results.json exports the structured evidence rows.
	b, err := os.ReadFile(filepath.Join(r.artDir, "verify-results.json"))
	if err != nil {
		t.Fatalf("evidence export missing: %v", err)
	}
	var rows []struct {
		Name, Status, Severity string
	}
	if err := json.Unmarshal(b, &rows); err != nil || len(rows) == 0 {
		t.Fatalf("verify-results.json: %v rows=%d", err, len(rows))
	}
	// verifyAll accumulates rows across every verify() call on this
	// runCtx and concurrent batches make row order nondeterministic —
	// assert the disk-space evidence row exists, not its position.
	found := false
	for _, row := range rows {
		if row.Name == "disk-space" && row.Status == "failed" &&
			row.Severity == "warning" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing disk-space evidence row in %+v", rows)
	}
}

// Group members share the marker's deps but none of each other's —
// the scheduler must overlap them, not serialize. An atomic counter
// in the SSH fake records the deepest simultaneity: serialized
// members would never exceed 1 in-flight.
func TestVerifyGroupRunsConcurrently(t *testing.T) {
	var inFlight, maxSeen int32
	var mu sync.Mutex
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		if strings.Contains(cmd, "grpcheck") {
			n := atomic.AddInt32(&inFlight, 1)
			for {
				m := atomic.LoadInt32(&maxSeen)
				if n <= m || atomic.CompareAndSwapInt32(&maxSeen, m, n) {
					break
				}
			}
			time.Sleep(150 * time.Millisecond)
			atomic.AddInt32(&inFlight, -1)
		}
		return "ok\n", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.System.OS = "ubuntu"
	r.p.Verify = []VerifyCheck{
		{Name: "setup", Run: "true"},
		{Name: "grp", Type: "group", Needs: []string{"setup"},
			Steps: []VerifyCheck{
				{Name: "a", Run: "grpcheck-a"},
				{Name: "b", Run: "grpcheck-b"},
				{Name: "c", Run: "grpcheck-c"},
			}},
		// The marker alias must gate on ALL members — `after` runs
		// only once a, b and c have all finished.
		{Name: "after", Run: "true", Needs: []string{"grp"}},
	}
	expandVerifyPresets(r.p)
	if err := r.verify(context.Background()); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if m := atomic.LoadInt32(&maxSeen); m < 2 {
		t.Fatalf("group members never overlapped (max in-flight %d) — serialized", m)
	}
	joined := strings.Join(ran, "|")
	for _, want := range []string{"grpcheck-a", "grpcheck-b", "grpcheck-c"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("%s never ran: %s", want, joined)
		}
	}
}

// TestVerifyManualChecks: a manual check is a human review point —
// its command never runs over SSH, it reports needsManualReview,
// it never fails the run, and dependents stay blocked (human review
// can't "pass" inside an automated run).
func TestVerifyManualChecks(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		return "ok\n", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Verify = []VerifyCheck{
		{Name: "review-grub", Type: "manual", Run: "Check GRUB shows the right entries"},
		{Name: "ssh-alive", Run: "true"},
		{Name: "after-review", Run: "true", Needs: []string{"review-grub"}},
	}
	if err := r.verify(context.Background()); err != nil {
		t.Fatalf("manual checks must not fail the run: %v", err)
	}
	joined := strings.Join(ran, "|")
	if strings.Contains(joined, "GRUB") {
		t.Fatalf("manual check command must never execute: %s", joined)
	}
	b, err := os.ReadFile(filepath.Join(r.artDir, "verify-results.json"))
	if err != nil {
		t.Fatalf("evidence export missing: %v", err)
	}
	var rows []struct {
		Name, Status string
	}
	if err := json.Unmarshal(b, &rows); err != nil || len(rows) != 3 {
		t.Fatalf("verify-results.json: %v rows=%d", err, len(rows))
	}
	got := map[string]string{}
	for _, row := range rows {
		got[row.Name] = row.Status
	}
	if got["review-grub"] != "needsManualReview" {
		t.Fatalf("manual row must be needsManualReview: %+v", got)
	}
	if got["after-review"] != "blocked" {
		t.Fatalf("dependent of a manual check must stay blocked: %+v", got)
	}
	if got["ssh-alive"] != "passed" {
		t.Fatalf("ssh-alive must still pass: %+v", got)
	}
}

// TestVerifyCmdTypes: typed checks compile to the right guest
// commands — service state, file exists/contains/mode, TCP port,
// HTTP reachability. Command type passes run= through untouched.
// Portable probes emit an ||-chain of init-manager/package-manager
// branches, so assertions match fragments rather than whole strings.
func TestVerifyCmdTypes(t *testing.T) {
	exact := []struct {
		chk  VerifyCheck
		want string
	}{
		{VerifyCheck{Name: "c", Run: "true"}, "true"},
		{VerifyCheck{Type: "file", Path: "/etc/machine-id"},
			"test -f '/etc/machine-id'"},
		{VerifyCheck{Type: "file", Path: "/etc/ssh/sshd_config", Contains: "PermitRootLogin no"},
			"test -f '/etc/ssh/sshd_config' && grep -q 'PermitRootLogin no' '/etc/ssh/sshd_config'"},
		{VerifyCheck{Type: "http", URL: "https://example.com/health"},
			"curl -fsS -o /dev/null --max-time 15 'https://example.com/health' 2>/dev/null" +
				" || wget -q -O /dev/null -T 15 'https://example.com/health' 2>/dev/null" +
				" || fetch -qo /dev/null -T 15 'https://example.com/health' 2>/dev/null" +
				" || ftp -V -o /dev/null 'https://example.com/health' 2>/dev/null"},
	}
	for _, c := range exact {
		if got := verifyCmd(c.chk); got != c.want {
			t.Errorf("%s:\n got  %s\n want %s", c.chk.Type, got, c.want)
		}
	}
	// Fragment assertions: every init/PM branch must be present so
	// the probe degrades across guest families.
	frag := []struct {
		chk   VerifyCheck
		parts []string
	}{
		{VerifyCheck{Type: "service", Service: "ssh"}, []string{
			"systemctl is-active --quiet 'ssh'",
			"rc-service 'ssh' status",
			"sv status 'ssh'",
			"rcctl check 'ssh'",
			"service 'ssh' status"}},
		{VerifyCheck{Type: "service", Service: "cron", State: "enabled"}, []string{
			"systemctl is-enabled --quiet 'cron'",
			"rc-update show default",
			"/var/service/'cron'",
			"sysrc -n 'cron_enable'",
			"rcctl ls on"}},
		{VerifyCheck{Type: "port", Port: 22}, []string{
			"nc -z -w 5 '127.0.0.1' 22",
			"bash -c 'exec 3<>/dev/tcp/$1/$2' _ '127.0.0.1' 22"}},
		{VerifyCheck{Type: "file", Path: "/x", Mode: "600"}, []string{
			"stat -c %a '/x'", "stat -f %Lp '/x'"}},
		{VerifyCheck{Type: "package", Package: "curl"}, []string{
			"dpkg-query -W", "rpm -q", "apk info -e", "pacman -Q",
			"xbps-query -p pkgver", "pkg info -q", "pkg_info -q",
			"brew list --versions", "opkg status", "eopkg info",
			"/var/db/pkg/*/", "nix-env -q", "guix package -I",
			"/var/log/packages/"}},
		{VerifyCheck{Type: "process", Process: "sshd"}, []string{
			"pgrep -f 'sshd'", "ps -Ao args", "ps aux"}},
	}
	for _, c := range frag {
		got := verifyCmd(c.chk)
		for _, part := range c.parts {
			if !strings.Contains(got, part) {
				t.Errorf("%s: missing fragment %q in %s", c.chk.Type, part, got)
			}
		}
	}
	// Injection: a crafted value can't escape its quoting.
	evil := VerifyCheck{Type: "file", Path: "'; rm -rf /;#"}
	got := verifyCmd(evil)
	if !strings.Contains(got, `'\''`) {
		t.Errorf("quote escaping missing in %q", got)
	}
}

// TestVerifyMetricAndPlatforms: metric checks parse a numeric guest
// reading and compare it with op/value; platforms[] restricts a check
// to a guest family — a mismatch resolves to notApplicable without
// executing.
func TestVerifyMetricAndPlatforms(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		switch {
		case strings.Contains(cmd, "nproc"):
			return "4\n", 0
		case strings.Contains(cmd, "free -m"):
			return "4096\n", 0
		}
		return "ok\n", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.System.OS = "ubuntu"
	r.p.Verify = []VerifyCheck{
		{Name: "cpus", Type: "metric", Metric: "cpu-count", Op: ">=", Value: 4},
		{Name: "mem", Type: "metric", Metric: "mem-total-mb", Op: ">", Value: 8192, Severity: "warning"},
		{Name: "win-only", Run: "checkme", Platforms: []string{"windows"}},
		{Name: "posix", Run: "true", Platforms: []string{"linux"}},
	}
	if err := r.verify(context.Background()); err != nil {
		t.Fatalf("warning metrics and notApplicable must not fail: %v", err)
	}
	if strings.Contains(strings.Join(ran, "|"), "checkme") {
		t.Fatalf("platform-mismatched check must not execute: %v", ran)
	}
	b, _ := os.ReadFile(filepath.Join(r.artDir, "verify-results.json"))
	var rows []struct {
		Name, Status, Expected string
	}
	json.Unmarshal(b, &rows)
	got := map[string]string{}
	exp := map[string]string{}
	for _, row := range rows {
		got[row.Name] = row.Status
		exp[row.Name] = row.Expected
	}
	if got["cpus"] != "passed" || got["mem"] != "failed" {
		t.Fatalf("metric comparisons: %+v", got)
	}
	if exp["cpus"] != ">= 4" {
		t.Fatalf("metric expected should carry op+value: %q", exp["cpus"])
	}
	if got["win-only"] != "notApplicable" || got["posix"] != "passed" {
		t.Fatalf("platforms gate: %+v", got)
	}
}

// A provision command gated to a family the guest isn't resolves
// notApplicable — bash can never reach a Windows/RouterOS shell by
// classification accident.
func TestProvCmdPlatformsGate(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()

	r.p.System.OS = "windows-11"
	cmd := ProvCommand{Name: "bash-thing", Run: "apt-get update",
		Platforms: []string{"linux"}}
	if r.provCmdApplicable(cmd, 0) {
		t.Fatal("linux command must not apply on windows guest")
	}
	r.p.System.OS = "debian"
	if !r.provCmdApplicable(cmd, 0) {
		t.Fatal("linux command must apply on linux guest")
	}
	// Ungated commands apply everywhere (historical contract).
	open := ProvCommand{Name: "any", Run: "true"}
	r.p.System.OS = "freebsd"
	if !r.provCmdApplicable(open, 0) {
		t.Fatal("ungated command must apply everywhere")
	}
	r.p.System.OS = "openbsd"
	if r.provCmdApplicable(cmd, 0) {
		t.Fatal("linux command must not apply on openbsd guest")
	}
}

// RouterOS guests banner ROSSSH — provision must route to the
// RouterOS dialect: /system identity, /user, /ip service, /tool
// fetch, raw CLI commands. Not one POSIX/PowerShell word may reach
// the guest — RouterOS CLI can't parse sudo, uname or winget.
func TestProvisionRouterOS(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServerBanner(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		return "", 0
	}, "SSH-2.0-ROSSSH")
	r, dir := testRunCtx(t)
	r.profileDir = dir
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Hostname = "chr-1"
	r.p.Locale.Timezone = "Europe/Madrid"
	r.p.Provision.Users = []ProvUser{
		{Name: "netops", Sudo: true, Key: "ssh-ed25519 AAAA test"},
	}
	r.p.Provision.Services = []string{"ssh"}
	r.p.Provision.Commands = append(r.p.Provision.Commands, ProvCommand{Name: "export", Run: "/export terse"})
	src := filepath.Join(dir, "fw.rsc")
	os.WriteFile(src, []byte("/system script add name=hello\n"), 0o600)
	r.p.Provision.Files = append(r.p.Provision.Files, struct {
		Source      string `toml:"source"`
		Destination string `toml:"destination"`
		Mode        string `toml:"mode"`
		Owner       string `toml:"owner"`
	}{Source: "fw.rsc", Destination: "/flash/cfg/fw.rsc"})

	if err := r.provision(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	joined := strings.Join(ran, "|")
	mu.Unlock()
	for _, want := range []string{
		`/system identity set name="chr-1"`,
		`/system clock set time-zone-name="Europe/Madrid"`,
		`/user add name="netops" group=full`,
		`/user ssh-keys import`,
		`/ip service set [find name="ssh"] disabled=no`,
		`/tool fetch`,
		`/export terse`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("RouterOS guest never saw %q in %s", want, joined)
		}
	}
	for _, banned := range []string{"uname", "sudo ", "systemctl", "winget",
		"powershell", "useradd", "/bin/sh", "sh -c"} {
		if strings.Contains(joined, banned) {
			t.Fatalf("RouterOS guest got a foreign dialect command %q in %s",
				banned, joined)
		}
	}
}

// Verify over a ROSSSH banner compiles checks into RouterOS CLI —
// no systemctl, no POSIX probes.
func TestVerifyRouterOSDialect(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServerBanner(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		if strings.Contains(cmd, "resource get") {
			return "4096\n", 0
		}
		return "", 0
	}, "SSH-2.0-ROSSSH")
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Verify = []VerifyCheck{
		{Name: "svc", Type: "service", Service: "ssh"},
		{Name: "mem", Type: "metric", Metric: "mem-total-mb", Op: ">=", Value: 1024},
	}
	if err := r.verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	joined := strings.Join(ran, "|")
	mu.Unlock()
	for _, want := range []string{"/ip service print", "/system resource get"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("verify never emitted %q in %s", want, joined)
		}
	}
	if strings.Contains(joined, "systemctl") || strings.Contains(joined, "uname") {
		t.Fatalf("verify leaked POSIX into RouterOS: %s", joined)
	}
}

// Windows OpenSSH banners OpenSSH_for_Windows — provision routes to
// PowerShell (winget/choco + New-LocalUser), verify compiles PS too.
func TestProvisionWindowsBanner(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServerBanner(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		return "", 0
	}, "SSH-2.0-OpenSSH_for_Windows_9.5")
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Provision.Packages = []string{"git"}
	r.p.Provision.Users = []ProvUser{{Name: "ci"}}
	r.p.Verify = []VerifyCheck{
		{Name: "svc", Type: "service", Service: "sshd"},
	}
	if err := r.provision(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := r.verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	joined := strings.Join(ran, "|")
	mu.Unlock()
	for _, want := range []string{"winget", "New-LocalUser", "Get-Service"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Windows guest never saw %q in %s", want, joined)
		}
	}
	for _, banned := range []string{"useradd", "apt-get", "sudo ", "systemctl"} {
		if strings.Contains(joined, banned) {
			t.Fatalf("Windows guest got POSIX command %q in %s", banned, joined)
		}
	}
}

// Purpose roles translate packages for the guest's real manager and
// run their toolchain commands before the user's own — a Fedora
// guest sees gcc-c++ (never g++) and the profile's command last.
func TestProvisionPurposesTranslate(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		ran = append(ran, cmd)
		mu.Unlock()
		switch {
		case strings.Contains(cmd, "uname -s"):
			return "Linux\n", 0
		case strings.Contains(cmd, "command -v dnf"):
			return "", 0
		case strings.Contains(cmd, "command -v systemctl"):
			return "", 0
		case strings.Contains(cmd, "command -v sudo"):
			return "", 0
		case strings.Contains(cmd, "make all"):
			return "", 0
		case strings.Contains(cmd, "install"):
			return "", 0 // package installs succeed
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Provision.Purposes = []string{"cpp", "python"}
	expandPurposes(r.p)
	r.p.Provision.Commands = append(r.p.Provision.Commands,
		ProvCommand{Name: "mine", Run: "make all"})
	if err := r.provision(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	joined := strings.Join(ran, "|")
	mu.Unlock()
	if !strings.Contains(joined, "gcc-c++") {
		t.Fatalf("dnf guest must see gcc-c++ (translated): %s", joined)
	}
	if strings.Contains(joined, "install 'g++'") || strings.Contains(joined, "install g++") {
		t.Fatalf("dnf guest got untranslated g++: %s", joined)
	}
	// python3-venv drops on dnf — nothing installs it.
	if strings.Contains(joined, "venv") {
		t.Fatalf("dnf guest must not install python3-venv: %s", joined)
	}
	_ = dir
}

// TestVerifyRepair: a failed check with a repair command runs it and
// re-checks once — repaired flips the verdict and the evidence row
// proves the fix ran (verify.repair events bound the action).
func TestVerifyRepair(t *testing.T) {
	var mu sync.Mutex
	fixed := false
	pkgInstalled := false
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "uname -s"):
			return "Linux\n", 0
		case strings.Contains(cmd, "command -v apt-get"):
			return "/usr/bin/apt-get\n", 0
		case strings.Contains(cmd, "install") && strings.Contains(cmd, "mypkg"):
			pkgInstalled = true
			return "", 0
		case strings.Contains(cmd, "fix-it"):
			fixed = true
			return "", 0
		case strings.Contains(cmd, "needs-fix"):
			if fixed {
				return "ok\n", 0
			}
			return "missing\n", 1
		case strings.Contains(cmd, "needs-pkg"):
			if pkgInstalled {
				return "ok\n", 0
			}
			return "missing\n", 1
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Verify = []VerifyCheck{
		{Name: "fixable", Run: "needs-fix", Repair: "fix-it", Capability: "test-cap"},
		{Name: "pkgless", Run: "needs-pkg", RepairPkgs: []string{"mypkg"}},
		{Name: "unfixable", Run: "nope", Repair: "fix-nothing"},
	}
	err := r.verify(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unfixable") {
		t.Fatalf("unrepaired required failure must still fail: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(r.artDir, "verify-results.json"))
	var rows []struct {
		Name, Status, Capability string
		Repaired                 bool
	}
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatalf("verify-results.json: %v", err)
	}
	byName := map[string]struct {
		Status, Capability string
		Repaired           bool
	}{}
	for _, row := range rows {
		byName[row.Name] = struct {
			Status, Capability string
			Repaired           bool
		}{row.Status, row.Capability, row.Repaired}
	}
	if len(rows) != 3 || byName["fixable"].Status != "passed" ||
		!byName["fixable"].Repaired {
		t.Fatalf("fixable must report passed+repaired: %+v", rows)
	}
	if byName["fixable"].Capability != "test-cap" {
		t.Fatalf("capability not exported: %+v", rows[0])
	}
	if byName["pkgless"].Status != "passed" || !byName["pkgless"].Repaired ||
		!pkgInstalled {
		t.Fatalf("repair_packages must install then pass: %+v installed=%v",
			byName["pkgless"], pkgInstalled)
	}
	if byName["unfixable"].Status != "failed" || byName["unfixable"].Repaired {
		t.Fatalf("unfixable must report failed without repaired: %+v", rows)
	}
}

// TestVerifyRepairLevels: repair_level gates auto-execution —
// confirm levels emit pending-approval and leave the check failed
// unless automation.repair_approve grants them; manual-only reports
// manual-required and never runs, whatever is approved.
// A version check's expect is the compiled comparison operand, not
// an output substring — the verdict comes from the probe's rc alone.
func TestVerifyVersionMatch(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		switch {
		case strings.Contains(cmd, "uname -s"):
			return "Linux\n", 0
		case strings.Contains(cmd, "'docker' --version"):
			// The stub answers the whole compiled probe; emulate
			// "24.0.7 vs 20.10": the < fragment asks lo==v which
			// fails — rc 1; the >= fragment passes — rc 0.
			if strings.Contains(cmd, `test "$lo" = "$v"`) {
				return "actual: 24.0.7\n", 1
			}
			return "actual: 24.0.7\n", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	r.sshPort = srv.port()
	r.p.Verify = []VerifyCheck{
		{Name: "docker-min", Type: "version", Bin: "docker",
			Op: ">=", Expect: "20.10", Severity: "required"},
		{Name: "docker-low", Type: "version", Bin: "docker",
			Op: "<", Expect: "20.10", Severity: "warning"},
	}
	if err := r.verify(context.Background()); err != nil {
		t.Fatalf("version run: %v", err)
	}
	r.e.close()
	b, _ := os.ReadFile(filepath.Join(r.artDir, "verify-results.json"))
	var rows []map[string]any
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatalf("verify-results.json: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %+v", rows)
	}
	byName := map[string]map[string]any{}
	for _, r := range rows {
		byName[r["name"].(string)] = r
	}
	// 24.0.7 >= 20.10 must PASS even though the probe output never
	// contains the literal "20.10".
	if byName["docker-min"]["status"] != "passed" {
		t.Fatalf("docker-min should pass: %+v", byName["docker-min"])
	}
	if byName["docker-min"]["expected"] != ">= 20.10" {
		t.Fatalf("expected field should carry 'op version': %+v",
			byName["docker-min"])
	}
	if byName["docker-low"]["status"] != "failed" {
		t.Fatalf("docker-low should fail: %+v", byName["docker-low"])
	}
}

func TestVerifyRepairLevels(t *testing.T) {
	var mu sync.Mutex
	fixed := false
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(cmd, "uname -s"):
			return "Linux\n", 0
		case strings.Contains(cmd, "command -v apt-get"):
			return "/usr/bin/apt-get\n", 0
		case strings.Contains(cmd, "fix-priv"):
			fixed = true
			return "", 0
		case strings.Contains(cmd, "needs-priv"):
			if fixed {
				return "ok\n", 0
			}
			return "missing\n", 1
		}
		return "", 1
	})
	newRun := func(approve []string) *runCtx {
		r, dir := testRunCtx(t)
		r.artDir = filepath.Join(dir, "art")
		os.MkdirAll(r.artDir, 0o755)
		r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
		r.sshPort = srv.port()
		r.p.Automation.RepairApprove = approve
		return r
	}
	readRows := func(r *runCtx) []map[string]any {
		b, _ := os.ReadFile(filepath.Join(r.artDir, "verify-results.json"))
		var rows []map[string]any
		if err := json.Unmarshal(b, &rows); err != nil {
			t.Fatalf("verify-results.json: %v", err)
		}
		return rows
	}
	gated := VerifyCheck{
		Name: "priv", Run: "needs-priv", Severity: "warning",
		Repair: "fix-priv", RepairAs: "root",
		RepairLevel: "privileged-confirm", RepairRisk: "low",
		RepairFlags: []string{"changes-permissions"},
	}

	// Unapproved — the repair is reported, not run; verdict fails
	// with repairPending.
	r := newRun(nil)
	r.p.Verify = []VerifyCheck{gated}
	if err := r.verify(context.Background()); err != nil {
		t.Fatalf("warning-severity failure must not fail the run: %v", err)
	}
	r.e.close()
	rows := readRows(r)
	if len(rows) != 1 || rows[0]["status"] != "failed" ||
		rows[0]["repairPending"] != true ||
		rows[0]["repairLevel"] != "privileged-confirm" {
		t.Fatalf("gated repair must report failed+repairPending: %+v", rows)
	}
	mu.Lock()
	if fixed {
		t.Fatal("unapproved privileged repair ran")
	}
	mu.Unlock()
	eb, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(eb), `"pending-approval"`) {
		t.Fatalf("pending-approval event missing:\n%s", eb)
	}

	// Approved — the repair runs and the check repairs.
	r = newRun([]string{"privileged-confirm"})
	r.p.Verify = []VerifyCheck{gated}
	if err := r.verify(context.Background()); err != nil {
		t.Fatalf("approved repair run: %v", err)
	}
	r.e.close()
	rows = readRows(r)
	if len(rows) != 1 || rows[0]["status"] != "passed" ||
		rows[0]["repaired"] != true {
		t.Fatalf("approved repair must pass+repaired: %+v", rows)
	}

	// manual-only is never auto-run — even under "all".
	fixed = false
	r = newRun([]string{"all"})
	r.p.Verify = []VerifyCheck{{
		Name: "manual", Run: "needs-priv", Severity: "warning",
		Repair: "fix-priv", RepairLevel: "manual-only"}}
	if err := r.verify(context.Background()); err != nil {
		t.Fatalf("manual-only run: %v", err)
	}
	r.e.close()
	rows = readRows(r)
	if len(rows) != 1 || rows[0]["status"] != "failed" ||
		rows[0]["repairPending"] != true {
		t.Fatalf("manual-only must stay failed+pending: %+v", rows)
	}
	mu.Lock()
	defer mu.Unlock()
	if fixed {
		t.Fatal("manual-only repair ran")
	}
}

// TestVerifyRepairCascade: post_repair_checks re-verifies an earlier
// failure after the root cause is fixed — and a check deferred as
// blocked gets to run once its dependency flips back to passed.
func TestVerifyRepairCascade(t *testing.T) {
	var mu sync.Mutex
	aFixed := false
	srv := startSSHServer(t, func(cmd string) (string, int) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(cmd, "uname -s"):
			return "Linux\n", 0
		case strings.Contains(cmd, "command -v apt-get"):
			return "/usr/bin/apt-get\n", 0
		case strings.Contains(cmd, "gate-probe"):
			// Keeps `a` in a later batch than `b` — the cascade is
			// deterministic: b's failure is terminal before a's
			// repair re-verifies it.
			time.Sleep(100 * time.Millisecond)
			return "ok\n", 0
		case strings.Contains(cmd, "a-fix"):
			aFixed = true
			return "", 0
		case strings.Contains(cmd, "a-probe"), strings.Contains(cmd, "b-probe"):
			if aFixed {
				return "ok\n", 0
			}
			return "down\n", 1
		case strings.Contains(cmd, "c-probe"):
			return "ok\n", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Verify = []VerifyCheck{
		{Name: "b", Run: "b-probe"},
		{Name: "gate", Run: "gate-probe"},
		{Name: "a", Run: "a-probe", Needs: []string{"gate"},
			Repair: "a-fix", RepairPost: []string{"b"}},
		{Name: "c", Run: "c-probe", Needs: []string{"b"}},
	}
	if err := r.verify(context.Background()); err != nil {
		t.Fatalf("repaired cascade must pass: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(r.artDir, "verify-results.json"))
	var rows []map[string]any
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatalf("verify-results.json: %v", err)
	}
	// b gets two rows: the stale failure and the post-repair verdict.
	var bRows []map[string]any
	for _, row := range rows {
		if row["name"] == "b" {
			bRows = append(bRows, row)
		}
	}
	if len(bRows) != 2 || bRows[0]["status"] != "failed" ||
		bRows[1]["status"] != "passed" || bRows[1]["postRepairOf"] != "a" {
		t.Fatalf("b must carry failed→passed(postRepairOf=a): %+v", bRows)
	}
	// c ran — not blocked — because b flipped back to passed.
	for _, row := range rows {
		if row["name"] == "c" && row["status"] != "passed" {
			t.Fatalf("c should have run after b re-passed: %+v", rows)
		}
	}
}
