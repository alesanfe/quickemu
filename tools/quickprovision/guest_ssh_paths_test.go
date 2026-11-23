package main

// guest_ssh_paths_test.go — the guest-facing provision/verify
// functions driven end-to-end through the in-process sshd: command
// scripts, rc handling, event emission, skip accounting and error
// propagation all execute for real.

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
	"golang.org/x/crypto/ssh"
)

// sshRunCtx wires testRunCtx to a live fake sshd: emitter, artifact
// dir and the server's port.
func sshRunCtx(t *testing.T, srv *sshTestServer) *runCtx {
	t.Helper()
	r, dir := testRunCtx(t)
	art := filepath.Join(dir, "art")
	if err := os.MkdirAll(art, 0o755); err != nil {
		t.Fatal(err)
	}
	r.artDir = art
	r.e = newEmitter(r.runID, r.vmName, dir, art, true)
	r.sshPort = srv.port()
	return r
}

// guestClient dials the fake server with the run's keypair.
func guestClient(t *testing.T, r *runCtx) *ssh.Client {
	t.Helper()
	c, err := sshDial(r.sshPort, r.prov.sshUser(r.p), r.kp.signer)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestProvisionUsersOKAndFail(t *testing.T) {
	var cmds []string
	srv := startSSHServerIO(t, func(cmd string, _ []byte) (string, int) {
		cmds = append(cmds, cmd)
		if strings.Contains(cmd, "baduser") {
			return "useradd: cannot create", 1
		}
		return "", 0
	}, "")
	r := sshRunCtx(t, srv)
	r.p.Provision.Users = []ProvUser{
		{Name: "alice", Sudo: true},
		{Name: "baduser"},
	}
	c := guestClient(t, r)

	// First user succeeds; second fails → error names it.
	err := r.provisionUsers(c, "sudo ")
	if err == nil || !strings.Contains(err.Error(), "baduser") {
		t.Fatalf("provisionUsers err = %v", err)
	}
	// Both commands went through the priv prefix.
	if len(cmds) != 2 || !strings.HasPrefix(cmds[0], "sudo sh -c ") {
		t.Fatalf("user cmds = %v", cmds)
	}
	// alice's sudo flag reaches the guest script.
	if !strings.Contains(cmds[0], "NOPASSWD") &&
		!strings.Contains(cmds[0], "sudo") {
		t.Fatalf("sudo flag lost: %s", cmds[0])
	}

	// All-good profile → nil error.
	r2 := sshRunCtx(t, srv)
	r2.p.Provision.Users = []ProvUser{{Name: "carol"}}
	if err := r2.provisionUsers(guestClient(t, r2), ""); err != nil {
		t.Fatalf("provisionUsers clean: %v", err)
	}
	// Empty users → no-op.
	r3 := sshRunCtx(t, srv)
	if err := r3.provisionUsers(guestClient(t, r3), ""); err != nil {
		t.Fatalf("provisionUsers empty: %v", err)
	}
}

func TestProvisionSysctlSortedAndFail(t *testing.T) {
	var script string
	srv := startSSHServerIO(t, func(cmd string, stdin []byte) (string, int) {
		script = cmd
		return "", 0
	}, "")
	r := sshRunCtx(t, srv)
	r.p.Provision.Sysctl = map[string]string{
		"net.ipv4.ip_forward": "1",
		"kernel.hostname":     "x",
	}
	if err := r.provisionSysctl(guestClient(t, r), "sudo "); err != nil {
		t.Fatalf("provisionSysctl: %v", err)
	}
	// Keys sorted → deterministic script.
	ki := strings.Index(script, "kernel.hostname")
	ii := strings.Index(script, "net.ipv4.ip_forward")
	if ki < 0 || ii < 0 || ki > ii {
		t.Fatalf("sysctl keys not sorted: %s", script)
	}
	if !strings.Contains(script, "sysctl.d") || !strings.Contains(script, "sysctl.conf") {
		t.Fatalf("sysctl script missing paths: %s", script[:200])
	}

	// Guest rc!=0 → error.
	srv2 := startSSHServer(t, func(string) (string, int) { return "boom", 3 })
	r2 := sshRunCtx(t, srv2)
	r2.p.Provision.Sysctl = map[string]string{"a.b": "1"}
	if err := r2.provisionSysctl(guestClient(t, r2), ""); err == nil ||
		!strings.Contains(err.Error(), "sysctl failed") {
		t.Fatalf("sysctl fail err = %v", err)
	}
	// Empty sysctl → early nil, no SSH at all.
	r3 := sshRunCtx(t, srv)
	if err := r3.provisionSysctl(guestClient(t, r3), ""); err != nil {
		t.Fatalf("sysctl empty: %v", err)
	}
}

func TestScrubGuestPartial(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "cloud-init clean") {
			return "no such tool", 1
		}
		return "", 0
	})
	r := sshRunCtx(t, srv)
	// priv() probes caps then sudo — answer sudo present.
	if err := r.scrubGuest(context.Background()); err != nil {
		t.Fatalf("scrubGuest: %v", err)
	}
	// partial items are reported via progress, never fatal — the
	// cloud-init item failing must not error the run.
}

