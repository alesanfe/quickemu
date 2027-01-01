package main

// provision_guest_test.go — guest provisioning over fake SSH: provision pipeline branches, desktop autologin, caps/priv probes, dialect detection, dep tables.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- provision(): remaining pipeline branches over fake SSH -----------

// provisionFixture wires a runCtx to an in-process sshd with a
// scriptable handler — the same harness flow_test uses, minus the
// per-test boilerplate.
func provisionFixture(t *testing.T, handler func(string) (string, int)) (*runCtx, string) {
	t.Helper()
	srv := startSSHServer(t, handler)
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	t.Cleanup(func() { r.e.close() })
	r.sshPort = srv.port()
	return r, dir
}

// The caps probe's one-shot payload resolves pm+svc+escalation —
// returning it exercises probeGuestCaps' parse path so the sequential
// detectors never run.
func capsHandler(t *testing.T, caps string, ran *[]string) func(string) (string, int) {
	return func(cmd string) (string, int) {
		*ran = append(*ran, cmd)
		if strings.Contains(cmd, "pm:${PM") {
			return caps + "\n", 0
		}
		return "", 0
	}
}

// Full pipeline on the caps path: identity failures, package+service
// translate, file upload with owner, command elevation matrix and a
// platform-gated skip — every branch in one pass.
func TestProvisionCapsPathEdges(t *testing.T) {
	var ran []string
	r, dir := provisionFixture(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "pm:${PM"):
			return "pm:dnf svc:systemd esc:sudo\n", 0
		case strings.Contains(cmd, "hostnamectl") ||
			strings.Contains(cmd, "timedatectl"):
			return "no such tool\n", 1 // not-applied branches
		case strings.Contains(cmd, "uname"):
			return "Linux\n", 0
		case strings.Contains(cmd, "id -u"):
			return "", 0 // sudo poll: root-or-sudo present → break
		}
		return "", 0
	})
	r.profileDir = dir
	r.p.Identity.Hostname = "edge-host"
	r.p.Locale.Timezone = "Europe/Madrid"
	r.p.Provision.Packages = []string{"build-essential", "python3-venv"}
	r.p.Provision.Services = []string{"smbd", "cron"}
	src := filepath.Join(dir, "rel.txt")
	os.WriteFile(src, []byte("rel-payload"), 0o600)
	r.p.Provision.Files = append(r.p.Provision.Files,
		struct {
			Source      string `toml:"source"`
			Destination string `toml:"destination"`
			Mode        string `toml:"mode"`
			Owner       string `toml:"owner"`
		}{Source: "rel.txt", Destination: "/etc/rel.txt"},
		struct {
			Source      string `toml:"source"`
			Destination string `toml:"destination"`
			Mode        string `toml:"mode"`
			Owner       string `toml:"owner"`
		}{Source: src, Destination: "/etc/abs.txt", Mode: "0600", Owner: "root:root"})
	r.p.Provision.Commands = append(r.p.Provision.Commands,
		ProvCommand{Name: "plain", Run: "echo hi"},
		ProvCommand{Name: "asroot", Run: "id -u", As: "root"},
		ProvCommand{Name: "asuser", Run: "id -u", As: "nobody"},
		ProvCommand{Name: "winonly", Run: "WINONLY_MARKER", Platforms: []string{"windows"}})
	r.p.Provision.Users = append(r.p.Provision.Users, ProvUser{Name: "extra", Shell: "/bin/sh", Sudo: true})
	r.p.Provision.Sysctl = map[string]string{"net.ipv4.ip_forward": "1"}
	if err := r.provision(context.Background()); err != nil {
		t.Fatalf("provision: %v", err)
	}
	joined := strings.Join(ran, "|")
	for _, want := range []string{
		"dnf install -y", "gcc", "make", // build-essential expands
		"'smb'", "'crond'", // svcTranslate dnf aliases
		"sudo tee", "chown", "rel.txt",
		"sh -c", "-u 'nobody'",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("guest never saw %q in %s", want, joined)
		}
	}
	// The platform-gated command must not have run.
	if strings.Contains(joined, "WINONLY_MARKER") {
		t.Fatal("windows-gated command reached a linux guest")
	}
}

