package main

// desktop_test.go: identity.autologin + desktop purpose tests —
// the "VM opens on a desktop" contract.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// autologinScript must carry a guarded branch per display manager and
// inject the user as a shell-quoted literal — a hostile username can
// never smuggle shell into the guest program.
func TestAutologinScriptDMs(t *testing.T) {
	s := autologinScript("dev", true)
	for _, want := range []string{
		"gdm", "gdm3", "AutomaticLoginEnable=true",
		"sddm.conf.d", "lightdm", "autologin-user=", "autologin-session=",
		"greetd/config.toml", "greetd.toml", "initial_session",
		"xenodm-config", "DisplayManager.*.autoLogin",
		"slim.conf", "auto_login", "default_user",
		"/etc/emptty/conf", "nopasswdlogin",
		"/etc/ly/config.ini", "auto_login_user", "auto_login_session",
		"/run/current-system", "declarative",
		"/etc/conf.d/display-manager", "QP-NOSESS", "QP-NOAUTO",
		"restorecon",
		"etcdir=/usr/local/etc", "etcdir=/usr/pkg/etc",
		"QP-ALOGIN:",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("autologinScript missing %q", want)
		}
	}
	// shell-quoted user → spaces/quotes in the name can't break out.
	sq := autologinScript("u 'x", true)
	if !strings.Contains(sq, "user='u '\"'\"'x'\"'\"''") && !strings.Contains(sq, "user=\"u 'x\"") && !strings.Contains(sq, `user='u '\''x'`) {
		t.Fatalf("hostile username not safely quoted:\n%s", sq[:120])
	}
}

// kcPassword XORs the password against the fixed mask and pads to a
// 12-byte multiple — the exact bytes loginwindow reads.
func TestKcPassword(t *testing.T) {
	enc := kcPassword("x")
	if len(enc)%12 != 0 {
		t.Fatalf("kcpassword len %d not a 12 multiple", len(enc))
	}
	if enc[0] != 'x'^0x7D {
		t.Fatalf("first byte %#x want %#x", enc[0], 'x'^0x7D)
	}
	// Decodes back correctly.
	key := []byte{0x7D, 0x89, 0x52, 0x23, 0xD2, 0xBC, 0xDD, 0xEA, 0xA3, 0xB9, 0x1E}
	var dec []byte
	for i, b := range kcPassword("s3cret") {
		if i < len("s3cret") {
			dec = append(dec, b^key[i%len(key)])
		}
	}
	if string(dec) != "s3cret" {
		t.Fatalf("round-trip failed: %q", dec)
	}
}

// provisionDesktop on a Linux guest emits provision.desktop with the
// DM the guest script reported; no DM → skip evidence, no silence.
func TestProvisionDesktopLinux(t *testing.T) {
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1 // not macOS — the uname test fails
		case strings.Contains(cmd, "id -u"):
			return "", 0 // user exists
		case strings.Contains(cmd, "QP-ALOGIN"):
			return "QP-ALOGIN: gdm\n", 0
		case strings.Contains(cmd, "QP-DEPS-NEED"):
			return "QP-DEPS-NEED:none\n", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "dev"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo -n ")

	ev, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(ev), "provision.desktop") ||
		!strings.Contains(string(ev), `"dm":"gdm"`) {
		t.Fatalf("missing provision.desktop evidence:\n%s", ev)
	}
	if len(r.provSkips) != 0 {
		t.Fatalf("skip recorded for a configured DM: %+v", r.provSkips)
	}
}

// Config written ≠ desktop reached: the runner enables+starts each
// configured DM under the detected init and pulls systemd guests up
// to graphical.target — a disabled DM would land on a console login.
func TestProvisionDesktopEnablesDM(t *testing.T) {
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "QP-ALOGIN"):
			// the script text itself carries "run/systemd/system" in
			// the tty1 guard — match the marker before probe strings.
			return "QP-ALOGIN: gdm sddm\n", 0
		case strings.Contains(cmd, "QP-DEPS-NEED"):
			return "QP-DEPS-NEED:none\n", 0
		case strings.Contains(cmd, "run/systemd/system"):
			return "", 0 // systemd probe hits → mgr "systemd"
		case strings.Contains(cmd, "id -u"):
			return "", 0
		case strings.Contains(cmd, "systemctl"):
			return "", 0 // set-default + enable --now + restart land
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "dev"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo -n ")

	joined := strings.Join(ran, "|")
	if !strings.Contains(joined, "systemctl set-default graphical.target") {
		t.Fatalf("graphical target not set as default:\n%s", joined)
	}
	if !strings.Contains(joined, "systemctl enable --now 'gdm'") ||
		!strings.Contains(joined, "systemctl enable --now 'sddm'") {
		t.Fatalf("found DMs not enabled+started:\n%s", joined)
	}
	if strings.Contains(joined, "'gdm3'") {
		t.Fatalf("gdm3 fallback must not run after gdm enables:\n%s", joined)
	}
	ev, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(ev), `"enabled":"gdm sddm"`) {
		t.Fatalf("enabled DM list missing from event:\n%s", ev)
	}
}