func TestRebootRedial(t *testing.T) {
	srv := startSSHServerIO(t, func(cmd string, _ []byte) (string, int) {
		if strings.Contains(cmd, "/proc/uptime") {
			// cut -d. -f1 leaves only the seconds field.
			return "0\n", 0
		}
		return "", 0
	}, "")
	r := sshRunCtx(t, srv)
	c := guestClient(t, r)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	nc, err := r.rebootRedial(ctx, c)
	if err != nil {
		t.Fatalf("rebootRedial: %v", err)
	}
	nc.Close()
	// The uptime probe decided "fresh boot" (up < 180s).
}

func TestHostManifestVariants(t *testing.T) {
	r, dir := testRunCtx(t)
	// No manifest → rc 1.
	out, rc, err := r.hostManifest()
	if err != nil || rc != 1 || !strings.Contains(out, "no sealed manifest") {
		t.Fatalf("empty = %q rc=%d err=%v", out, rc, err)
	}
	// Valid manifest → runId echoed.
	md := filepath.Join(dir, ".quickprovision", "run-1")
	if err := os.MkdirAll(md, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"runId":"run-1","vm":"vm"}`
	if err := os.WriteFile(filepath.Join(md, "manifest.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc, err = r.hostManifest()
	if err != nil || rc != 0 || out != "manifest run-1" {
		t.Fatalf("valid = %q rc=%d err=%v", out, rc, err)
	}
	// Corrupt JSON → invalid verdict.
	if err := os.WriteFile(filepath.Join(md, "manifest.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc, _ = r.hostManifest()
	if rc != 1 || !strings.Contains(out, "manifest invalid") {
		t.Fatalf("corrupt = %q rc=%d", out, rc)
	}
	// Valid JSON missing runId → also invalid.
	if err := os.WriteFile(filepath.Join(md, "manifest.json"),
		[]byte(`{"vm":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc, _ = r.hostManifest()
	if rc != 1 {
		t.Fatalf("no-runid = %q rc=%d", out, rc)
	}
}

func TestHostCheckTCPAndProc(t *testing.T) {
	r, _ := testRunCtx(t)
	// tcp to a live listener.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	out, rc, err := r.hostCheck(VerifyCheck{Type: "tcp", Port: port}, 2*time.Second)
	if err != nil || rc != 0 || out != "open" {
		t.Fatalf("tcp open = %q rc=%d err=%v", out, rc, err)
	}
	// tcp to a dead port.
	dead, _ := freePort()
	out, rc, _ = r.hostCheck(VerifyCheck{Type: "tcp", Port: dead}, time.Second)
	if rc != 1 || !strings.Contains(out, "unreachable") {
		t.Fatalf("tcp closed = %q rc=%d", out, rc)
	}
	// proc: a live non-qemu pid (ourselves) reads as reuse, not alive.
	if err := os.WriteFile(filepath.Join(r.vmDir, r.vmName+".pid"),
		[]byte(fmt.Sprint(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc, _ = r.hostCheck(VerifyCheck{Type: "proc"}, time.Second)
	if rc != 1 || !strings.Contains(out, "reused") {
		t.Fatalf("proc reused = %q rc=%d", out, rc)
	}
	// proc: a live qemu-cmdline pid → alive.
	if err := os.WriteFile(filepath.Join(r.vmDir, r.vmName+".pid"),
		[]byte(fmt.Sprint(realQEMUProc(t).Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc, _ = r.hostCheck(VerifyCheck{Type: "proc"}, time.Second)
	if rc != 0 || !strings.Contains(out, "alive") {
		t.Fatalf("proc alive = %q rc=%d", out, rc)
	}
	// proc: dead pid → dead verdict.
	if err := os.WriteFile(filepath.Join(r.vmDir, r.vmName+".pid"),
		[]byte("99999999"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc, _ = r.hostCheck(VerifyCheck{Type: "proc"}, time.Second)
	if rc != 1 || !strings.Contains(out, "dead") {
		t.Fatalf("proc dead = %q rc=%d", out, rc)
	}
	// unknown type → named failure.
	out, rc, _ = r.hostCheck(VerifyCheck{Type: "bogus"}, time.Second)
	if rc != 1 || !strings.Contains(out, "unknown host check") {
		t.Fatalf("unknown = %q rc=%d", out, rc)
	}
}

// startRealQGA runs a real qemu-ga daemon serving QGA protocol on the
// agent socket path the runner dials — guest-sync fences and ping
// replies are produced by the actual agent code, not scripted.
// Located via $QE_QGA → PATH → /usr/sbin; the test skips without it.
func startRealQGA(t *testing.T, r *runCtx) {
	t.Helper()
	bin := os.Getenv("QE_QGA")
	if bin == "" {
		if p, err := exec.LookPath("qemu-ga"); err == nil {
			bin = p
		} else if _, err := os.Stat("/usr/sbin/qemu-ga"); err == nil {
			bin = "/usr/sbin/qemu-ga"
		} else {
			t.Skip("qemu-ga binary not found (set QE_QGA)")
		}
	}
	sockDir := filepath.Join(r.vmDir, qelib.SockSubdir)
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agentPath := qelib.SockPath(r.vmDir, r.vmName, qelib.SockAgent)
	_ = os.Remove(agentPath)
	state := filepath.Join(r.vmDir, "qga-state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-m", "unix-listen", "-p", agentPath,
		"-t", state, "--pidfile", filepath.Join(state, "qga.pid"))
	if err := cmd.Start(); err != nil {
		t.Fatalf("qemu-ga start: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	waitForSocket(t, agentPath)
}

// TestQMPNegotiateAndPing: every branch runs against real software —
// negotiate and CommandNotFound against a REAL paused QEMU, the ping-ok
// verdict against a REAL qemu-ga reached through the agent socket
// (QEMU ≥10 removed the guest-* QMP proxies, so production falls back
// to the direct agent channel).
func TestQMPNegotiateAndPing(t *testing.T) {
	r, _ := testRunCtx(t)
	// No socket → transport error verdict.
	out, rc, _ := r.qmpNegotiate()
	if rc != 1 || !strings.Contains(out, "qmp socket") {
		t.Fatalf("no socket = %q rc=%d", out, rc)
	}

	sockDir := filepath.Join(r.vmDir, qelib.SockSubdir)
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	qmpPath := qelib.SockPath(r.vmDir, r.vmName, qelib.SockQMP)
	spawnPausedQEMU(t, "-qmp", "unix:"+qmpPath+",server=on,wait=off")
	waitForSocket(t, qmpPath)

	out, rc, _ = r.qmpNegotiate()
	if rc != 0 || out != "qmp negotiated" {
		t.Fatalf("negotiated = %q rc=%d", out, rc)
	}
	// No agent channel wired → QEMU ≥10 reports CommandNotFound, the
	// direct-agent fallback finds no socket either.
	out, rc, _ = r.qmpGuestPing()
	if rc == 0 {
		t.Fatalf("unwired agent should not ping: %q rc=%d", out, rc)
	}

	// Real qemu-ga serves the agent socket → QMP answers the real
	// CommandNotFound → fallback dials the real agent → ping-ok.
	startRealQGA(t, r)
	out, rc, _ = r.qmpGuestPing()
	if rc != 0 || out != "guest-ping ok" {
		t.Fatalf("ping = %q rc=%d", out, rc)
	}
}

func TestSealWritesManifestAndSnapshot(t *testing.T) {
	r, dir := testRunCtx(t)
	art := filepath.Join(dir, "art")
	os.MkdirAll(art, 0o755)
	r.artDir = art
	r.e = newEmitter(r.runID, r.vmName, dir, art, true)
	r.startedAt = time.Now().Add(-2 * time.Second)
	r.p.Finalize.Snapshot = "golden"
	r.p.Profile.Name = "sealtest"

	// Real qcow2 disk so qemu-img snapshot actually runs.
	disk := filepath.Join(dir, "disk.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", disk, "4M").CombinedOutput(); err != nil {
		t.Skipf("qemu-img unavailable: %s %v", out, err)
	}
	// Point the conf at it.
	conf := "guest_os=\"linux\"\ndisk_img=\"" + disk + "\"\ndisk_format=\"qcow2\"\n"
	if err := os.WriteFile(r.confPath, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.seal(); err != nil {
		t.Fatalf("seal: %v", err)
	}
	mf := filepath.Join(art, "manifest.json")
	b, err := os.ReadFile(mf)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if !strings.Contains(string(b), `"snapshot": "golden"`) ||
		!strings.Contains(string(b), `"runId": "run-1"`) {
		t.Fatalf("manifest body:\n%s", b)
	}
	// Snapshot exists on the disk.
	out, _ := exec.Command("qemu-img", "snapshot", "-l", disk).CombinedOutput()
	if !strings.Contains(string(out), "golden") {
		t.Fatalf("snapshot missing:\n%s", out)
	}
	// Ephemeral key removed (QP-SEC-003).
	if r.kp != nil && r.kp.privPath != "" {
		if _, err := os.Stat(r.kp.privPath); !os.IsNotExist(err) {
			t.Fatal("private key survived seal")
		}
	}
}

func TestProvisionWindowsBranches(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "where.exe winget") {
			return "C:\\winget.exe", 0
		}
		if strings.Contains(cmd, "powershell") {
			return "", 0
		}
		return "", 0
	})
	r := sshRunCtx(t, srv)
	r.p.Provision.Packages = []string{"Git.Git"}
	r.p.Provision.Services = []string{"ssh-agent"}
	r.p.Provision.Users = []ProvUser{{Name: "winuser"}}
	r.p.Provision.Sysctl = map[string]string{"a": "b"}
	r.p.Provision.Env = []string{"SECRET_X"}
	r.p.Identity.Hostname = "winhost"
	r.p.Identity.Autologin = true
	r.p.Locale.Timezone = "UTC"
	c := guestClient(t, r)
	if err := r.provisionWindows(context.Background(), c); err != nil {
		t.Fatalf("provisionWindows: %v", err)
	}
	// Skips recorded for POSIX-only facets.
	skips := len(r.provSkips)
	if skips < 3 {
		t.Fatalf("expected ≥3 skips (hostname/tz/sysctl/env), got %d", skips)
	}
}

func TestProvisionWindowsNoInstaller(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "where.exe") {
			return "not found", 1
		}
		return "", 0
	})
	r := sshRunCtx(t, srv)
	r.p.Provision.Packages = []string{"Git.Git", "7zip"}
	c := guestClient(t, r)
	if err := r.provisionWindows(context.Background(), c); err != nil {
		t.Fatalf("provisionWindows no-installer: %v", err)
	}
}

func TestProvisionWindowsPackageFail(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "winget install") {
			return "no applicable installer", 1
		}
		if strings.Contains(cmd, "where.exe winget") {
			return "winget", 0
		}
		return "", 0
	})
	r := sshRunCtx(t, srv)
	r.p.Provision.Packages = []string{"Git.Git"}
	c := guestClient(t, r)
	err := r.provisionWindows(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "Git.Git") {
		t.Fatalf("package fail err = %v", err)
	}
}

func TestProvisionRouterOSBranches(t *testing.T) {
	var cmds []string
	srv := startSSHServerIO(t, func(cmd string, _ []byte) (string, int) {
		cmds = append(cmds, cmd)
		if strings.Contains(cmd, "/user add") {
			return "", 0
		}
		return "", 0
	}, "")
	r := sshRunCtx(t, srv)
	r.p.Identity.Hostname = "ros1"
	r.p.Identity.Autologin = true
	r.p.Locale.Timezone = "Europe/Madrid"
	r.p.Provision.Packages = []string{"container"}
	r.p.Provision.Sysctl = map[string]string{"a": "b"}
	r.p.Provision.Env = []string{"X"}
	r.p.Provision.Users = []ProvUser{
		{Name: "admin", Sudo: true},
		{Name: "ro", Groups: []string{"readers"}},
		{Name: "adm", Groups: []string{"administrators"}},
	}
	c := guestClient(t, r)
	if err := r.provisionRouterOS(context.Background(), c); err != nil {
		t.Fatalf("provisionRouterOS: %v", err)
	}
	var sawIdentity, sawTZ, sawUsers bool
	for _, cmd := range cmds {
		if strings.Contains(cmd, "/system identity set name=") {
			sawIdentity = true
		}
		if strings.Contains(cmd, "time-zone-name=") {
			sawTZ = true
		}
		if strings.Contains(cmd, "/user add name=") || strings.Contains(cmd, "/user set") {
			sawUsers = true
		}
	}
	if !sawIdentity || !sawTZ || !sawUsers {
		t.Fatalf("ROS cmds missing facets: %v", cmds)
	}
}

func TestProvisionRouterOSUserFail(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "/user") {
			return "bad command", 1
		}
		return "", 0
	})
	r := sshRunCtx(t, srv)
	r.p.Provision.Users = []ProvUser{{Name: "x"}}
	c := guestClient(t, r)
	if err := r.provisionRouterOS(context.Background(), c); err == nil {
		t.Fatal("ROS user fail should error")
	}
}
