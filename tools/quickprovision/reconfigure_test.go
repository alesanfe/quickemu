package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AUT-MID-002/003: reconfigure target picking — only completed runs
// qualify, newest wins, --run pins an exact id.
func TestPickReconfigureRun(t *testing.T) {
	vmdir := t.TempDir()
	mk := func(runID, status string) {
		dir := filepath.Join(vmdir, ".quickprovision", runID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		st := runState{RunID: runID, Profile: "/p/" + runID + ".toml",
			Status: status, SSHPort: 2222}
		b, _ := json.Marshal(st)
		if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mk("20260101-000000-aaaa", "completed")
	mk("20260102-000000-bbbb", "failed")
	mk("20260103-000000-cccc", "completed")

	st, err := pickReconfigureRun(vmdir, "")
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	if st.RunID != "20260103-000000-cccc" {
		t.Fatalf("newest completed must win, got %s", st.RunID)
	}
	// --run pins the older completed run.
	st, err = pickReconfigureRun(vmdir, "20260101-000000-aaaa")
	if err != nil || st.RunID != "20260101-000000-aaaa" {
		t.Fatalf("--run pin failed: %v %v", st, err)
	}
	// --run on an unfinished run refuses.
	if _, err = pickReconfigureRun(vmdir, "20260102-000000-bbbb"); err == nil ||
		!strings.Contains(err.Error(), "failed") {
		t.Fatalf("unfinished --run must refuse, got %v", err)
	}
	// --run on a missing run refuses.
	if _, err = pickReconfigureRun(vmdir, "nope"); err == nil {
		t.Fatal("missing --run must refuse")
	}
}

func TestPickReconfigureRunNoneCompleted(t *testing.T) {
	vmdir := t.TempDir()
	dir := filepath.Join(vmdir, ".quickprovision", "r1")
	os.MkdirAll(dir, 0o755)
	b, _ := json.Marshal(runState{RunID: "r1", Profile: "/p.toml", Status: "running"})
	os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600)
	if _, err := pickReconfigureRun(vmdir, ""); err == nil {
		t.Fatal("no completed runs must refuse")
	}
}

// findReconfigureConf: nested <vmdir>/<name>.conf wins; flat layout
// falls back to the parent conf whose derived vmDir matches.
func TestFindReconfigureConf(t *testing.T) {
	work := t.TempDir()
	vmdir := filepath.Join(work, "myvm")
	os.MkdirAll(vmdir, 0o755)
	// Nested layout.
	nested := filepath.Join(vmdir, "myvm.conf")
	os.WriteFile(nested, []byte("name=\"myvm\"\n"), 0o644)
	conf, name, err := findReconfigureConf(vmdir)
	if err != nil || conf != nested || name != "myvm" {
		t.Fatalf("nested: %q %q %v", conf, name, err)
	}
	// Flat layout: conf beside vmDir, disk inside it.
	os.Remove(nested)
	flat := filepath.Join(work, "flatvm.conf")
	os.WriteFile(flat, []byte("disk_img=\"flatvm/disk.qcow2\"\n"), 0o644)
	os.MkdirAll(filepath.Join(work, "flatvm"), 0o755)
	conf, name, err = findReconfigureConf(filepath.Join(work, "flatvm"))
	if err != nil || conf != flat || name != "flatvm" {
		t.Fatalf("flat: %q %q %v", conf, name, err)
	}
	if _, _, err = findReconfigureConf(filepath.Join(work, "orphan")); err == nil {
		t.Fatal("orphan vmdir must refuse")
	}
}

// reconfigureAuth: ssh_key_file loads a private-key signer;
// password-only yields a password method; neither yields empty.
func TestReconfigureAuth(t *testing.T) {
	dir := t.TempDir()
	// Generate a throwaway key via the engine's own helper.
	kp, err := genKeypair(dir)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "id_ed25519")
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("genKeypair did not write %s: %v", keyPath, err)
	}

	p := &Profile{}
	p.Identity.SSHKeyFile = "id_ed25519" // relative → profileDir
	auth, err := reconfigureAuth(p, dir)
	if err != nil || len(auth) != 1 {
		t.Fatalf("key auth: %v %v", auth, err)
	}
	// Unreadable key file is a hard error, not a silent skip.
	p.Identity.SSHKeyFile = "missing"
	if _, err = reconfigureAuth(p, dir); err == nil {
		t.Fatal("missing ssh_key_file must error")
	}
	// Password-only.
	p.Identity.SSHKeyFile = ""
	p.Identity.Password = "s3cret"
	auth, err = reconfigureAuth(p, dir)
	if err != nil || len(auth) != 1 {
		t.Fatalf("password auth: %v %v", auth, err)
	}
	// Neither → empty (caller maps to NO_CREDENTIALS).
	p.Identity.Password = ""
	auth, err = reconfigureAuth(p, dir)
	if err != nil || len(auth) != 0 {
		t.Fatalf("no creds must be empty: %v %v", auth, err)
	}
	_ = kp
}

// AUT-MID-002: a completed run powers its VM off, so reconfigure must
// prepend launch/wait-ssh unless the guest is already reachable.
func TestReconfigureStepsFor(t *testing.T) {
	steps := reconfigureStepsFor(true, false)
	if len(steps) != 2 || steps[0] != "provision" {
		t.Fatalf("reachable guest: %v", steps)
	}
	// Alive but sshd not listening yet (mid-boot) → wait only.
	steps = reconfigureStepsFor(false, true)
	if len(steps) != 3 || steps[0] != "wait-ssh" || steps[1] != "provision" {
		t.Fatalf("booting guest: %v", steps)
	}
	// Powered off → boot through the conf, then wait, then provision.
	steps = reconfigureStepsFor(false, false)
	if len(steps) != 4 || steps[0] != "launch" || steps[1] != "wait-ssh" ||
		steps[2] != "provision" || steps[3] != "verify" {
		t.Fatalf("off guest: %v", steps)
	}
}
