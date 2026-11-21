package main

// syntax_conformance_test.go: every POSIX command the engine can
// emit — preset checks, purpose commands/checks, typed-check
// compilation across every detected manager, repairs — must PARSE
// under the shells a guest may actually run. A syntax error inside
// an ||-chain means the check fails with garbage instead of a
// verdict; dash and busybox-ash catch what bash's leniency hides.

import (
	"os/exec"
	"strings"
	"testing"
)

// posixCommands collects origin → shell text for every POSIX
// command the profile/engine layer generates.
func posixCommands(t *testing.T) map[string]string {
	t.Helper()
	cmds := map[string]string{}
	add := func(origin, cmd string) {
		if strings.TrimSpace(cmd) != "" {
			cmds[origin] = cmd
		}
	}
	var p Profile
	p.Identity.Hostname = "vm01"
	p.System.Release = "24.04"
	p.Locale.Timezone = "UTC"
	p.Provision.Services = []string{"cron"}
	p.Provision.Packages = []string{"curl"}
	p.Provision.Files = append(p.Provision.Files, struct {
		Source      string `toml:"source"`
		Destination string `toml:"destination"`
		Mode        string `toml:"mode"`
		Owner       string `toml:"owner"`
	}{Destination: "/etc/x.conf"})
	p.Finalize.Snapshot = "sealed"
	managers := []string{"", "systemd", "openrc", "runit", "sysv",
		"procd", "launchd", "shepherd"}
	pms := []string{"", "apt", "dnf", "zypper", "pacman", "apk",
		"brew", "pkg", "xbps"}
	for _, preset := range []string{"basic", "full", "production"} {
		for _, chk := range verifyPreset(preset, &p) {
			origin := "preset-" + preset + "-" + chk.Name
			add(origin+"-run", chk.Run)
			add(origin+"-repair", chk.Repair)
			for _, pm := range pms {
				for _, sv := range managers {
					add(origin+"-typed-"+pm+"-"+sv,
						verifyCmdFor(chk, pm, sv))
				}
			}
		}
	}
	// Purposes: expand the whole catalogue and collect both the
	// command bodies and every generated check's compiled form.
	for name := range purposes {
		pp := Profile{}
		pp.Provision.Purposes = []string{name}
		expandPurposes(&pp)
		for _, c := range pp.Provision.Commands {
			add("purpose-"+name+"-cmd-"+c.Name, c.Run)
		}
		for _, chk := range pp.Verify {
			origin := "purpose-" + name + "-chk-" + chk.Name
			add(origin+"-run", chk.Run)
			add(origin+"-repair", chk.Repair)
			for _, pm := range pms {
				for _, sv := range managers {
					add(origin+"-typed-"+pm+"-"+sv,
						verifyCmdFor(chk, pm, sv))
				}
			}
		}
	}
	// identity.autologin guest program — a hostile-ish username must
	// still leave a parseable script.
	add("autologin-script", autologinScript("dev", true))
	add("autologin-script-no-tty1", autologinScript("dev", false))
	add("autologin-script-hostile-user", autologinScript("u 'x", true))
	// The desktop-user ensure/converge fragments the autologin step
	// runs ahead of the DM config — creation dispatch, password set
	// chain and the group-join loop, all POSIX.
	add("desktop-user-create", userProvisionCmd(ProvUser{
		Name: "dev", Shell: "/bin/sh", Sudo: true,
		Key: "ssh-ed25519 AAAAC3NzaC fake"}))
	add("desktop-user-create-hostile", userProvisionCmd(ProvUser{
		Name: "u 'x", Shell: "/bin/sh"}))
	add("desktop-user-converge", desktopConvergeScript("dev", "p'w0rd",
		[]string{"ssh-ed25519 AAAA k1", "ssh-ed25519 BBBB k2"}))
	add("desktop-user-converge-nopw", desktopConvergeScript("u 'x", "", nil))
	add("desktop-deps-probe", desktopDepsScript())
	if len(cmds) < 100 {
		t.Fatalf("only %d commands collected — expansion must produce more", len(cmds))
	}
	return cmds
}

// parseable under a POSIX sh — run each candidate against `sh -nc`
// (dash on Debian) and busybox ash when present.
func TestPosixCommandSyntax(t *testing.T) {
	shells := [][]string{{"sh", "-nc"}}
	if _, err := exec.LookPath("dash"); err == nil {
		shells = append(shells, []string{"dash", "-nc"})
	}
	if _, err := exec.LookPath("busybox"); err == nil {
		shells = append(shells, []string{"busybox", "sh", "-nc"})
	}
	cmds := posixCommands(t)
	fails := 0
	for _, sh := range shells {
		shellName := sh[0]
		if len(sh) > 2 {
			shellName = sh[0] + " " + sh[1]
		}
		args := append([]string{}, sh[1:]...)
		for origin, cmd := range cmds {
			out, err := exec.Command(sh[0],
				append(append([]string{}, args...), cmd)...,
			).CombinedOutput()
			if err != nil {
				t.Errorf("%s: %s does not parse: %v\n%s",
					shellName, origin, err, out)
				fails++
			}
		}
	}
	if fails > 0 {
		t.Fatalf("%d command/shell syntax failures", fails)
	}
}