// Sequential detectors when the one-shot probe fails to parse: apk is
// found by the pm loop, openrc by the svc loop, sudo by the esc probe.
func TestProvisionSequentialDetectors(t *testing.T) {
	var ran []string
	r, _ := provisionFixture(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "pm:${PM"):
			return "garbage-not-caps\n", 0 // Sscanf fails → sequential
		case strings.Contains(cmd, "apk add"):
			return "installed\n", 0
		case strings.Contains(cmd, "command -v apk"):
			return "", 0
		case strings.Contains(cmd, "command -v rc-service"):
			return "", 0 // openrc
		case strings.Contains(cmd, "command -v sudo"):
			return "", 0
		case strings.Contains(cmd, "uname"):
			return "Linux\n", 0
		}
		return "", 1 // every other probe misses
	})
	r.p.Provision.Packages = []string{"python3-venv", "htop"}
	r.p.Provision.Services = []string{"smbd", "cron"}
	if err := r.provision(context.Background()); err != nil {
		t.Fatalf("provision: %v", err)
	}
	joined := strings.Join(ran, "|")
	// apk translates smbd→samba, cron→crond — svc != declared fires.
	for _, want := range []string{"apk add", "rc-update add 'samba'",
		"rc-service 'samba' start", "rc-update add 'crond'"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
}

// pm/svc empty → packages and services skip with recorded reasons.
func TestProvisionNoManagersSkip(t *testing.T) {
	r, _ := provisionFixture(t, capsHandler(t,
		"pm:- svc:- esc:-", new([]string)))
	r.p.Provision.Packages = []string{"htop"}
	r.p.Provision.Services = []string{"cron"}
	if err := r.provision(context.Background()); err != nil {
		t.Fatalf("provision: %v", err)
	}
	if len(r.provSkips) == 0 {
		t.Fatal("empty-manager skips not recorded")
	}
	found := false
	for _, s := range r.provSkips {
		if s.Section == "packages" {
			found = true
		}
	}
	if !found {
		t.Fatalf("skips=%+v", r.provSkips)
	}
}

// Failure propagation: a failed package install, a missing file
// source and a failed tee each abort the run at their own step.
func TestProvisionFailureBranches(t *testing.T) {
	// Package install rc!=0 → named error.
	failSrv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "pm:${PM") {
			return "pm:apt svc:systemd esc:sudo\n", 0
		}
		if strings.Contains(cmd, "install -y") {
			return "E: no package\n", 1
		}
		return "", 0
	})
	r2, _ := testRunCtx(t)
	r2.artDir = t.TempDir()
	r2.e = newEmitter("r", "vm", r2.vmDir, r2.artDir, true)
	defer r2.e.close()
	r2.sshPort = failSrv.port()
	r2.p.Provision.Packages = []string{"htop"}
	if err := r2.provision(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "install") {
		t.Fatalf("install failure err=%v", err)
	}

	// Missing file source → provision.file failed + error.
	r3, _ := provisionFixture(t, capsHandler(t,
		"pm:apt svc:systemd esc:sudo", new([]string)))
	r3.p.Provision.Files = append(r3.p.Provision.Files,
		struct {
			Source      string `toml:"source"`
			Destination string `toml:"destination"`
			Mode        string `toml:"mode"`
			Owner       string `toml:"owner"`
		}{Source: "/nonexistent/blob", Destination: "/etc/x"})
	if err := r3.provision(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "provision file") {
		t.Fatalf("missing source err=%v", err)
	}

	// tee failure → provision.file failed + error.
	teeSrv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "pm:${PM") {
			return "pm:apt svc:systemd esc:sudo\n", 0
		}
		if strings.Contains(cmd, "sudo tee") {
			return "denied\n", 1
		}
		return "", 0
	})
	r4, dir4 := testRunCtx(t)
	r4.artDir = t.TempDir()
	r4.e = newEmitter("r", "vm", r4.vmDir, r4.artDir, true)
	defer r4.e.close()
	r4.sshPort = teeSrv.port()
	src := filepath.Join(dir4, "f.txt")
	os.WriteFile(src, []byte("x"), 0o600)
	r4.p.Provision.Files = append(r4.p.Provision.Files,
		struct {
			Source      string `toml:"source"`
			Destination string `toml:"destination"`
			Mode        string `toml:"mode"`
			Owner       string `toml:"owner"`
		}{Source: src, Destination: "/etc/f"})
	if err := r4.provision(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "write") {
		t.Fatalf("tee failure err=%v", err)
	}
}