// A configured DM with a missing session stack (no bus, no udev,
// no seat manager, no X server — the real Alpine failure shape)
// gets every piece installed and enabled under the guest's own
// managers before the DM restarts, and the event says what landed.
func TestProvisionDesktopConvergesDeps(t *testing.T) {
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			return "", 0
		case strings.Contains(cmd, "QP-DEPS-NEED"):
			return "QP-DEPS-NEED: dbus devmgr seatmgr polkit xserver\n", 0
		case strings.Contains(cmd, "QP-ALOGIN"):
			return "QP-ALOGIN: lightdm\n", 0
		case strings.Contains(cmd, "apt-get:apt"):
			return "pm:apk svc:openrc esc:doas\n", 0 // caps one-shot probe
		case strings.Contains(cmd, "apk add"):
			return "", 0
		case strings.Contains(cmd, "rc-update"), strings.Contains(cmd, "rc-service"):
			return "", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "dev"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "doas ")

	joined := strings.Join(ran, "|")
	for _, want := range []string{
		"apk add 'dbus'", "apk add 'eudev'", "apk add 'elogind'",
		"apk add 'polkit'", "apk add 'xorg-server'",
		"rc-update add 'udev' sysinit", "rc-update add 'udev-trigger' sysinit",
		"rc-update add 'elogind' default", "rc-update add 'lightdm' default",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected %q in executed commands", want)
		}
	}
	ev, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(ev), `"deps":"dbus devmgr seatmgr polkit xserver"`) {
		t.Fatalf("converged deps missing from event:\n%s", ev)
	}
}

// When the pm can't provide a stack piece the run must say so —
// deps_missing in the event, never a silent success.
func TestProvisionDesktopDepsMissing(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			return "", 0
		case strings.Contains(cmd, "QP-DEPS-NEED"):
			return "QP-DEPS-NEED: seatmgr xserver\n", 0
		case strings.Contains(cmd, "QP-ALOGIN"):
			return "QP-ALOGIN: lightdm\n", 0
		case strings.Contains(cmd, "apt-get:apt"):
			return "pm:pacman svc:systemd esc:sudo\n", 0
		}
		return "", 1 // every install + enable fails
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "dev"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo ")

	ev, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(ev), `"deps_missing":"seatmgr xserver"`) {
		t.Fatalf("missing deps not reported:\n%s", ev)
	}
}

// A declared autologin on a RouterOS guest records evidence — the
// headless appliance can never reach a desktop, but the skip must
// not be silent.
func TestProvisionRouterOSAutologinSkip(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := r.provisionRouterOS(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if len(r.provSkips) != 1 || r.provSkips[0].Item != "autologin" ||
		r.provSkips[0].Dialect != "routeros" {
		t.Fatalf("expected routeros autologin skip, got %+v", r.provSkips)
	}
}

// A bare guest that declares autologin gets the default DM installed,
// not a skip — the second probe is what proves detection landed.
func TestProvisionDesktopInstallsDM(t *testing.T) {
	var ran []string
	probes := 0
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			return "", 0
		case strings.Contains(cmd, "QP-DEPS-NEED"):
			return "QP-DEPS-NEED:none\n", 0
		case strings.Contains(cmd, "apt-get:apt"):
			return "pm:apk svc:openrc esc:doas\n", 0
		case strings.Contains(cmd, "apk add"):
			return "", 0
		case strings.Contains(cmd, "QP-ALOGIN"):
			probes++
			if probes == 1 {
				return "QP-ALOGIN:none\n", 0
			}
			return "QP-ALOGIN: lightdm\n", 0
		case strings.Contains(cmd, "rc-update"), strings.Contains(cmd, "rc-service"):
			return "", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "dev"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "doas ")

	joined := strings.Join(ran, "|")
	for _, want := range []string{
		"apk add 'lightdm'", "apk add 'lightdm-gtk-greeter'",
		"rc-update add 'lightdm' default",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected %q in executed commands", want)
		}
	}
	ev, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(ev), `"dm_provided":"lightdm"`) {
		t.Fatalf("installed DM missing from event:\n%s", ev)
	}
	if len(r.provSkips) != 0 {
		t.Fatalf("unexpected skips: %+v", r.provSkips)
	}
}

