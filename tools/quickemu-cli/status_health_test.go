package main

// status_health_test.go: QE-084 — the unified health rollup rides in
// vm.status and follows the state, never the reverse.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func statusEnvelope(t *testing.T) map[string]any {
	t.Helper()
	old := cli.outFmt
	cli.outFmt = "json"
	defer func() { cli.outFmt = old }()
	out, rc := captureStdout(actStatus)
	if rc != 0 {
		t.Fatalf("status rc=%d", rc)
	}
	var env struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
		t.Fatalf("not an envelope: %v\n%s", err, out)
	}
	return env.Data
}

func TestStatusHealthStoppedIsOK(t *testing.T) {
	mkLayout(t, "hstop")
	d := statusEnvelope(t)
	if d["state"] != "stopped" {
		t.Fatalf("state = %v", d["state"])
	}
	if d["health"] != "ok" {
		t.Fatalf("health = %v, want ok — a cleanly stopped VM needs no attention", d["health"])
	}
}

func TestStatusHealthStaleIsBroken(t *testing.T) {
	_, dir := mkLayout(t, "hstale")
	// Dead pid debris: pidfile without a live process — the crash
	// signature the rollup exists to surface.
	os.WriteFile(filepath.Join(dir, "hstale.pid"), []byte("99999999"), 0o600)
	d := statusEnvelope(t)
	if d["state"] != "stale" {
		t.Fatalf("state = %v, want stale", d["state"])
	}
	if d["health"] != "broken" {
		t.Fatalf("health = %v, want broken", d["health"])
	}
}