// provisionWindows over a fake OpenSSH_for_Windows banner — every
// dialect branch: skips, winget/choco/neither, files via base64 PS,
// autologin reg writes, command gating.
func TestProvisionWindowsEdges(t *testing.T) {
	var ran []string
	srv := startSSHServerBanner(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "where.exe winget"):
			return "", 0
		case strings.Contains(cmd, "InstallationType"):
			return "Server Core\n", 0
		}
		return "", 0
	}, "SSH-2.0-OpenSSH_for_Windows_8.9")
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.profileDir = dir
	r.p.Identity.Hostname = "winhost"
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "admin"
	r.p.Identity.Password = "pw"
	r.p.Locale.Timezone = "UTC"
	r.p.Provision.Env = []string{"FOO"}
	r.p.Provision.Packages = []string{"Git.Git"}
	r.p.Provision.Services = []string{"ssh-agent"}
	r.p.Provision.Sysctl = map[string]string{"a": "b"}
	src := filepath.Join(dir, "win.txt")
	os.WriteFile(src, []byte("win-payload"), 0o600)
	r.p.Provision.Files = append(r.p.Provision.Files,
		struct {
			Source      string `toml:"source"`
			Destination string `toml:"destination"`
			Mode        string `toml:"mode"`
			Owner       string `toml:"owner"`
		}{Source: src, Destination: "C:\\dst.txt", Mode: "0600", Owner: "root"})
	r.p.Provision.Users = append(r.p.Provision.Users,
		ProvUser{Name: "extra", Shell: "powershell"})
	r.p.Provision.Commands = append(r.p.Provision.Commands,
		ProvCommand{Name: "wcmd", Run: "hostname"},
		ProvCommand{Name: "was", Run: "whoami", As: "nobody"},
		ProvCommand{Name: "wskip", Run: "WINONLY2", Platforms: []string{"macos"}})
	if err := r.provision(context.Background()); err != nil {
		t.Fatalf("windows provision: %v", err)
	}
	joined := strings.Join(ran, "|")
	for _, want := range []string{
		"winget install --id Git.Git", "Set-Service -Name 'ssh-agent'",
		"powershell", "Set-ItemProperty", "AutoAdminLogon", "DefaultUserName",
		"DefaultPassword", "hostname",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("windows guest never saw %q", want)
		}
	}
	if strings.Contains(joined, "WINONLY2") {
		t.Fatal("linux-gated command reached windows guest")
	}
	// mode/owner on a windows file → recorded skip, not silent drop.
	found := false
	for _, s := range r.provSkips {
		if s.Section == "files" && s.Dialect == "windows" {
			found = true
		}
	}
	if !found {
		t.Fatalf("file mode/owner skip missing in %+v", r.provSkips)
	}
}

// choco fallback when winget is absent; no installer → packages skip.
func TestProvisionWindowsChocoAndNone(t *testing.T) {
	// choco present, winget absent.
	var ran []string
	srv := startSSHServerBanner(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "where.exe choco"):
			return "", 0
		case strings.Contains(cmd, "choco install"):
			return "Chocolatey v2\n", 0
		}
		return "", 1 // winget probe + everything else fails
	}, "SSH-2.0-OpenSSH_for_Windows_9.0")
	r, _ := testRunCtx(t)
	r.artDir = t.TempDir()
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Provision.Packages = []string{"git"}
	if err := r.provision(context.Background()); err != nil {
		t.Fatalf("choco provision: %v", err)
	}
	if !strings.Contains(strings.Join(ran, "|"), "choco install -y") {
		t.Fatal("choco install never ran")
	}

	// Neither installer → packages skip recorded.
	srv2 := startSSHServerBanner(t, func(cmd string) (string, int) {
		return "", 1
	}, "SSH-2.0-OpenSSH_for_Windows_9.0")
	r2, _ := testRunCtx(t)
	r2.artDir = t.TempDir()
	r2.e = newEmitter(r.runID, r.vmName, r.vmDir, r2.artDir, true)
	defer r2.e.close()
	r2.sshPort = srv2.port()
	r2.p.Provision.Packages = []string{"git"}
	if err := r2.provision(context.Background()); err != nil {
		t.Fatalf("no-installer provision: %v", err)
	}
	found := false
	for _, s := range r2.provSkips {
		if s.Section == "packages" && s.Dialect == "windows" {
			found = true
		}
	}
	if !found {
		t.Fatal("no-installer package skip missing")
	}
}

// ---- provisionDesktop: the autologin state machine --------------------
// probeDesktop parses QP-ALOGIN/QP-NOSESS/QP-NOAUTO markers out of the
// autologinScript output — canned marker text drives every DM branch
// without a real greeter.

