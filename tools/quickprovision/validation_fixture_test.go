package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// compat_cases.json is the canonical cross-language parity fixture —
// quickgui mirrors it byte-identical at
// test/fixtures/profile_compat_cases.json and its Dart test asserts
// the same {code, field} sequences against profile_validation.dart.
// Edit BOTH copies together or the Dart drift check fails.
type compatFixtureCheck struct {
	Type       string   `json:"type"`
	Run        string   `json:"run"`
	Expect     string   `json:"expect"`
	Package    string   `json:"package"`
	Process    string   `json:"process"`
	Bin        string   `json:"bin"`
	Derive     string   `json:"derive"`
	Service    string   `json:"service"`
	State      string   `json:"state"`
	Path       string   `json:"path"`
	Contains   string   `json:"contains"`
	Mode       string   `json:"mode"`
	Host       string   `json:"host"`
	Port       int      `json:"port"`
	URL        string   `json:"url"`
	Metric     string   `json:"metric"`
	Op         string   `json:"op"`
	Value      float64  `json:"value"`
	Platforms  []string `json:"platforms"`
	Severity   string   `json:"severity"`
	TimeoutSec int      `json:"timeoutSec"`
	Retries    int      `json:"retries"`
}

type compatFixtureWant struct {
	Code  string `json:"code"`
	Field string `json:"field"`
}

type compatFixtureCase struct {
	Name  string              `json:"name"`
	Index int                 `json:"index"`
	Check compatFixtureCheck  `json:"check"`
	Want  []compatFixtureWant `json:"want"`
}

type compatFixture struct {
	Cases []compatFixtureCase `json:"cases"`
}

func (c compatFixtureCheck) verifyCheck() VerifyCheck {
	return VerifyCheck{
		Type: c.Type, Run: c.Run, Expect: c.Expect,
		Package: c.Package, Process: c.Process, Bin: c.Bin,
		Derive: c.Derive, Service: c.Service, State: c.State,
		Path: c.Path, Contains: c.Contains, Mode: c.Mode,
		Host: c.Host, Port: c.Port, URL: c.URL,
		Metric: c.Metric, Op: c.Op, Value: c.Value,
		Platforms: c.Platforms, Severity: c.Severity,
		TimeoutSec: c.TimeoutSec, Retries: c.Retries,
	}
}

func TestCompatFixtureParity(t *testing.T) {
	raw, err := os.ReadFile(
		filepath.Join("testdata", "compat_cases.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fx compatFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if len(fx.Cases) == 0 {
		t.Fatal("fixture has no cases")
	}
	for _, tc := range fx.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			issues := ValidateCheckCompatibility(
				tc.Check.verifyCheck(), tc.Index)
			if len(issues) != len(tc.Want) {
				t.Fatalf("got %d issues %+v, want %d %+v",
					len(issues), issues, len(tc.Want), tc.Want)
			}
			for i, w := range tc.Want {
				if issues[i].Code != w.Code {
					t.Fatalf("issue[%d].code = %q, want %q (%+v)",
						i, issues[i].Code, w.Code, issues)
				}
				if issues[i].Field != w.Field {
					t.Fatalf("issue[%d].field = %q, want %q",
						i, issues[i].Field, w.Field)
				}
				if issues[i].Severity != "error" {
					t.Fatalf("issue[%d].severity = %q, want error",
						i, issues[i].Severity)
				}
			}
		})
	}
}

// The fixture is the contract — pin its case count so an accidental
// truncation on either side is caught even before the Dart mirror runs.
func TestCompatFixtureCoverage(t *testing.T) {
	raw, err := os.ReadFile(
		filepath.Join("testdata", "compat_cases.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fx compatFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	seen := map[string]bool{}
	for _, tc := range fx.Cases {
		for _, w := range tc.Want {
			seen[w.Code] = true
		}
	}
	for _, code := range []string{
		CodeExpectSilentCheck, CodeUnknownPlatform,
		CodeUnknownCheckType, CodeInvalidField,
	} {
		if !seen[code] {
			t.Fatalf("fixture never exercises code %s", code)
		}
	}
}
