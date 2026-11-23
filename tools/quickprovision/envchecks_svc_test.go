package main

// envchecks_svc_test.go — regression battery for the svc-<purpose>
// liveness probe. The generated shell runs against STUBBED service
// managers in PATH so each historical false-green is reproduced
// deterministically:
//
//   systemd: is-active prints "inactive" — contains the substring
//            "active"; a substring match passed a dead service.
//   sysv:    status prints "is not running" — contains "running".
//   openrc:  a custom runscript prints "not started".
//   smf:     svcs -x output means the service is BROKEN; healthy is
//            STATE=online with no -x chatter.
//
// The stubs are tiny /bin/sh programs; the probe must behave against
// the same words a real guest prints.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// svcStub writes one executable stub; body is a shell fragment that
// receives the service name as $2 after the subcommand in $1.
func svcStub(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("stub %s: %v", name, err)
	}
}

// svcProbeScript returns the generated svc-<purpose> shell for the
// php purpose (4 alternative service names — only an installed one
// may count).
func svcProbeScript(t *testing.T) string {
	t.Helper()
	p := &Profile{}
	p.Provision.Purposes = []string{"php"}
	for _, c := range purposeEnvChecks(p) {
		if c.id == "svc-php" {
			return c.sh
		}
	}
	t.Fatal("svc-php probe not generated")
	return ""
}

// runSvcProbe executes the probe with dir prepended to PATH.
func runSvcProbe(t *testing.T, script, dir string) int {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "STUBDB="+dir,
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	err := cmd.Run()
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	t.Fatalf("probe run: %v", err)
	return -1
}

// absentMgrStubs installs do-nothing stubs so every manager the stub
// db does not configure reads as "not installed here".
func absentMgrStubs(t *testing.T, dir string) {
	t.Helper()
	for _, m := range []string{"systemctl", "rc-service", "service", "svcs"} {
		svcStub(t, dir, m, `exit 1`)
	}
}

func TestSvcProbeSystemdInactiveIsDead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell probe — posix only")
	}
	dir := t.TempDir()
	absentMgrStubs(t, dir)
	// php8.3-fpm installed but INACTIVE — the substring trap.
	os.WriteFile(filepath.Join(dir, "php8.3-fpm.installed"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "php8.3-fpm.state"), []byte("inactive\n"), 0o644)
	svcStub(t, dir, "systemctl", `case "$1" in
cat) [ -f "$STUBDB/$2.installed" ];;
is-active) cat "$STUBDB/$2.state" 2>/dev/null || echo unknown;;
*) exit 1;; esac`)
	if rc := runSvcProbe(t, svcProbeScript(t), dir); rc != 1 {
		t.Fatalf("inactive service must fail: rc=%d", rc)
	}
	os.WriteFile(filepath.Join(dir, "php8.3-fpm.state"), []byte("active\n"), 0o644)
	if rc := runSvcProbe(t, svcProbeScript(t), dir); rc != 0 {
		t.Fatalf("active service must pass: rc=%d", rc)
	}
}

func TestSvcProbeSysvNotRunningIsDead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell probe — posix only")
	}
	dir := t.TempDir()
	absentMgrStubs(t, dir)
	os.WriteFile(filepath.Join(dir, "php8.2-fpm.installed"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "php8.2-fpm.status"), []byte("php-fpm is not running\n"), 0o644)
	// service(8) is `service <name> <action>` — the unit is $1.
	svcStub(t, dir, "service", `[ -f "$STUBDB/$1.installed" ] || exit 1
cat "$STUBDB/$1.status" 2>/dev/null || true`)
	if rc := runSvcProbe(t, svcProbeScript(t), dir); rc != 1 {
		t.Fatalf("'is not running' must fail: rc=%d", rc)
	}
	os.WriteFile(filepath.Join(dir, "php8.2-fpm.status"), []byte("php-fpm (pid 9) is running ...\n"), 0o644)
	if rc := runSvcProbe(t, svcProbeScript(t), dir); rc != 0 {
		t.Fatalf("'is running' must pass: rc=%d", rc)
	}
}

func TestSvcProbeSmfDegradedIsDead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell probe — posix only")
	}
	dir := t.TempDir()
	absentMgrStubs(t, dir)
	os.WriteFile(filepath.Join(dir, "php-fpm.installed"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "php-fpm.state"), []byte("degraded\n"), 0o644)
	// svcs -o FMRI answers existence; -H -o STATE prints the state.
	svcStub(t, dir, "svcs", `for last in "$@"; do :; done
[ -f "$STUBDB/$last.installed" ] || exit 1
case "$*" in
*FMRI*) exit 0;;
*STATE*) cat "$STUBDB/$last.state" 2>/dev/null || true;;
esac`)
	if rc := runSvcProbe(t, svcProbeScript(t), dir); rc != 1 {
		t.Fatalf("degraded service must fail: rc=%d", rc)
	}
	os.WriteFile(filepath.Join(dir, "php-fpm.state"), []byte("online\n"), 0o644)
	if rc := runSvcProbe(t, svcProbeScript(t), dir); rc != 0 {
		t.Fatalf("online service must pass: rc=%d", rc)
	}
}

func TestSvcProbeNothingInstalledIsNA(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell probe — posix only")
	}
	dir := t.TempDir()
	absentMgrStubs(t, dir)
	if rc := runSvcProbe(t, svcProbeScript(t), dir); rc != 77 {
		t.Fatalf("no managed service must be an honest 77: rc=%d", rc)
	}
}