// desktopFixture wires provision() with Autologin on and a handler
// whose probe answers come from a queue (re-probes get the next
// canned response).
func desktopFixture(t *testing.T, probeQueue []desktopProbe, pm, svc string) (*runCtx, *[]string) {
	t.Helper()
	var ran []string
	var probes int
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "tty1ok="):
			if probes < len(probeQueue) {
				p := probeQueue[probes]
				probes++
				return p.out, p.rc
			}
			return probeQueue[len(probeQueue)-1].out,
				probeQueue[len(probeQueue)-1].rc
		case strings.Contains(cmd, "pm:${PM"):
			return "pm:" + pm + " svc:" + svc + " esc:sudo\n", 0
		case strings.Contains(cmd, "= Darwin"):
			return "", 1 // provisionDesktop's macOS branch check
		case strings.Contains(cmd, "uname"):
			return "Linux\n", 0
		case strings.Contains(cmd, "id -u"):
			return "", 0 // identity user exists
		}
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	t.Cleanup(func() { r.e.close() })
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "desk"
	return r, &ran
}

func qpMarker(dm string) desktopProbe {
	return desktopProbe{out: "QP-ALOGIN:" + dm + "\n", rc: 0, dm: dm, sawMarker: true}
}

// Every terminal DM verdict: gdm configures, declarative/none/tty1
// each take their documented path.
func TestProvisionDesktopDMMatrix(t *testing.T) {
	cases := []struct {
		name     string
		probes   []desktopProbe
		pm, svc  string
		wantSkip string // "" = provision must succeed
	}{
		{"gdm", []desktopProbe{qpMarker("gdm")}, "apt", "systemd", ""},
		{"declarative", []desktopProbe{qpMarker("declarative")}, "apt", "systemd", "identity"},
		{"none-nomarker", []desktopProbe{{out: "", rc: 127}}, "apt", "systemd", "identity"},
		{"tty1", []desktopProbe{qpMarker("tty1")}, "apt", "systemd", ""},
		{"none-then-dm", []desktopProbe{
			qpMarker("none"), qpMarker("gdm")}, "pacman", "openrc", ""},
		// Unsupported DM: the probe reports dm=none + QP-NOAUTO —
		// the case-"none" reason names the unsupported greeter.
		{"noauto", []desktopProbe{{
			out: "QP-ALOGIN:none\nQP-NOAUTO:xdm has no autologin\n",
			rc:  0, sawMarker: true, noAuto: "xdm has no autologin"}},
			"apt", "systemd", "identity"},
		{"nosess", []desktopProbe{
			{out: "QP-ALOGIN:gdm\nQP-NOSESS:1\n", rc: 0, dm: "gdm", sawMarker: true, noSess: true},
			qpMarker("gdm")}, "apt", "systemd", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := desktopFixture(t, tc.probes, tc.pm, tc.svc)
			err := r.provision(context.Background())
			if tc.wantSkip == "" && err != nil {
				t.Fatalf("provision: %v", err)
			}
			if tc.wantSkip != "" {
				found := false
				for _, s := range r.provSkips {
					if s.Section == tc.wantSkip {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected %s skip, got %+v", tc.wantSkip, r.provSkips)
				}
			}
		})
	}
}

// The "user does not exist and cannot be created" skip — id -u fails
// and the creation command fails too.
func TestProvisionDesktopUserMissing(t *testing.T) {
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "tty1ok="):
			return "", 0
		case strings.Contains(cmd, "pm:${PM"):
			return "pm:apt svc:systemd esc:sudo\n", 0
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "command -v sudo"):
			return "", 0 // waitCloudInit's sudo poll must break
		case strings.Contains(cmd, "uname"):
			return "Linux\n", 0
		case strings.Contains(cmd, "id -u"):
			return "", 1 // user absent — creation also fails below
		case strings.Contains(cmd, "useradd") || strings.Contains(cmd, "adduser"):
			return "cannot create\n", 1
		}
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "ghost"
	if err := r.provision(context.Background()); err != nil {
		t.Fatalf("provision: %v", err)
	}
	found := false
	for _, s := range r.provSkips {
		if s.Section == "identity" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing-user skip absent: %+v", r.provSkips)
	}
	_ = ran
}

// ---- probeGuestCaps parse matrix + priv escalation probes -------------

