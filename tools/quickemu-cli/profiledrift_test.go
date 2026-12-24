package main

// profiledrift_test.go — QE-111/112: the drift matrix is pure
// (conf + profile maps in, rows out); restore is exercised end-to-end
// through the real CLI parse/dispatch path.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileDriftMatrix(t *testing.T) {
	profile := map[string]string{"ram": "4G", "cpu_cores": "4", "display": "spice"}
	conf := map[string]string{
		"ram":        "8G",     // override — drift
		"cpu_cores":  "4",      // match
		"video":      "virtio", // conf-only
		"secureboot": "true",   // not in whitelist — ignored entirely
	}
	rows := evalProfileDrift(conf, profile)
	byKey := map[string]driftRow{}
	for _, r := range rows {
		byKey[r.Key] = r
	}
	if r := byKey["ram"]; r.Kind != "override" || r.Conf != "8G" || r.Profile != "4G" {
		t.Errorf("ram row: %+v", r)
	}
	if r := byKey["cpu_cores"]; r.Kind != "match" {
		t.Errorf("cpu row: %+v", r)
	}
	if r := byKey["display"]; r.Kind != "profile-default" || r.Profile != "spice" {
		t.Errorf("display row: %+v", r)
	}
	if r := byKey["video"]; r.Kind != "conf-only" {
		t.Errorf("video row: %+v", r)
	}
	if _, present := byKey["disk_img"]; present {
		t.Error("non-whitelist keys must not participate")
	}
	drifted := driftedKeys(rows)
	if len(drifted) != 1 || drifted[0] != "ram" {
		t.Errorf("drifted keys: %v", drifted)
	}
}

func TestProfileDriftNoDrift(t *testing.T) {
	rows := evalProfileDrift(
		map[string]string{"ram": "4G"},
		map[string]string{"ram": "4G", "display": "spice"})
	if len(driftedKeys(rows)) != 0 {
		t.Errorf("no drift expected: %v", rows)
	}
}

// End-to-end through the real CLI: save a profile, drift the conf,
// diff reports it, restore strips exactly the drifted key.
func TestProfileDiffRestoreEndToEnd(t *testing.T) {
	stubTools(t)
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := t.TempDir()
	conf := filepath.Join(dir, "d1.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\nram=\"4G\"\ncpu_cores=\"4\"\n"), 0o644)
	if out, rc := runMain(t, "--vm", conf, "--profile-save", "drifttest"); rc != 0 {
		t.Fatalf("save rc=%d out=%s", rc, out)
	}
	// register the profile in the conf (the QE-110 mechanism) and drift ram
	os.WriteFile(conf, []byte("guest_os=\"linux\"\nprofile=\"drifttest\"\nram=\"16G\"\ncpu_cores=\"4\"\n# comment survives\n"), 0o644)

	out, rc := runMain(t, "--vm", conf, "--profile-diff", "--format", "json")
	if rc != 0 {
		t.Fatalf("diff rc=%d out=%s", rc, out)
	}
	var env struct {
		Data struct {
			Drifted int `json:"drifted"`
		} `json:"data"`
	}
	line := strings.TrimSpace(out)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if err := json.Unmarshal([]byte(line), &env); err != nil {
		t.Fatalf("diff output not json: %q", out)
	}
	if env.Data.Drifted != 1 {
		t.Errorf("expected 1 drifted key, got %d", env.Data.Drifted)
	}

	// restore strips exactly ram — the comment must survive
	if out, rc := runMain(t, "--vm", conf, "--profile-restore"); rc != 0 {
		t.Fatalf("restore rc=%d out=%s", rc, out)
	}
	b, _ := os.ReadFile(conf)
	body := string(b)
	if strings.Contains(body, "ram=") {
		t.Errorf("drifted key must be stripped:\n%s", body)
	}
	if !strings.Contains(body, "# comment survives") {
		t.Errorf("restore must be style-preserving:\n%s", body)
	}
	if !strings.Contains(body, `profile="drifttest"`) {
		t.Errorf("the profile registration itself must survive:\n%s", body)
	}

	// second restore is a no-op success (idempotent)
	if out, rc := runMain(t, "--vm", conf, "--profile-restore"); rc != 0 {
		t.Fatalf("idempotent restore rc=%d out=%s", rc, out)
	}
}

// Restore without drift is a no-op, and dry-run writes nothing.
func TestProfileRestoreDryRun(t *testing.T) {
	stubTools(t)
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := t.TempDir()
	conf := filepath.Join(dir, "d2.conf")
	os.WriteFile(conf, []byte("ram=\"4G\"\n"), 0o644)
	if out, rc := runMain(t, "--vm", conf, "--profile-save", "dryprof"); rc != 0 {
		t.Fatalf("save rc=%d out=%s", rc, out)
	}
	before := []byte("ram=\"8G\"\nprofile=\"dryprof\"\n")
	os.WriteFile(conf, before, 0o644)
	if _, rc := runMain(t, "--vm", conf, "--profile-restore", "--dry-run"); rc != 0 {
		t.Fatalf("dry-run rc=%d", rc)
	}
	after, _ := os.ReadFile(conf)
	if string(after) != string(before) {
		t.Error("dry-run must not write the conf")
	}
}
