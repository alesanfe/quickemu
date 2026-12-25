// checkjson_test.go — `quickget --check-json` tests: coded
// results per combination + the v1 envelope contract.
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func envelopeData(t *testing.T, out string) map[string]any {
	t.Helper()
	var env struct {
		Command string         `json:"command"`
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("envelope parse: %v\n%s", err, out)
	}
	if env.Command != "quickget.check" {
		t.Fatalf("command = %q", env.Command)
	}
	if !env.Success {
		t.Fatal("envelope success=false — probe ran, verdicts live in data")
	}
	return env.Data
}

func TestActCheckJSONPass(t *testing.T) {
	setupCatalog(t)
	t.Setenv("QC_CHECKJSON",
		`{"status":"pass","url":"https://x/a.iso"}`)
	got := actCheckJSON("alpine", "3.19", "virt", "amd64")
	if len(got) != 1 {
		t.Fatalf("results = %+v", got)
	}
	r := got[0]
	if r.Status != "pass" || r.URL != "https://x/a.iso" {
		t.Fatalf("result = %+v", r)
	}
	if r.OS != "alpine" || r.Release != "3.19" || r.Edition != "virt" ||
		r.Arch != "amd64" {
		t.Fatalf("result missing combo fields: %+v", r)
	}
}

func TestActCheckJSONProbeStatuses(t *testing.T) {
	setupCatalog(t)
	t.Setenv("QC_REL", "1")
	t.Setenv("QC_CHECKJSON",
		`{"status":"fail","url":"https://x/dead.iso","reason":"http 404"}`)
	got := actCheckJSON("plain", "1", "", "amd64")
	if len(got) != 1 || got[0].Status != "fail" ||
		got[0].Reason != "http 404" {
		t.Fatalf("fail result = %+v", got)
	}
	t.Setenv("QC_CHECKJSON", `not json at all`)
	got = actCheckJSON("plain", "1", "", "amd64")
	if got[0].Status != "error" || got[0].Reason == "" {
		t.Fatalf("unparseable probe = %+v", got)
	}
}

func TestActCheckJSONGates(t *testing.T) {
	setupCatalog(t)
	// Arch unsupported → coded skip, no probe call.
	got := actCheckJSON("plain", "1", "", "arm64")
	if len(got) != 1 || got[0].Status != "skip" ||
		!strings.Contains(got[0].Reason, "not available") {
		t.Fatalf("arch skip = %+v", got)
	}
	// Editions required but missing → coded error.
	got = actCheckJSON("alpine", "3.19", "", "amd64")
	if len(got) != 1 || got[0].Status != "error" ||
		got[0].Reason != "edition required" {
		t.Fatalf("edition gate = %+v", got)
	}
	// Trust below minimum → coded error.
	oldMin := minTrust
	t.Setenv("QC_TRUST", "E")
	minTrust = "D"
	defer func() { minTrust = oldMin }()
	got = actCheckJSON("alpine", "3.19", "virt", "amd64")
	if got[0].Status != "error" ||
		!strings.Contains(got[0].Reason, "trust") {
		t.Fatalf("trust gate = %+v", got)
	}
}

func TestRunChecksJSONEnvelope(t *testing.T) {
	setupCatalog(t)
	// plain is amd64-only in the fixture — pin the probe arch or the
	// availability gate (correctly) answers skip on arm64 hosts.
	oldArch := arch
	defer func() { arch = oldArch }()
	arch = "amd64"
	t.Setenv("QC_REL", "1")
	t.Setenv("QC_CHECKJSON",
		`{"status":"pass","url":"https://x/a.iso"}`)
	out := captureStdout(t, func() {
		if rc := runChecksJSON("plain", "1", ""); rc != 0 {
			t.Errorf("rc = %d, want 0", rc)
		}
	})
	data := envelopeData(t, out)
	results, _ := data["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("results = %v", data["results"])
	}
	summary, _ := data["summary"].(map[string]any)
	if summary["pass"] != float64(1) {
		t.Fatalf("summary = %v", summary)
	}
}

func TestRunChecksJSONFailExit(t *testing.T) {
	setupCatalog(t)
	// Same amd64-only fixture pinning as TestRunChecksJSONEnvelope.
	oldArch := arch
	defer func() { arch = oldArch }()
	arch = "amd64"
	t.Setenv("QC_REL", "1")
	t.Setenv("QC_CHECKJSON", `{"status":"fail","reason":"http 404"}`)
	rc := -1
	captureStdout(t, func() {
		rc = runChecksJSON("plain", "1", "")
	})
	if rc != 1 {
		t.Fatalf("rc = %d, want 1 on fail", rc)
	}
}

func TestValidateReleaseQuiet(t *testing.T) {
	setupCatalog(t)
	ok, msg := validateReleaseQuiet("alpine", "3.19")
	if !ok || msg != "" {
		t.Fatalf("known release: ok=%v msg=%q", ok, msg)
	}
	ok, msg = validateReleaseQuiet("alpine", "9.9")
	if ok || !strings.Contains(msg, "not a supported release") {
		t.Fatalf("bad release: ok=%v msg=%q", ok, msg)
	}
}

// --check-json must not leak prose onto stdout — the envelope is the
// only stdout contract.
func TestRunChecksJSONNoProse(t *testing.T) {
	setupCatalog(t)
	out := captureStdout(t, func() {
		runChecksJSON("alpine", "9.9", "") // bad release → error result
	})
	var env map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
		t.Fatalf("stdout is not a single envelope: %v\n%s", err, out)
	}
	if strings.Contains(out, "ERROR!") || strings.Contains(out, "SKIP:") {
		t.Fatalf("prose leaked into JSON stdout: %s", out)
	}
}

func TestActCheckJSONUnknownOS(t *testing.T) {
	setupCatalog(t)
	got := actCheckJSON("bogus-os-xyz", "", "", "amd64")
	if len(got) != 1 || got[0].Status != "error" ||
		got[0].Reason != "unknown os" {
		t.Fatalf("unknown os result = %+v", got)
	}
}

// The main() os_supported gate must exempt checkjson — otherwise an
// unknown OS exits with prose before the envelope can be emitted.
func TestOSGateExemptsCheckJSON(t *testing.T) {
	for _, op := range []string{
		"config", "homepage", "chunkcheck", "macos-support", "checkjson",
	} {
		if !osGateExempt(op) {
			t.Errorf("op %q should be exempt from the OS gate", op)
		}
	}
	for _, op := range []string{"check", "download", "show", "url", ""} {
		if osGateExempt(op) {
			t.Errorf("op %q must keep the prose OS gate", op)
		}
	}
}