// probeGuestCaps parses ONE compound payload — every malformed shape
// must return false so callers fall back to sequential detection.
func TestProbeGuestCapsParseMatrix(t *testing.T) {
	cases := []struct {
		name string
		out  string
		rc   int
		ok   bool
		pm   string
		svc  string
		esc  string
	}{
		{"full", "pm:apt svc:systemd esc:doas\n", 0, true, "apt", "systemd", "doas "},
		{"dash-pm", "pm:- svc:openrc esc:sudo\n", 0, true, "", "openrc", "sudo "},
		{"dash-svc", "pm:apk svc:- esc:-\n", 0, true, "apk", "", "sudo "},
		{"dash-esc", "pm:dnf svc:sysv esc:-\n", 0, true, "dnf", "sysv", "sudo "},
		{"garbage", "not-caps-output\n", 0, false, "", "", ""},
		{"rc-fail", "pm:apt svc:systemd esc:sudo\n", 1, false, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := startSSHServer(t, func(cmd string) (string, int) {
				if strings.Contains(cmd, "pm:${PM") {
					return tc.out, tc.rc
				}
				return "", 0
			})
			r, _ := testRunCtx(t)
			r.sshPort = srv.port()
			c := guestClient(t, r)
			ok := r.probeGuestCaps(c)
			if ok != tc.ok {
				t.Fatalf("probeGuestCaps=%v want %v", ok, tc.ok)
			}
			if ok {
				if r.pkgMgrName != tc.pm || r.svcMgrName != tc.svc ||
					r.privPrefix != tc.esc {
					t.Fatalf("caps pm=%q svc=%q esc=%q", r.pkgMgrName,
						r.svcMgrName, r.privPrefix)
				}
			}
		})
	}
}

// priv() escalation ladder when the caps probe fails: sudo → doas →
// honest sudo fallback.
func TestPrivEscalationLadder(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sudo, doas bool
		want       string
	}{
		{"sudo", true, false, "sudo "},
		{"doas", false, true, "doas "},
		{"neither", false, false, "sudo "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startSSHServer(t, func(cmd string) (string, int) {
				switch {
				case strings.Contains(cmd, "pm:${PM"):
					return "", 1 // caps probe fails → sequential esc probe
				case strings.Contains(cmd, "command -v sudo"):
					if tc.sudo {
						return "", 0
					}
					return "", 1
				case strings.Contains(cmd, "command -v doas"):
					if tc.doas {
						return "", 0
					}
					return "", 1
				}
				return "", 0
			})
			r, _ := testRunCtx(t)
			r.sshPort = srv.port()
			c := guestClient(t, r)
			if got := r.priv(c); got != tc.want {
				t.Fatalf("priv=%q want %q", got, tc.want)
			}
		})
	}
}

func TestProvisionDesktopMacFileVault(t *testing.T) {
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		if strings.Contains(cmd, "fdesetup status") {
			return "FileVault is On.\n", 0
		}
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "macuser"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// provisionDesktop routes to the mac path on the Darwin uname test.
	r.provisionDesktop(c, "sudo -n ")
	joined := strings.Join(ran, "|")
	for _, want := range []string{"autoLoginUser", "fdesetup status"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("mac guest never saw %q in %s", want, joined)
		}
	}
}

// launch's quickemu failure branch: a canceled ctx makes toolOut
// fail fast, exercising the wrapped-error path without a live QEMU.

func TestGuestDialectProbes(t *testing.T) {
	// Banner paths — no exec needed.
	winSrv := startSSHServerBanner(t, func(string) (string, int) { return "", 0 },
		"SSH-2.0-OpenSSH_for_Windows_8.1")
	k, _ := genKeypair("")
	c, err := sshDial(winSrv.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !guestIsWindows(c) {
		t.Fatal("OpenSSH_for_Windows banner must classify windows")
	}
	if guestIsRouterOS(c) {
		t.Fatal("windows banner must not classify routeros")
	}

	rosSrv := startSSHServerBanner(t, func(string) (string, int) { return "", 0 },
		"SSH-2.0-ROSSSH")
	c2, err := sshDial(rosSrv.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if !guestIsRouterOS(c2) {
		t.Fatal("ROSSSH banner must classify routeros")
	}
	if guestIsWindows(c2) {
		t.Fatal("routeros banner must not classify windows")
	}

	// POSIX fallback: uname succeeds → not windows.
	posixSrv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "uname -s") {
			return "Linux\n", 0
		}
		return "", 0
	})
	c3, err := sshDial(posixSrv.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	if guestIsWindows(c3) {
		t.Fatal("posix uname must not classify windows")
	}

	// uname fails + /system resource print fails → windows.
	winFbSrv := startSSHServer(t, func(cmd string) (string, int) {
		return "", 127 // everything fails
	})
	c4, err := sshDial(winFbSrv.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c4.Close()
	if !guestIsWindows(c4) {
		t.Fatal("uname+ros probes failing must classify windows")
	}

	// uname fails but /system resource print works → routeros-ish,
	// still not windows.
	rosFbSrv := startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "/system resource print") {
			return "uptime: 1d\n", 0
		}
		return "", 127
	})
	c5, err := sshDial(rosFbSrv.port(), "u", k.signer)
	if err != nil {
		t.Fatal(err)
	}
	defer c5.Close()
	if guestIsWindows(c5) {
		t.Fatal("ros probe succeeding must not classify windows")
	}
}