// RHEL-family DMs live in EPEL, not base — when the first install
// round fails the guest bootstraps epel-release and retries, which is
// the documented way to reach lightdm on Rocky/Alma. Fedora never
// reaches the retry because its own repos carry lightdm.
func TestProvisionDesktopDnfEPELRetry(t *testing.T) {
	var ran []string
	probes, epel := 0, false
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			return "", 0
		case strings.Contains(cmd, "QP-DEPS-NEED"):
			return "QP-DEPS-NEED:none\n", 0
		case strings.Contains(cmd, "apt-get:apt"):
			return "pm:dnf svc:systemd esc:sudo\n", 0
		case strings.Contains(cmd, "rpm -q epel-release"):
			if epel {
				return "", 0
			}
			return "", 1
		case strings.Contains(cmd, "epel-release"):
			epel = true
			return "", 0
		case strings.Contains(cmd, "dnf -y makecache"):
			return "", 0
		case strings.Contains(cmd, "dnf install"):
			if !epel {
				return "No match for argument: lightdm", 1
			}
			return "", 0
		case strings.Contains(cmd, "QP-ALOGIN"):
			probes++
			if probes == 1 {
				return "QP-ALOGIN:none\n", 0
			}
			return "QP-ALOGIN: lightdm\n", 0
		case strings.Contains(cmd, "systemctl"):
			return "", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "dev"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo ")

	joined := strings.Join(ran, "|")
	epelIdx := strings.Index(joined, "epel-release")
	lmIdx := strings.LastIndex(joined, "dnf install -y 'lightdm'")
	if epelIdx < 0 || lmIdx < 0 || lmIdx < epelIdx {
		t.Fatalf("expected epel-release before a successful lightdm install:\n%s", joined)
	}
	ev, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(ev), `"dm_provided":"lightdm"`) {
		t.Fatalf("installed DM missing from event:\n%s", ev)
	}
}

// DM present but zero sessions → a minimal session is installed so
// the greeter has something to log into; the re-probe clears NOSESS.
func TestProvisionDesktopInstallsSession(t *testing.T) {
	var ran []string
	probes := 0
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			return "", 0
		case strings.Contains(cmd, "QP-DEPS-NEED"):
			return "QP-DEPS-NEED:none\n", 0
		case strings.Contains(cmd, "apt-get:apt"):
			return "pm:apk svc:openrc esc:doas\n", 0
		case strings.Contains(cmd, "apk add"):
			return "", 0
		case strings.Contains(cmd, "QP-ALOGIN"):
			probes++
			if probes == 1 {
				return "QP-NOSESS:1\nQP-ALOGIN: lightdm\n", 0
			}
			return "QP-ALOGIN: lightdm\n", 0
		case strings.Contains(cmd, "rc-update"), strings.Contains(cmd, "rc-service"):
			return "", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "dev"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "doas ")

	if !strings.Contains(strings.Join(ran, "|"), "apk add 'icewm'") {
		t.Fatalf("expected icewm install in executed commands")
	}
	ev, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(ev), `"sess_provided":"icewm"`) {
		t.Fatalf("installed session missing from event:\n%s", ev)
	}
}

func TestProvisionDesktopNoDM(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			return "", 0
		case strings.Contains(cmd, "QP-ALOGIN"):
			return "QP-ALOGIN:none\n", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo -n ")

	if len(r.provSkips) != 1 || r.provSkips[0].Item != "autologin" {
		t.Fatalf("expected autologin skip, got %+v", r.provSkips)
	}
}

// Declarative distros (NixOS/Guix) generate DM config into the store —
// the skip must name the real path, not pretend a file write worked.
func TestProvisionDesktopDeclarative(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			return "", 0
		case strings.Contains(cmd, "QP-ALOGIN"):
			return "QP-ALOGIN:declarative\n", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo -n ")

	if len(r.provSkips) != 1 || r.provSkips[0].Item != "autologin" ||
		!strings.Contains(r.provSkips[0].Reason, "declarative") {
		t.Fatalf("expected declarative-distro skip, got %+v", r.provSkips)
	}
}

