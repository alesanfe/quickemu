package qespec

// e2e_provision_exceptions_test.go — O-001/O-003: the exceptions
// register is a first-class contract. Every entry must be complete,
// typed, scoped, dated and bounded — an exception explains a gap, it
// can never convert a failure into a pass, and an expired exception
// breaks the gate instead of silently extending itself.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

var exceptionTypes = []string{
	"upstream", "structural", "licensing", "hardware",
	"architecture", "not-automatable", "eol", "mirror-retired",
	"security-risk", "cost-disproportionate",
}

type exceptionFull struct {
	ID    string `json:"id"`
	Scope struct {
		OS      string `json:"os"`
		Release string `json:"release"`
		Edition string `json:"edition"`
		Arch    string `json:"arch"`
	} `json:"scope"`
	Type                   string `json:"type"`
	Description            string `json:"description"`
	Evidence               string `json:"evidence"`
	Owner                  string `json:"owner"`
	CreatedAt              string `json:"createdAt"`
	ReviewAt               string `json:"reviewAt"`
	ExpiresAt              string `json:"expiresAt"`
	MaximumValidationLevel string `json:"maximumValidationLevel"`
	Impact                 string `json:"impact"`
	Workaround             string `json:"workaround"`
	ClosureCondition       string `json:"closureCondition"`
	UpstreamReference      string `json:"upstreamReference"`
}

func loadExceptionsFull(t *testing.T) []exceptionFull {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(Root(),
		"tools", "qespec", "testdata", "provision-exceptions.json"))
	if err != nil {
		t.Fatalf("exceptions read: %v", err)
	}
	var reg struct {
		Schema     string          `json:"schema"`
		Exceptions []exceptionFull `json:"exceptions"`
	}
	if err := json.Unmarshal(b, &reg); err != nil {
		t.Fatalf("exceptions parse: %v", err)
	}
	if reg.Schema != "provision-exceptions/v1" {
		t.Fatalf("schema %q", reg.Schema)
	}
	return reg.Exceptions
}

// TestProvisionExceptionsSchema enforces the register contract:
// every exception has an owner, evidence, dates, a controlled type,
// a parseable level ceiling, and an expiry that forces review.
func TestProvisionExceptionsSchema(t *testing.T) {
	now := time.Now()
	ids := map[string]bool{}
	for _, e := range loadExceptionsFull(t) {
		if e.ID == "" || ids[e.ID] {
			t.Errorf("exception id %q empty or duplicated", e.ID)
		}
		ids[e.ID] = true
		if e.Scope.OS == "" {
			t.Errorf("%s: scope.os required (use \"*\" for all)", e.ID)
		}
		if !slices.Contains(exceptionTypes, e.Type) {
			t.Errorf("%s: type %q outside vocabulary", e.ID, e.Type)
		}
		for field, v := range map[string]string{
			"description": e.Description, "evidence": e.Evidence,
			"owner": e.Owner, "impact": e.Impact,
			"closureCondition": e.ClosureCondition,
		} {
			if v == "" {
				t.Errorf("%s: %s required", e.ID, field)
			}
		}
		if _, ok := qelib.ParseValidationLevel(e.MaximumValidationLevel); !ok {
			t.Errorf("%s: maximumValidationLevel %q not L0-L10",
				e.ID, e.MaximumValidationLevel)
		}
		created, err1 := time.Parse("2006-01-02", e.CreatedAt)
		review, err2 := time.Parse("2006-01-02", e.ReviewAt)
		expires, err3 := time.Parse("2006-01-02", e.ExpiresAt)
		if err1 != nil || err2 != nil || err3 != nil {
			t.Errorf("%s: dates must be YYYY-MM-DD", e.ID)
			continue
		}
		if !review.After(created) {
			t.Errorf("%s: reviewAt must postdate createdAt", e.ID)
		}
		if !expires.After(review) {
			t.Errorf("%s: expiresAt must postdate reviewAt", e.ID)
		}
		if expires.Before(now) {
			// O-003: an expired exception is an open quality-gate
			// violation, not a soft reminder.
			t.Errorf("%s: EXPIRED %s — review or close it", e.ID, e.ExpiresAt)
		}
	}
}
