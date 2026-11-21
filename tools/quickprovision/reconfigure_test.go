package main

// reconfigure_test.go — AUT-MID-002 run-state selection,
// liveness gates, credential resolution, conf discovery and the
// full reconfigureRun pipeline against the in-process sshd.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestReconfigureStepsFor(t *testing.T) {
	cases := []struct {
		sshUp, alive bool
		want         []string
	}{
		{true, true, []string{"provision", "verify"}},
		{true, false, []string{"provision", "verify"}},
		{false, true, []string{"wait-ssh", "provision", "verify"}},
		{false, false, []string{"launch", "wait-ssh", "provision", "verify"}},
	}
	for _, c := range cases {
		got := reconfigureStepsFor(c.sshUp, c.alive)
		if len(got) != len(c.want) {
			t.Fatalf("stepsFor(%v,%v) = %v", c.sshUp, c.alive, got)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("stepsFor(%v,%v)[%d] = %q want %q",
					c.sshUp, c.alive, i, got[i], c.want[i])
			}
		}
	}
}

// writeRunState drops a state.json under vmdir/.quickprovision/<id>/.
func writeRunState(t *testing.T, vmdir, runID, status string, port int) {
	t.Helper()
	d := filepath.Join(vmdir, ".quickprovision", runID)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	st := runState{RunID: runID, Status: status, SSHPort: port,
		OpID: "op-" + runID, Profile: "p.toml"}
	b, _ := json.Marshal(st)
	if err := os.WriteFile(filepath.Join(d, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPickReconfigureRun(t *testing.T) {
	dir := t.TempDir()
	// No runs → error.
	if _, err := pickReconfigureRun(dir, ""); err == nil {
		t.Fatal("empty vmdir should error")
	}
	// Unfinished runs are skipped.
	writeRunState(t, dir, "run-live", "running", 2222)
	if _, err := pickReconfigureRun(dir, ""); err == nil {
		t.Fatal("only-running should error")
	}
	// Completed wins.
	writeRunState(t, dir, "run-done", "completed", 2223)
	st, err := pickReconfigureRun(dir, "")
	if err != nil || st.RunID != "run-done" || st.SSHPort != 2223 {
		t.Fatalf("pick = %+v err=%v", st, err)
	}
	// wantRun pins; wrong status rejected.
	if _, err := pickReconfigureRun(dir, "run-live"); err == nil ||
		!strings.Contains(err.Error(), "only completed") {
		t.Fatalf("wantRun running: %v", err)
	}
	st, err = pickReconfigureRun(dir, "run-done")
	if err != nil || st.RunID != "run-done" {
		t.Fatalf("wantRun done: %+v %v", st, err)
	}
	if _, err := pickReconfigureRun(dir, "nope"); err == nil {
		t.Fatal("missing wantRun should error")
	}
	// Corrupt state.json skipped, not fatal.
	bad := filepath.Join(dir, ".quickprovision", "run-bad")
	os.MkdirAll(bad, 0o755)
	os.WriteFile(filepath.Join(bad, "state.json"), []byte("{"), 0o600)
	if _, err := pickReconfigureRun(dir, ""); err != nil {
		t.Fatalf("corrupt state should not break pick: %v", err)
	}
}

func TestLiveRunUnder(t *testing.T) {
	dir := t.TempDir()
	// Nothing → not live.
	if live, _ := liveRunUnder(dir, ""); live {
		t.Fatal("empty should not be live")
	}
	// Completed run → not live.
	writeRunState(t, dir, "run-done", "completed", 1)
	if live, _ := liveRunUnder(dir, ""); live {
		t.Fatal("completed should not be live")
	}
	// Running run with fresh state.json (<2m) → live via mtime.
	writeRunState(t, dir, "run-live", "running", 1)
	live, why := liveRunUnder(dir, "run-other")
	if !live || !strings.Contains(why, "run-live") {
		t.Fatalf("fresh running should be live: %v %q", live, why)
	}
	// exceptRun excludes itself.
	if live, _ := liveRunUnder(dir, "run-live"); live {
		t.Fatal("exceptRun must exclude itself")
	}
	// Stale mtime (>2m) → not live.
	stale := filepath.Join(dir, ".quickprovision", "run-live", "state.json")
	old := time.Now().Add(-5 * time.Minute)
	os.Chtimes(stale, old, old)
	if live, _ := liveRunUnder(dir, ""); live {
		t.Fatal("stale running state should not be live")
	}
}

func TestFindReconfigureConf(t *testing.T) {
	dir := t.TempDir()
	// Nested layout: <vmdir>/<name>.conf.
	vm := filepath.Join(dir, "myvm")
	os.MkdirAll(vm, 0o755)
	conf := filepath.Join(vm, "myvm.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o600)
	got, name, err := findReconfigureConf(vm)
	if err != nil || got != conf || name != "myvm" {
		t.Fatalf("nested = %q %q %v", got, name, err)
	}
	// Flat layout: parent/*.conf whose derived vmDir matches —
	// deriveVMDir resolves to <parent>/<name> when that dir exists.
	flat := t.TempDir()
	fconf := filepath.Join(flat, "flatvm.conf")
	os.WriteFile(fconf, []byte("guest_os=\"linux\"\n"), 0o600)
	fvm := filepath.Join(flat, "flatvm")
	os.MkdirAll(fvm, 0o755)
	if got := deriveVMDir(fconf); got != fvm {
		t.Fatalf("deriveVMDir = %q want %q", got, fvm)
	}
	got, name, err = findReconfigureConf(fvm)
	if err != nil || got != fconf || name != "flatvm" {
		t.Fatalf("flat = %q %q %v", got, name, err)
	}
	// Missing → error.
	if _, _, err := findReconfigureConf(t.TempDir()); err == nil {
		t.Fatal("no conf should error")
	}
}

func TestReconfigureAuth(t *testing.T) {
	dir := t.TempDir()
	var p Profile
	// Neither → empty.
	auth, err := reconfigureAuth(&p, dir)
	if err != nil || len(auth) != 0 {
		t.Fatalf("empty auth = %v %v", auth, err)
	}
	// Password only.
	p.Identity.Password = "pw"
	auth, err = reconfigureAuth(&p, dir)
	if err != nil || len(auth) != 1 {
		t.Fatalf("password auth = %d %v", len(auth), err)
	}
	// Keyfile only — genKeypair(artDir) writes id_ed25519 + .pub.
	p.Identity.Password = ""
	if _, err := genKeypair(dir); err != nil {
		t.Fatal(err)
	}
	p.Identity.SSHKeyFile = "id_ed25519" // relative → profileDir join
	auth, err = reconfigureAuth(&p, dir)
	if err != nil || len(auth) != 1 {
		t.Fatalf("keyfile auth = %d %v", len(auth), err)
	}
	// Both → two methods.
	p.Identity.Password = "pw"
	auth, _ = reconfigureAuth(&p, dir)
	if len(auth) != 2 {
		t.Fatalf("both auth = %d", len(auth))
	}
	// Missing keyfile → error.
	p.Identity.SSHKeyFile = "nope"
	if _, err := reconfigureAuth(&p, dir); err == nil {
		t.Fatal("missing keyfile should error")
	}
	// Garbage keyfile → parse error.
	os.WriteFile(filepath.Join(dir, "badkey"), []byte("not a key"), 0o600)
	p.Identity.SSHKeyFile = "badkey"
	if _, err := reconfigureAuth(&p, dir); err == nil {
		t.Fatal("bad keyfile should error")
	}
}

func TestVMProcessAlive(t *testing.T) {
	dir := t.TempDir()
	// No pidfile → dead.
	if vmProcessAlive(dir, "vm") {
		t.Fatal("no pidfile should be dead")
	}
	// Live pid (ourselves) → alive.
	os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	if !vmProcessAlive(dir, "vm") {
		t.Fatal("self pid should be alive")
	}
	// Dead pid → dead.
	os.WriteFile(filepath.Join(dir, "vm.pid"), []byte("99999999\n"), 0o600)
	if vmProcessAlive(dir, "vm") {
		t.Fatal("dead pid should be dead")
	}
}

func TestCmdReconfigureBadArgs(t *testing.T) {
	stubEmitErr(t)
	// Missing flags → BAD_ARGS exit 1.
	if rc := cmdReconfigure(nil); rc != 1 {
		t.Fatalf("no args rc=%d", rc)
	}
	if rc := cmdReconfigure([]string{"--profile", "x.toml"}); rc != 1 {
		t.Fatalf("no vmdir rc=%d", rc)
	}
	// Missing profile file → BAD_PROFILE.
	pf := writeProfile(t, "[profile]\nname=\"x\"\n")
	if rc := cmdReconfigure([]string{"--profile", pf,
		"--vmdir", t.TempDir()}); rc != 1 {
		t.Fatalf("bad profile rc=%d", rc)
	}
}

// reconfigureFixture builds the minimal world reconfigureRun needs:
// vmdir with a completed state.json + nested conf, and a profile
// carrying a password for auth.
func reconfigureFixture(t *testing.T, srvPort int) (string, string, *Profile) {
	t.Helper()
	vmdir := t.TempDir()
	writeRunState(t, vmdir, "run-old", "completed", srvPort)
	// Nested layout: <vmdir>/<basename(vmdir)>.conf.
	conf := filepath.Join(vmdir, filepath.Base(vmdir)+".conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o600)
	var p Profile
	p.Profile.Name = "reconf"
	p.System.OS = "debian"
	p.System.Release = "12"
	p.Identity.Username = "dev"
	p.Identity.Password = "pw"
	return vmdir, conf, &p
}

func TestReconfigureRunEndToEnd(t *testing.T) {
	// Password auth — the fixture profile carries Identity.Password.
	srv := startSSHServerPassword(t, func(cmd string) (string, int) {
		// detectPkgMgr probes: answer apt present.
		if strings.Contains(cmd, "apt") || strings.Contains(cmd, "dpkg") {
			return "", 0
		}
		return "", 0
	})
	stubEmitErr(t)
	vmdir, _, p := reconfigureFixture(t, srv.port())
	prov := NewTestProvider(t, "debian-preseed")
	rc := reconfigureRun(p, prov, t.TempDir(), vmdir, "")
	if rc != 0 {
		ev, _ := filepath.Glob(filepath.Join(vmdir,
			".quickprovision", "reconf-*", "events.jsonl"))
		for _, f := range ev {
			b, _ := os.ReadFile(f)
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			for _, l := range lines[len(lines)-min(6, len(lines)):] {
				t.Logf("EV %s", l)
			}
		}
		t.Fatalf("reconfigureRun rc=%d", rc)
	}
	// Evidence artifacts exist.
	matches, _ := filepath.Glob(filepath.Join(vmdir,
		".quickprovision", "reconf-*", "events.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("events.jsonl missing: %v", matches)
	}
	b, _ := os.ReadFile(matches[0])
	if !strings.Contains(string(b), "run.completed") {
		t.Fatalf("no run.completed in events:\n%s", b[:400])
	}
	// SHA256SUMS sealed the artifacts.
	if _, err := os.Stat(filepath.Join(filepath.Dir(matches[0]),
		"SHA256SUMS")); err != nil {
		t.Fatalf("SHA256SUMS: %v", err)
	}
}

func TestReconfigureRunNoCredentials(t *testing.T) {
	stubEmitErr(t)
	srv := startSSHServerPassword(t, func(string) (string, int) { return "", 0 })
	vmdir, _, p := reconfigureFixture(t, srv.port())
	p.Identity.Password = ""
	prov := NewTestProvider(t, "debian-preseed")
	if rc := reconfigureRun(p, prov, t.TempDir(), vmdir, ""); rc != 1 {
		t.Fatalf("no-creds rc=%d", rc)
	}
}

func TestReconfigureRunLiveConflict(t *testing.T) {
	stubEmitErr(t)
	srv := startSSHServerPassword(t, func(string) (string, int) { return "", 0 })
	vmdir, _, p := reconfigureFixture(t, srv.port())
	// A second, still-running state with fresh mtime → live conflict.
	writeRunState(t, vmdir, "run-live", "running", srv.port())
	prov := NewTestProvider(t, "debian-preseed")
	if rc := reconfigureRun(p, prov, t.TempDir(), vmdir, ""); rc != 1 {
		t.Fatalf("live-conflict rc=%d", rc)
	}
}

func TestReconfigureRunMissingRun(t *testing.T) {
	stubEmitErr(t)
	vmdir := t.TempDir()
	os.WriteFile(filepath.Join(vmdir, "vm.conf"),
		[]byte("guest_os=\"linux\"\n"), 0o600)
	var p Profile
	p.Identity.Username = "dev"
	p.Identity.Password = "pw"
	prov := NewTestProvider(t, "debian-preseed")
	if rc := reconfigureRun(&p, prov, t.TempDir(), vmdir, ""); rc != 1 {
		t.Fatalf("missing-run rc=%d", rc)
	}
}