// psQ doubles single quotes PowerShell-style.

func TestPsQ(t *testing.T) {
	if got := psQ("plain"); got != "'plain'" {
		t.Fatalf("psQ=%q", got)
	}
	if got := psQ("it's"); got != "'it''s'" {
		t.Fatalf("psQ quote=%q", got)
	}
	if got := psQ(""); got != "''" {
		t.Fatalf("psQ empty=%q", got)
	}
}

// vmAlive: missing pidfile, dead pid, live pid.

func TestVmAliveStates(t *testing.T) {
	dir := t.TempDir()
	if vmAlive(dir, "ghost") {
		t.Fatal("missing pidfile must be dead")
	}
	// Dead pid: spawn+reap a trivial process and reuse its pid —
	// racy; instead write a pid that cannot exist.
	os.WriteFile(filepath.Join(dir, "vm.pid"), []byte("999999\n"), 0o644)
	if vmAlive(dir, "vm") {
		t.Fatal("impossible pid must be dead")
	}
	// Live pid: our own test process.
	os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644)
	if !vmAlive(dir, "vm") {
		t.Fatal("self pid must be alive")
	}
}

// purposeNames is the sorted, comma-joined catalog — deterministic
// and covering every registered purpose.

func TestDesktopDepTables(t *testing.T) {
	// pkgMgrPrivileged: userland package managers need no root.
	for _, pm := range []string{"brew", "guix", "nix-env"} {
		if pkgMgrPrivileged(pm) {
			t.Fatalf("%s must be unprivileged", pm)
		}
	}
	for _, pm := range []string{"apt", "dnf", "apk", "pacman", "", "zypper"} {
		if !pkgMgrPrivileged(pm) {
			t.Fatalf("%s must be privileged", pm)
		}
	}

	// dmServices: gdm expands, tty1 is getty, anything else is itself.
	if got := dmServices("gdm"); len(got) != 2 || got[0] != "gdm" {
		t.Fatalf("gdm=%v", got)
	}
	if got := dmServices("tty1"); len(got) != 1 || got[0] != "getty@tty1" {
		t.Fatalf("tty1=%v", got)
	}
	if got := dmServices("sddm"); len(got) != 1 || got[0] != "sddm" {
		t.Fatalf("sddm=%v", got)
	}

	// desktopPkgCandidates: representative cells across managers.
	cases := []struct{ pm, need, want string }{
		{"apt", "dispdrv", "linux-image-amd64"},
		{"apk", "xserver", "xorg-server"},
		{"dnf", "seatmgr", ""}, // dnf has no seatmgr entry
		{"pacman", "xinit", "xorg-xinit"},
		{"pkg_add", "seatmgr", "seatd"}, // NetBSD pkgsrc names
		{"pkg_add", "xserver", ""},      // OpenBSD xenocara → nil
		{"emerge", "devmgr", "eudev"},
		{"slackpkg", "dispdrv", ""}, // slackpkg lacks dispdrv entry
		{"zzz", "dbus", "dbus"},     // unknown pm → shared map only
	}
	for _, tc := range cases {
		got := desktopPkgCandidates(tc.pm, tc.need)
		if tc.want == "" {
			if len(got) != 0 {
				t.Fatalf("%s/%s=%v want empty", tc.pm, tc.need, got)
			}
			continue
		}
		found := false
		for _, g := range got {
			if g == tc.want {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s/%s=%v missing %q", tc.pm, tc.need, got, tc.want)
		}
	}

	// desktopDepServices: openrc devmgr splits sysinit/default
	// runlevels; rcctl dbus is messagebus; rcctl seatmgr is nil.
	dev := desktopDepServices("openrc", "devmgr")
	if len(dev) != 2 || dev[0][0].runlevel != "sysinit" ||
		dev[1][0].runlevel != "sysinit" {
		t.Fatalf("openrc devmgr=%v", dev)
	}
	if got := desktopDepServices("rcctl", "dbus"); len(got) != 1 ||
		got[0][0].name != "messagebus" {
		t.Fatalf("rcctl dbus=%v", got)
	}
	if got := desktopDepServices("rcctl", "seatmgr"); got != nil {
		t.Fatalf("rcctl seatmgr=%v want nil", got)
	}
	if got := desktopDepServices("sysv", "devmgr"); len(got) != 1 ||
		len(got[0]) != 2 { // eudev OR udev alternatives
		t.Fatalf("sysv devmgr=%v", got)
	}

	// desktopDepOptional: only openrc devmgr carries the extras.
	opt := desktopDepOptional("openrc", "devmgr")
	if len(opt) != 2 || opt[0].name != "udev-settle" {
		t.Fatalf("openrc optional=%v", opt)
	}
	if desktopDepOptional("systemd", "devmgr") != nil ||
		desktopDepOptional("openrc", "dbus") != nil {
		t.Fatal("optional must be openrc+devmgr only")
	}

	// desktopDepEnableCmd: runlevel services use rc-update, others
	// the generic per-init builder.
	rl := desktopDepEnableCmd("openrc", depSvc{name: "udev", runlevel: "sysinit"}, "sudo ")
	if !strings.Contains(rl, "rc-update add 'udev' sysinit") ||
		!strings.Contains(rl, "rc-service 'udev' start") {
		t.Fatalf("runlevel cmd=%q", rl)
	}
	gen := desktopDepEnableCmd("systemd", depSvc{name: "dbus"}, "sudo ")
	if !strings.Contains(gen, "systemctl") {
		t.Fatalf("generic cmd=%q", gen)
	}
}

// Verify-check expansion: stepChecks renames/propagates, chainChecks
// needs-links sequentially, groupChecks shares marker needs, and
// deriveChecks emits each archetype's atomic stack with overrides.

// Regression: probeCaps' sequential fallback used to mark escProbed
// without probing escalation, so a later priv() returned "" and every
// privileged command ran unprivileged. priv() must still resolve the
// sudo/doas ladder after caps are known.
func TestPrivAfterCapsFallback(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sudo, doas bool
		want       string
	}{
		{"sudo", true, false, "sudo "},
		{"doas", false, true, "doas "},
		{"neither", false, false, "sudo "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startSSHServer(t, func(cmd string) (string, int) {
				switch {
				case strings.Contains(cmd, "pm:${PM"):
					return "", 1 // caps probe fails → sequential detect
				case strings.Contains(cmd, "command -v apt-get"):
					return "", 0 // detectPkgMgr hits apt first
				case strings.Contains(cmd, "command -v systemctl"):
					return "", 0 // detectSvcMgr hits systemd
				case strings.Contains(cmd, "command -v sudo"):
					if tc.sudo {
						return "", 0
					}
					return "", 1
				case strings.Contains(cmd, "command -v doas"):
					if tc.doas {
						return "", 0
					}
					return "", 1
				}
				return "", 1
			})
			r, _ := testRunCtx(t)
			r.sshPort = srv.port()
			c := guestClient(t, r)
			// pkgMgr first — the fallback path that used to poison
			// escProbed before priv() ever ran.
			if pm := r.pkgMgr(c); pm != "apt" {
				t.Fatalf("pkgMgr=%q want apt", pm)
			}
			if got := r.priv(c); got != tc.want {
				t.Fatalf("priv=%q want %q", got, tc.want)
			}
		})
	}
}

