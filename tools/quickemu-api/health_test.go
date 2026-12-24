package main

// health_test.go: QE-084 — the API surfaces the same health rollup the
// CLI reports: per-VM in the state endpoint, aggregated in host stats.

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestVMStateCarriesHealth(t *testing.T) {
	dir := useDataDir(t)
	vmDir := filepath.Join(dir, "vms", "hvm")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	handleVMState(rec, "hvm")
	var resp struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data["state"] != "stopped" || resp.Data["health"] != "ok" {
		t.Fatalf("data = %v — stopped VM must read healthy", resp.Data)
	}
}

func TestHostStatsAggregatesHealth(t *testing.T) {
	dir := useDataDir(t)
	// One disk-only VM — probeVM resolves it stopped, hence ok.
	vmDir := filepath.Join(dir, "vms", "solo")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vms", "solo.conf"),
		[]byte("guest_os=linux\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stats := hostStats()
	agg, ok := stats["vms_health"].(map[string]int)
	if !ok {
		t.Fatalf("vms_health missing or wrong type: %T", stats["vms_health"])
	}
	total := agg["ok"] + agg["broken"] + agg["transitional"] + agg["unknown"]
	if total == 0 {
		t.Fatalf("health aggregate empty with a VM present: %v", agg)
	}
	if agg["ok"] < 1 {
		t.Fatalf("stopped VM must aggregate as ok: %v", agg)
	}
}
