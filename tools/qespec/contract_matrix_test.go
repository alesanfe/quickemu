package qespec

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- QE-001..007: v1 contract matrix, malformed rejection, version
// gate and schema coverage audit. The consumer contract (Quickgui)
// decodes exactly this envelope — every rule pinned here is a rule a
// real client relies on.

// v1Decode mirrors consumer strictness: a single JSON document with
// no trailing data. Concatenated documents are rejected — a client
// reading one envelope must never silently take the first.
func v1Decode(raw string) (v1Envelope, error) {
	var env v1Envelope
	dec := json.NewDecoder(strings.NewReader(raw))
	if err := dec.Decode(&env); err != nil {
		return env, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return env, fmt.Errorf("trailing JSON value after envelope")
		}
		return env, err
	}
	return env, nil
}

// QE-003: malformed producer output must be rejected, never silently
// half-decoded into a plausible-looking envelope.
func TestEnvelopeMalformedRejection(t *testing.T) {
	cases := map[string]string{
		"truncated":     `{"schemaVersion":1,"command":"vm.status","succ`,
		"empty":         ``,
		"whitespace":    "   \n\t ",
		"two-documents": v1MinimalEnvelope + "\n" + v1MinimalEnvelope,
		"jsonl-mixed":   "not json\n" + v1MinimalEnvelope,
		"trailing-data": v1MinimalEnvelope + "\nGARBAGE",
		"wrong-version-type": `{
			"schemaVersion": "1", "command": "vm.status", "success": true,
			"data": {}, "warnings": [], "errors": [],
			"meta": {"quickemuVersion": "x", "timestamp": "t"}
		}`,
		"errors-not-array": `{
			"schemaVersion": 1, "command": "vm.status", "success": false,
			"data": {}, "warnings": [], "errors": {"code": "X"},
			"meta": {"quickemuVersion": "x", "timestamp": "t"}
		}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := v1Decode(raw); err == nil {
				t.Fatalf("malformed envelope accepted: %.80q", raw)
			}
		})
	}
}

// QE-002/007: the version gate is the compat boundary — v1 consumers
// accept integer schemaVersion==1 only; additive fields inside are
// fine (TestEnvelopeAdditiveTolerance), a version bump is not.
func TestEnvelopeVersionGate(t *testing.T) {
	for _, v := range []string{"0", "2", "-1", "1.5", `"1"`, "null"} {
		raw := strings.Replace(v1MinimalEnvelope,
			`"schemaVersion": 1`, `"schemaVersion": `+v, 1)
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("fixture %s not JSON: %v", v, err)
		}
		// Only the exact integer 1 passes the gate — every other JSON
		// representation must be distinguishable from it.
		f, isNum := m["schemaVersion"].(float64)
		if !isNum || f != 1 {
			continue // correctly rejected
		}
		t.Fatalf("version literal %s decodes as numeric 1 — gate cannot distinguish it", v)
	}
	var env v1Envelope
	if err := json.Unmarshal([]byte(v1MinimalEnvelope), &env); err != nil {
		t.Fatal(err)
	}
	if env.SchemaVersion != 1 {
		t.Fatalf("v1 seed decoded as version %d", env.SchemaVersion)
	}
}

// QE-001 meta: the schema checker must be able to fail — a gate that
// cannot reject is not a gate. envelopeViolations is the same check
// conforms() applies to live output; these cases prove it bites.
func TestEnvelopeCheckerSelfTest(t *testing.T) {
	sch := loadSchema(t, "response.schema.json")
	good := map[string]any{
		"schemaVersion": float64(1), "command": "c", "success": true,
		"data": map[string]any{}, "warnings": []any{}, "errors": []any{},
		"meta": map[string]any{"quickemuVersion": "x", "timestamp": "t"},
	}
	if v := envelopeViolations(sch, good); len(v) != 0 {
		t.Fatalf("valid envelope flagged: %v", v)
	}
	for _, k := range []string{"schemaVersion", "command", "success", "data", "warnings", "errors", "meta"} {
		bad := map[string]any{}
		for kk, vv := range good {
			if kk != k {
				bad[kk] = vv
			}
		}
		if v := envelopeViolations(sch, bad); len(v) == 0 {
			t.Fatalf("envelope missing %q passed the checker", k)
		}
	}
	extra := map[string]any{}
	for k, v := range good {
		extra[k] = v
	}
	extra["undeclared"] = true
	if v := envelopeViolations(sch, extra); len(v) == 0 {
		t.Fatal("undeclared top-level key passed the checker")
	}
	wrongVer := map[string]any{}
	for k, v := range good {
		wrongVer[k] = v
	}
	wrongVer["schemaVersion"] = float64(2)
	if v := envelopeViolations(sch, wrongVer); len(v) == 0 {
		t.Fatal("schemaVersion 2 passed the const check")
	}
}

// schemaCoverageRegistry pins which test proves each schemas/v1 file
// — a schema without a consumer is dead weight or, worse, drift.
var schemaCoverageRegistry = map[string]string{
	"capabilities.schema.json":   "qespec TestSchemaConformance (--capabilities)",
	"vm-list.schema.json":        "qespec TestSchemaConformance (--list-vms)",
	"vm-status.schema.json":      "qespec TestSchemaConformance (--status)",
	"delete-plan.schema.json":    "qespec TestSchemaConformance (--delete-plan)",
	"execution-plan.schema.json": "qespec TestSchemaConformance (--dry-run)",
	"response.schema.json":       "qelib schema_test.go (envelope) + qespec conforms",
	"catalog.schema.json":        "quickget-catalog catalog_schema_test.go (catalog.json)",
	"vm-config.schema.json":      "quickemu-toml conf contract tests",
	"vm-toml.schema.json":        "quickemu-toml emit/parse tests",
	"vm-snapshots.schema.json":   "quickemu-vm snapshot tests (vm.snapshot.*)",
	"error.schema.json":          "qespec TestErrorObjectContract",
}

// QE-005: every schema file must have a named consumer — the registry
// and the directory must match exactly, both directions.
func TestSchemaCoverageRegistry(t *testing.T) {
	ents, err := os.ReadDir(filepath.Join(Root(), "schemas", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	onDisk := map[string]bool{}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".schema.json") {
			onDisk[e.Name()] = true
			if _, ok := schemaCoverageRegistry[e.Name()]; !ok {
				t.Errorf("schema %s has no registered consumer test", e.Name())
			}
		}
	}
	for name := range schemaCoverageRegistry {
		if !onDisk[name] {
			t.Errorf("registry names %s but the file is gone", name)
		}
	}
}

// QE-006: envelopes emitted by real commands must satisfy the
// response schema — extend conformance beyond the original five to
// every JSON-emitting command that runs without a live VM.
func TestSchemaConformanceExtended(t *testing.T) {
	d := t.TempDir()
	// --plugins lists the plugin surface without a VM.
	conforms(t, "response.schema.json", d, "--plugins", "--format", "json")
	// --doctor is per-VM: a minimal conf still yields a vm.doctor
	// envelope (findings vary, the shape must not).
	Write(t, d, "vm1.conf", "guest_os=\"linux\"\ndisk_img=\"v/d.qcow2\"\niso=\"v/i.iso\"\n")
	conforms(t, "response.schema.json", d, "--vm", "vm1.conf", "--doctor", "--format", "json")
}