// installGuestAgent must leave a provision-results.json skip row for
// every outcome that doesn't land an enabled agent — the evidence
// contract is "measurable", not "a log line".
func TestInstallGuestAgentSkips(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caps   string
		handle func(cmd string) (string, int)
		want   string
	}{
		{"no-pm", "pm:- svc:- esc:-", nil,
			"no supported package manager"},
		{"install-fails", "pm:apt svc:systemd esc:sudo",
			func(cmd string) (string, int) {
				if strings.Contains(cmd, "apt-get") {
					return "Unable to locate package\n", 1
				}
				return "", 0
			}, "package not installable"},
		{"no-svc-mgr", "pm:apt svc:- esc:sudo",
			func(cmd string) (string, int) {
				if strings.Contains(cmd, "apt-get") {
					return "", 0
				}
				return "", 1
			}, "no service manager detected"},
		{"enable-fails", "pm:apt svc:systemd esc:sudo",
			func(cmd string) (string, int) {
				if strings.Contains(cmd, "apt-get") {
					return "", 0
				}
				if strings.Contains(cmd, "systemctl") {
					return "Unit not found\n", 1
				}
				return "", 0
			}, "no qemu-guest-agent unit enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := capsHandler(t, tc.caps, new([]string))
			handler := func(cmd string) (string, int) {
				// The caps probe embeds "apt-get"/"systemctl" in its
				// pm/svc lists — it must be answered before the
				// case handler or every probe looks like a command.
				if strings.Contains(cmd, "pm:${PM") {
					return tc.caps + "\n", 0
				}
				if tc.handle != nil {
					if out, rc := tc.handle(cmd); rc != 0 || out != "" {
						return out, rc
					}
				}
				return base(cmd)
			}
			srv := startSSHServer(t, handler)
			r, dir := testRunCtx(t)
			r.artDir = filepath.Join(dir, "art")
			os.MkdirAll(r.artDir, 0o755)
			r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
			defer r.e.close()
			r.sshPort = srv.port()
			c := guestClient(t, r)
			r.installGuestAgent(c, "sudo ")
			found := false
			for _, s := range r.provSkips {
				if s.Section == "tools" && s.Item == "qemu-guest-agent" &&
					strings.Contains(s.Reason, tc.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("skip %q absent: %+v", tc.want, r.provSkips)
			}
		})
	}
}