// A DM the guest carries but can't autologin (xdm/wdm) gets a precise
// skip reason — "unsupported upstream", not "no DM detected".
func TestProvisionDesktopNoAutoDM(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			return "", 0
		case strings.Contains(cmd, "QP-ALOGIN"):
			return "QP-NOAUTO: xdm\nQP-ALOGIN:none\n", 0
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo -n ")

	if len(r.provSkips) != 1 || !strings.Contains(r.provSkips[0].Reason, "unsupported upstream") {
		t.Fatalf("expected autologin-unsupported skip, got %+v", r.provSkips)
	}
}

// The identity user must exist on the guest — autologin pointed at a
// phantom account is a skip, not a configured DM.
func TestProvisionDesktopNoUser(t *testing.T) {
	var ran []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			return "", 1 // user does not exist, and never materialises
		}
		return "", 1
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "ghost"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo -n ")

	if len(r.provSkips) != 1 || !strings.Contains(r.provSkips[0].Reason, "could not be created") {
		t.Fatalf("expected uncreated-user skip, got %+v", r.provSkips)
	}
	// A creation attempt must have run — the skip is for a creation
	// FAILURE, not for skipping creation outright.
	joined := strings.Join(ran, "\n")
	if !strings.Contains(joined, "useradd") && !strings.Contains(joined, "adduser") &&
		!strings.Contains(joined, "pw useradd") {
		t.Fatalf("no account-creation fragment ran:\n%s", joined)
	}
}

// The autologin declaration implies the account: a missing identity
// user is created (useradd + sudoers + keys + groups) and the DM
// configured — no skip.
func TestProvisionDesktopCreatesUser(t *testing.T) {
	var ran []string
	idCalls := 0
	srv := startSSHServer(t, func(cmd string) (string, int) {
		ran = append(ran, cmd)
		// The wrapped script bodies get the marker first — the
		// autologin script itself mentions run/systemd/system (its
		// tty1 fallback guard), so capability probes must not win
		// over it.
		if strings.Contains(cmd, "sh -c") && strings.Contains(cmd, "QP-DEPS-NEED") {
			return "QP-DEPS-NEED:none\n", 0
		}
		if strings.Contains(cmd, "sh -c") {
			return "QP-ALOGIN:gdm\n", 0
		}
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "id -u"):
			idCalls++
			if idCalls == 1 {
				return "", 1 // absent at first probe
			}
			return "", 0 // present after creation
		case strings.Contains(cmd, "useradd"):
			return "", 0
		case strings.Contains(cmd, "run/systemd/system"):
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
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "dev"
	r.p.Identity.Password = "secret-pw"
	r.p.Identity.SSHAuthorizedKeys = []string{"ssh-ed25519 AAAA test"}

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo -n ")

	if len(r.provSkips) != 0 {
		t.Fatalf("unexpected skips: %+v", r.provSkips)
	}
	joined := strings.Join(ran, "\n")
	for _, want := range []string{"useradd", "sudoers.d", "authorized_keys",
		"chpasswd", "nopasswdlogin", "usermod -aG"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected %q in executed commands:\n%s", want, joined)
		}
	}
}

// macOS takes the autoLoginUser path — no DM script runs.
func TestProvisionDesktopMac(t *testing.T) {
	var cmds []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		cmds = append(cmds, cmd)
		// macOS: the uname test passes; everything else is a no-op exec.
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.Identity.Autologin = true
	r.p.Identity.Username = "dev"
	r.p.Identity.Password = "pw"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo -n ")

	joined := strings.Join(cmds, "|")
	if !strings.Contains(joined, "autoLoginUser -string 'dev'") {
		t.Fatalf("autoLoginUser not written: %s", joined)
	}
	if !strings.Contains(joined, "kcpassword") {
		t.Fatalf("kcpassword not written when password present: %s", joined)
	}
	if strings.Contains(joined, "QP-ALOGIN") {
		t.Fatalf("Linux DM script must not run on Darwin: %s", joined)
	}
}

