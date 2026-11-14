package qespec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// ---- spec/contract/v1_compat_spec.sh ----
//
// Contract evolution pins (QEM-011/012): the v1 envelope is a
// consumer contract — Quickgui parses it. These tests freeze the
// minimal viable shape and prove additive evolution stays safe:
// required keys never disappear, unknown fields never break a
// tolerant reader, and error objects keep their documented keys.

// v1Envelope is the consumer-side decode — only the fields a v1
// client may rely on. Unknown keys are ignored by design.
type v1Envelope struct {
	SchemaVersion int             `json:"schemaVersion"`
	Command       string          `json:"command"`
	Success       bool            `json:"success"`
	Data          json.RawMessage `json:"data"`
	Warnings      []any           `json:"warnings"`
	Errors        []v1Error       `json:"errors"`
	Meta          v1Meta          `json:"meta"`
}

type v1Error struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Severity  string         `json:"severity"`
	Retryable bool           `json:"retryable"`
	Details   map[string]any `json:"details"`
}

type v1Meta struct {
	QuickemuVersion string `json:"quickemuVersion"`
	Timestamp       string `json:"timestamp"`
}

// The minimal envelope a v1 client must accept: exactly the schema's
// required keys, no optional extras. If this stops decoding, every
// existing consumer breaks.
const v1MinimalEnvelope = `{
  "schemaVersion": 1,
  "command": "vm.status",
  "success": true,
  "data": {"state": "stopped"},
  "warnings": [],
  "errors": [],
  "meta": {"quickemuVersion": "0.0.0-test", "timestamp": "2026-01-01T00:00:00Z"}
}`

func TestEnvelopeV1MinimalSeed(t *testing.T) {
	var env v1Envelope
	if err := json.Unmarshal([]byte(v1MinimalEnvelope), &env); err != nil {
		t.Fatalf("minimal v1 envelope does not decode: %v", err)
	}
	if env.SchemaVersion != 1 || env.Command != "vm.status" || !env.Success {
		t.Fatalf("minimal envelope decoded wrong: %+v", env)
	}
	if env.Meta.QuickemuVersion == "" || env.Meta.Timestamp == "" {
		t.Fatal("meta lost required fields")
	}
}

// Additive evolution is the schema's promise (additionalProperties:
// true): a live envelope decorated with unknown keys at every level
// must still satisfy the consumer decode AND the JSON schema.
func TestEnvelopeAdditiveTolerance(t *testing.T) {
	r := Run(t, "quickemu", nil, "--capabilities", "--format", "json")
	if r.Failed() {
		t.Fatalf("--capabilities rc=%d", r.Code)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &m); err != nil {
		t.Fatalf("envelope not JSON: %v", err)
	}
	// Inject unknown keys top-level and inside data/meta.
	m["futureField"] = map[string]any{"nested": true}
	if d, ok := m["data"].(map[string]any); ok {
		d["futureNested"] = []any{1, 2, 3}
	}
	if meta, ok := m["meta"].(map[string]any); ok {
		meta["futureMeta"] = "x"
	}
	decorated, _ := json.Marshal(m)
	var env v1Envelope
	if err := json.Unmarshal(decorated, &env); err != nil {
		t.Fatalf("additive fields broke consumer decode: %v", err)
	}
	if env.SchemaVersion != 1 {
		t.Fatal("schemaVersion changed under additive evolution")
	}
}

// The response schema must keep declaring additive tolerance —
// tightening additionalProperties would be a breaking change
// disguised as a schema edit.
func TestResponseSchemaAllowsAdditiveFields(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(Root(), "schemas", "v1", "response.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s["additionalProperties"] != true {
		t.Fatal("response.schema.json no longer allows additive fields — " +
			"that is a v1 breaking change, bump the schema instead")
	}
	for _, k := range []string{"schemaVersion", "command", "success", "data", "warnings", "errors", "meta"} {
		req, _ := s["required"].([]any)
		found := false
		for _, r := range req {
			if r == k {
				found = true
			}
		}
		if !found {
			t.Fatalf("required key %q dropped from response schema", k)
		}
	}
}

// Error objects are part of the consumer contract: a failing command
// must emit errors whose entries carry code/message/severity/
// retryable — Quickgui classifies failures on exactly these fields.
func TestErrorObjectContract(t *testing.T) {
	r := Run(t, "quickemu", nil, "--vm", filepath.Join(t.TempDir(), "gone.conf"), "--status", "--format", "json")
	m := r.Envelope(t)
	if m["success"] != false {
		t.Fatal("missing-conf status reported success")
	}
	errs, _ := m["errors"].([]any)
	if len(errs) == 0 {
		t.Fatal("failure envelope carries no errors")
	}
	for _, e := range errs {
		oe, ok := e.(map[string]any)
		if !ok {
			t.Fatalf("error entry is not an object: %v", e)
		}
		for _, k := range []string{"code", "message", "severity", "retryable"} {
			if _, ok := oe[k]; !ok {
				t.Fatalf("error entry missing %q: %v", k, oe)
			}
		}
	}
}
