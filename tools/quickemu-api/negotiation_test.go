package main

// negotiation_test.go: QE-023/024 — the capabilities document is the
// negotiation surface. It must expose the envelope schema version and
// that version must agree with the CLI contract schema, or clients
// negotiating on it would diverge from what envelopes actually carry.

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func capabilitiesData(t *testing.T) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	handleCapabilities(rec, httptest.NewRequest("GET", "/v1/capabilities", nil))
	var resp struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Data
}

func TestCapabilitiesExposesSchemaVersion(t *testing.T) {
	data := capabilitiesData(t)
	v, ok := data["schemaVersion"]
	if !ok {
		t.Fatal("capabilities omits schemaVersion — clients cannot negotiate envelope shape")
	}
	if v.(float64) != 1 {
		t.Fatalf("schemaVersion = %v, want 1", v)
	}
}

// The advertised version must match the CLI contract schema's const —
// the two are the same envelope contract, so they cannot drift apart.
// Reads the repo schema relative to the test working directory.
func TestSchemaVersionMatchesResponseSchema(t *testing.T) {
	b, err := os.ReadFile("../../schemas/v1/response.schema.json")
	if err != nil {
		t.Skip("repo schema not reachable from module test dir")
	}
	var schema struct {
		Properties struct {
			SchemaVersion struct {
				Const int `json:"const"`
			} `json:"schemaVersion"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}
	data := capabilitiesData(t)
	got := int(data["schemaVersion"].(float64))
	if got != schema.Properties.SchemaVersion.Const {
		t.Fatalf("capabilities schemaVersion %d != response.schema.json const %d",
			got, schema.Properties.SchemaVersion.Const)
	}
}

// The negotiation contract documentation must exist and name the rules
// clients follow — an undocumented negotiation surface is a rumor.
func TestNegotiationContractDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/quickemu-api.md")
	if err != nil {
		t.Skip("repo docs not reachable from module test dir")
	}
	doc := string(b)
	for _, need := range []string{"schemaVersion", "negotiation", "commands", "endpoints"} {
		if !strings.Contains(strings.ToLower(doc), strings.ToLower(need)) {
			t.Errorf("quickemu-api.md negotiation contract missing %q", need)
		}
	}
}