// Autologin off → provisionDesktop is a no-op, no SSH touched.
func TestProvisionDesktopOff(t *testing.T) {
	called := false
	srv := startSSHServer(t, func(cmd string) (string, int) {
		called = true
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.provisionDesktop(c, "sudo -n ")
	if called {
		t.Fatal("autologin off must not touch the guest")
	}
}

// The desktop purpose expands to session/DM checks gated to linux+freebsd.
func TestDesktopPurposeExpansion(t *testing.T) {
	var p Profile
	p.Provision.Purposes = []string{"desktop"}
	expandPurposes(&p)
	if len(p.Verify) != 4 {
		t.Fatalf("desktop purpose wants 4 checks, got %d", len(p.Verify))
	}
	var session, dm, active *VerifyCheck
	for i := range p.Verify {
		switch p.Verify[i].Name {
		case "desktop-session-files":
			session = &p.Verify[i]
		case "desktop-display-manager":
			dm = &p.Verify[i]
		case "desktop-active-session":
			active = &p.Verify[i]
		}
	}
	if session == nil || dm == nil || active == nil {
		t.Fatalf("purpose checks not prefixed: %+v", p.Verify)
	}
	if session.Severity != "required" || dm.Severity != "warning" ||
		active.Severity != "warning" {
		t.Fatalf("severities off: %s=%s %s=%s %s=%s",
			session.Name, session.Severity, dm.Name, dm.Severity,
			active.Name, active.Severity)
	}
	for _, chk := range p.Verify {
		want := []string{"linux", "freebsd", "openbsd", "netbsd", "dragonflybsd", "illumos"}
		if !slices.Equal(chk.Platforms, want) {
			t.Fatalf("%s platforms %v want %v", chk.Name, chk.Platforms, want)
		}
	}
}

// installDesktopAgent fires on a pure-Wayland guest now — a session
// dir or compositor binary counts as a graphical stack.
func TestDesktopAgentWayland(t *testing.T) {
	var cmds []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		cmds = append(cmds, cmd)
		switch {
		case strings.Contains(cmd, "command -v Xorg"):
			// pure Wayland — the || chain only ends at the compositor probe
			return "", 0
		case strings.Contains(cmd, "apt-get") || strings.Contains(cmd, "dnf") ||
			strings.Contains(cmd, "pacman"):
			return "", 0
		case strings.Contains(cmd, "systemctl enable"):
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

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.installDesktopAgent(c, "sudo -n ")

	joined := strings.Join(cmds, "|")
	if !strings.Contains(joined, "wayland-sessions") {
		t.Fatalf("wayland detection missing from probe: %s", joined)
	}
}

// precreateXdgDirs runs xdg-user-dirs-update on desktop-expected
// profiles so the xdg-dirs envCheck is real pass/fail evidence
// instead of a permanent n/a before first GUI login.
func TestPrecreateXdgDirsDesktop(t *testing.T) {
	var cmds []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		cmds = append(cmds, cmd)
		if strings.Contains(cmd, "xdg-user-dirs-update") {
			return "xdg-created\n", 0
		}
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.System.OS = "ubuntu"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.precreateXdgDirs(c, "sudo -n ")

	joined := strings.Join(cmds, "|")
	if !strings.Contains(joined, "xdg-user-dirs-update") {
		t.Fatalf("xdg-user-dirs-update never issued on a desktop profile: %s", joined)
	}
}

// precreateXdgDirs stays silent on non-desktop profiles — a server
// guest has no use for ~/Desktop and the tool is usually absent there.
func TestPrecreateXdgDirsServerSkip(t *testing.T) {
	var cmds []string
	srv := startSSHServer(t, func(cmd string) (string, int) {
		cmds = append(cmds, cmd)
		return "", 0
	})
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.sshPort = srv.port()
	r.p.System.OS = "ubuntu-server"

	c, err := r.dialSSH()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r.precreateXdgDirs(c, "sudo -n ")

	if strings.Contains(strings.Join(cmds, "|"), "xdg-user-dirs-update") {
		t.Fatalf("xdg-user-dirs-update issued on a server profile: %s", strings.Join(cmds, "|"))
	}
}

// provision() wires desktop autologin: profile with autologin on a
// guest answering gdm ends the run with the DM configured.
func TestProvisionDesktopEndToEnd(t *testing.T) {
	srv := startSSHServer(t, func(cmd string) (string, int) {
		switch {
		case strings.Contains(cmd, "= Darwin"):
			return "", 1
		case strings.Contains(cmd, "cloud-init"):
			return "", 1
		case strings.Contains(cmd, "QP-ALOGIN"):
			return "QP-ALOGIN: sddm\n", 0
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
	r.p.Identity.Username = "dev"

	if err := r.provision(context.Background()); err != nil {
		t.Fatal(err)
	}
	ev, _ := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if !strings.Contains(string(ev), "provision.desktop") {
		t.Fatalf("provision() never emitted desktop evidence:\n%s", ev)
	}
}
