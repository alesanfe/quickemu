// main_test.go: probes are exercised directly (they degrade gracefully
// on minimal hosts) and run() through the re-exec helper for the two
// report modes — text and --format=json.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib/qetest"
)

func TestMain(m *testing.M) {
	if qetest.HelperMain("quickreport", run) {
		return
	}
	os.Exit(m.Run())
}

func runTool(t *testing.T, dir string, args ...string) (string, int) {
	out, _, rc := qetest.RunToolFull(t, nil, dir, args...)
	return out, rc
}

func TestProbes(t *testing.T) {
	if uname("-s") == "" {
		t.Error("uname must return kernel name on Linux")
	}
	if probeOSName() == "" {
		t.Error("os name empty")
	}
	if probeMemoryGB() == "" {
		t.Error("memory empty")
	}
	if probeCPUInfo() == "" {
		t.Error("cpuinfo empty")
	}
	if probeQemuArch() == "" {
		t.Error("qemu arch empty")
	}
	// probe_qemu_arch parity: qemu-system-* names, not GOARCH names —
	// amd64 hosts look up qemu-system-x86_64, arm64 → aarch64.
	switch runtime.GOARCH {
	case "amd64":
		if probeQemuArch() != "x86_64" {
			t.Errorf("amd64 host should probe x86_64, got %q", probeQemuArch())
		}
	case "arm64":
		if probeQemuArch() != "aarch64" {
			t.Errorf("arm64 host should probe aarch64, got %q", probeQemuArch())
		}
	}
	// probeQuickemu may return "" (not installed); probeGPUs may be empty.
	_ = probeQuickemu()
	_ = probeGPUs()
	_ = cmdOut("nonexistent-binary-xyz", "--version")
}

func TestHelpers(t *testing.T) {
	if cutAfter("a:b", ":") != "b" || cutAfter("ab", ":") != "ab" {
		t.Error("cutAfter")
	}
	if firstLine("x\ny") != "x" || firstLine("x") != "x" {
		t.Error("firstLine")
	}
	// qrRedact must mask IPv4 and home paths. Pin HOME/USER so the
	// assertion is hermetic — the real env differs per host/CI and the
	// previous hard-coded /home/alesanfe only redacted on the dev box.
	t.Setenv("HOME", "/home/tester")
	t.Setenv("USER", "tester")
	r := qrRedact("ip 192.168.1.7 home /home/tester/x user tester")
	if strings.Contains(r, "192.168.1.7") || strings.Contains(r, "tester") {
		t.Fatalf("redaction leaked: %q", r)
	}
}

func TestReportJSONMode(t *testing.T) {
	dir := t.TempDir()
	out, rc := runTool(t, dir, "--format=json")
	if rc != 0 {
		t.Fatalf("rc=%d %s", rc, out)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
		t.Fatalf("json mode must emit the envelope: %v\n%s", err, out)
	}
	if env["success"] != true || env["data"].(map[string]any)["os"] == "" {
		t.Fatalf("%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "quickreport.json")); err != nil {
		t.Fatal("json report file must be teed")
	}
}

func TestReportTextMode(t *testing.T) {
	dir := t.TempDir()
	out, _ := runTool(t, dir)
	if !strings.Contains(out, "Distro:") && !strings.Contains(out, "Quickemu missing") {
		t.Fatalf("text report malformed:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "quickreport.txt")); err != nil {
		t.Fatal("text report file must be teed")
	}
}

func TestRedactCredsMACAndHost(t *testing.T) {
	// credentialed URLs must keep scheme+host but drop user:pass.
	r := qrRedact("fetch https://alice:s3cret@mirror.example/iso and http://u:p@h/x")
	if strings.Contains(r, "alice") || strings.Contains(r, "s3cret") ||
		strings.Contains(r, "u:p@") {
		t.Fatalf("creds leaked: %q", r)
	}
	if !strings.Contains(r, "https://<creds>@mirror.example") {
		t.Fatalf("scheme/host mangled: %q", r)
	}
	// MACs are host-identifying — masked.
	if r := qrRedact("nic 52:54:00:ab:cd:ef up"); strings.Contains(r, "52:54:00") {
		t.Fatalf("mac leaked: %q", r)
	}
	// hostname masked in both fqdn and short forms.
	if h, err := os.Hostname(); err == nil && h != "" {
		if r := qrRedact("ran on " + h + " ok"); strings.Contains(r, h) {
			t.Fatalf("host leaked: %q", r)
		}
	}
}

func TestProbeQemuArchMap(t *testing.T) {
	// amd64→x86_64, arm64→aarch64 are the contract renames; anything
	// else passes through the GOARCH name.
	switch runtime.GOARCH {
	case "amd64":
		if probeQemuArch() != "x86_64" {
			t.Fatal(probeQemuArch())
		}
	case "arm64":
		if probeQemuArch() != "aarch64" {
			t.Fatal(probeQemuArch())
		}
	default:
		if probeQemuArch() != runtime.GOARCH {
			t.Fatal(probeQemuArch())
		}
	}
}
