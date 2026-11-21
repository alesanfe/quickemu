// providers_completion_verify_test.go — EPIC 12 completion-mechanism tests:
// poweroff dwell floor (early exit ≠ success), webhook payload
// validation, serial-regex corpus for the remaining providers, and
// code→doc traceability for the poweroff justification.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- poweroff dwell floor (QP-COMP-003/006) ------------------------------

// A guest that powers off seconds after launch-install cannot have
// completed an install — the dwell floor turns that into an explicit
// failure instead of a silent "success" that dies later at wait-ssh.
func TestAwaitInstallEarlyPoweroff(t *testing.T) {
	// Shrink the floor so the "late" path is testable too.
	old := minPoweroffDwell
	minPoweroffDwell = 30 * time.Second
	defer func() { minPoweroffDwell = old }()

	dir := t.TempDir()
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	// debianPreseed is a completePoweroff provider with no serialDriver.
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p,
		prov: &debianPreseed{}}
	// The dwell floor measures from the persisted install launch —
	// a real run always has it, so stamp "just launched" here.
	r.installLaunchedAt = time.Now()
	// Instant dead pidfile → waitPIDGone nil at ~0s → dwell error.
	dead := deadPID(t)
	if err := os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(dead)), 0o644); err != nil {
		t.Fatal(err)
	}
	err := r.awaitInstall(context.Background())
	if err == nil || !strings.Contains(err.Error(), "too early") {
		t.Fatalf("early poweroff err=%v want dwell-floor failure", err)
	}
}

// Same path with the floor shrunk and a guest that dies AFTER the
// wait starts: waitPIDGone's 5s poll means a mid-wait exit always
// clears a sub-second floor — the floor separates "already dead at
// awaitInstall entry" from "died during the install window".
func TestAwaitInstallDwellPass(t *testing.T) {
	old := minPoweroffDwell
	minPoweroffDwell = time.Second
	defer func() { minPoweroffDwell = old }()

	dir := t.TempDir()
	var p Profile
	p.Automation.InstallTimeoutMin = 1
	r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
		e: newEmitter("r", "vm", dir, dir, true), p: &p,
		prov: &debianPreseed{}}
	// installLaunchedAt mirrors dispatch's launch-install stamp —
	// the guest "dies" ~5s into a wait measured from here.
	r.installLaunchedAt = time.Now()
	// Live "qemu" that we kill mid-wait — pidfile present, pid alive
	// at entry, dead by the second poll.
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer sleeper.Process.Kill()
	if err := os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(sleeper.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- r.awaitInstall(context.Background()) }()
	time.Sleep(100 * time.Millisecond)
	sleeper.Process.Kill()
	sleeper.Wait()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("mid-wait poweroff should pass dwell floor: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("awaitInstall did not return after guest exit")
	}
}

// --- webhook payload validation (QP-COMP-015) ----------------------------

// /done rejects empty and oversized bodies — only a real payload
// writes the completion marker.
func TestSeedServerDoneRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d/done", port)

	resp, err := http.Post(base, "application/json",
		strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty POST status %d want 400", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(dir, ".install-done")); !os.IsNotExist(err) {
		t.Fatal("empty POST must not write the marker")
	}

	big := strings.NewReader(strings.Repeat("x", (1<<20)+1))
	resp, err = http.Post(base, "application/json", big)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST status %d want 413", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(dir, ".install-done")); !os.IsNotExist(err) {
		t.Fatal("oversized POST must not write the marker")
	}
}

// --- serial completion regex corpus (QP-COMP-008/010/011) ----------------

// Every completeSerial provider's matcher gets a positive/negative
// corpus — the flatcar tightening is pinned here: bare "reboot" in
// prose must NOT complete, only the canonical shutdown lines.
func TestCompletionRegexCorpus(t *testing.T) {
	cases := []struct {
		name    string
		regex   string
		pos     []string
		neg     []string
		negNote string // why a "negative" still matches today (debt)
	}{
		{
			name:  "flatcar-ignition",
			regex: (&flatcarIgnition{}).completion().serialRegex,
			pos: []string{
				"[  OK  ] reboot: Restarting system",
				"systemd-logind[1]: Powering off.",
				"noise reboot: Restarting system trailing",
			},
			neg: []string{
				"reboot",                    // bare word — was the old FP
				"rebooting",                 // prose
				"will reboot after install", // installer chatter
				"Restarting services",       // unrelated systemd line
				"Powering up",               // opposite direction
				"reboot: Powering down",     // not a real shutdown line
			},
		},
		{
			name:  "alpine-unattended",
			regex: (&alpineUnattended{}).completion().serialRegex,
			pos: []string{
				"quickprovision: setup-alpine rc=0\n__ALPINE_SETUP_DONE__",
				"__ALPINE_SETUP_DONE__",
			},
			// rc=1 powers off too — the marker is the ONLY success
			// signal; a bare poweroff was the false-success bug.
			neg: []string{
				"quickprovision: setup-alpine rc=1",
				"__ALPINE_SETUP_FAIL__",
				"setup-alpine rc=0 (no marker yet)",
			},
		},
		{
			name:  "slackware-live",
			regex: (&slackwareLive{}).completion().serialRegex,
			pos: []string{
				"__SLACKWARE_SETUP_DONE__",
				"installpkg done\n__SLACKWARE_SETUP_DONE__",
			},
			// The EXIT trap powers off on failure too — a bare
			// poweroff was the false-success bug this marker fixes.
			neg: []string{
				"Fatal: raid_setup: stat(\"/dev/vda\")",
				"installpkg: command not found",
				"__SLACKWARE_SETUP_FAIL__",
			},
		},
		{
			name:  "openbsd-autoinstall",
			regex: (&openbsdAutoinstall{}).completion().serialRegex,
			pos: []string{
				"rebooting",
				"install done",
				"installation complete",
				"CONGRATULATIONS",
			},
			neg: []string{
				"reboot",          // needs -ing
				"done",            // needs install.* prefix
				"installing",      // no done/complete on the line
				"congratulations", // case-sensitive
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.regex == "" {
				t.Fatal("empty completion regex")
			}
			for _, line := range tc.pos {
				matched, err := regexpMatch(tc.regex, line)
				if err != nil || !matched {
					t.Fatalf("positive %q not matched: %v", line, err)
				}
			}
			for _, line := range tc.neg {
				matched, err := regexpMatch(tc.regex, line)
				if err != nil {
					t.Fatalf("regex error on %q: %v", line, err)
				}
				if matched {
					t.Fatalf("negative %q matched %q", line, tc.regex)
				}
			}
		})
	}
}

// QP-COMP-001 traceability: every completePoweroff provider must be
// named in docs/provisioning.md — the framework table is where the
// "why poweroff is a valid signal here" justification lives. A
// provider missing from the doc is unjustified by definition.
func TestPoweroffProvidersDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../docs/provisioning.md")
	if err != nil {
		t.Skip("docs/provisioning.md not reachable from package dir")
	}
	var missing []string
	for token, ctor := range providerCtors {
		p := ctor()
		if p.completion().kind != completePoweroff {
			continue
		}
		if !strings.Contains(string(doc), "`"+p.id()+"`") &&
			!strings.Contains(string(doc), "| "+p.id()+" |") &&
			!strings.Contains(string(doc), "|"+p.id()+"|") {
			missing = append(missing, token)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("poweroff providers missing from docs/provisioning.md: %v", missing)
	}
}