// The rocky-cloud-10 nightly failure (2027-01-01): dnf died with
// "No URLs in mirrorlist" because the EL mirrorlist CGI has no
// registered mirrors for the moving major path — the provision must
// repin the repo files onto their shipped baseurl and retry instead
// of degrading every install to a skip.
func TestInstallGuestAgentMirrorlistRepin(t *testing.T) {
	var cmds []string
	dnfFails := true
	handler := func(cmd string) (string, int) {
		if strings.Contains(cmd, "pm:${PM") {
			return "pm:dnf svc:systemd esc:sudo\n", 0
		}
		cmds = append(cmds, cmd)
		if strings.Contains(cmd, "sed -i.qpbak") {
			return "", 0
		}
		if strings.Contains(cmd, "dnf install") {
			if dnfFails {
				dnfFails = false
				return "Error: Failed to download metadata for repo 'baseos': " +
					"Cannot prepare internal mirrorlist: No URLs in mirrorlist\n", 1
			}
			return "", 0
		}
		return "", 0
	}
	srv := startSSHServer(t, handler)
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	c := guestClient(t, r)
	r.installGuestAgent(c, "sudo ")
	sawSed, installCount := false, 0
	for _, cmd := range cmds {
		if strings.Contains(cmd, "sed -i.qpbak") &&
			strings.Contains(cmd, "yum.repos.d") {
			sawSed = true
		}
		if strings.Contains(cmd, "dnf install") {
			installCount++
		}
	}
	if !sawSed {
		t.Fatalf("repin sed never issued: %q", cmds)
	}
	if installCount != 2 {
		t.Fatalf("install ran %d times, want first-failure + one retry", installCount)
	}
	for _, s := range r.provSkips {
		if s.Section == "tools" && s.Item == "qemu-guest-agent" &&
			strings.Contains(s.Reason, "package not installable") {
			t.Fatalf("install still skipped after repin: %+v", s)
		}
	}
}

// A non-mirrorlist dnf failure must not trigger the repin — mutating
// repo files on an unrelated error would corrupt healthy guests.
func TestInstallGuestAgentNoRepinOnOtherFailure(t *testing.T) {
	var cmds []string
	handler := func(cmd string) (string, int) {
		if strings.Contains(cmd, "pm:${PM") {
			return "pm:dnf svc:systemd esc:sudo\n", 0
		}
		cmds = append(cmds, cmd)
		if strings.Contains(cmd, "dnf install") {
			return "No package qemu-guest-agent available.\n", 1
		}
		return "", 0
	}
	srv := startSSHServer(t, handler)
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	c := guestClient(t, r)
	r.installGuestAgent(c, "sudo ")
	for _, cmd := range cmds {
		if strings.Contains(cmd, "sed -i.qpbak") {
			t.Fatalf("repin fired on a non-mirrorlist failure: %q", cmd)
		}
	}
}
