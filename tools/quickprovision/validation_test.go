package main

import (
	"strings"
	"testing"
)

// ValidateCheckCompatibility is the coded mirror of validateProfile's
// per-check rules — the GUI consumes these codes, so each rule needs a
// fixture pinning code + field + severity.
func TestValidateCheckCompatibilityCodes(t *testing.T) {
	cases := []struct {
		name    string
		check   VerifyCheck
		want    string // expected issue code, "" = no issues
		wantFld string
	}{
		{
			name:  "silent service + expect",
			check: VerifyCheck{Type: "service", Service: "x", Expect: "active"},
			want:  CodeExpectSilentCheck, wantFld: "/verify/3/expect",
		},
		{
			name: "silent file + expect routeros-only is legal",
			check: VerifyCheck{Type: "file", Path: "/x", Expect: "y",
				Platforms: []string{"routeros"}},
			want: "",
		},
		{
			name: "silent file + expect mixed gate forbidden",
			check: VerifyCheck{Type: "file", Path: "/x", Expect: "y",
				Platforms: []string{"routeros", "linux"}},
			want: CodeExpectSilentCheck,
		},
		{
			name:  "command + expect always legal",
			check: VerifyCheck{Type: "command", Run: "true", Expect: "x"},
			want:  "",
		},
		{
			name: "unknown platform",
			check: VerifyCheck{Type: "command", Run: "x",
				Platforms: []string{"plan9"}},
			want: CodeUnknownPlatform, wantFld: "/verify/3/platforms",
		},
		{
			name:  "unknown type",
			check: VerifyCheck{Type: "teleport", Run: "x"},
			want:  CodeUnknownCheckType, wantFld: "/verify/3/type",
		},
		{
			name:  "bad severity",
			check: VerifyCheck{Type: "command", Run: "x", Severity: "fatal"},
			want:  CodeInvalidField, wantFld: "/verify/3/severity",
		},
		{
			name:  "negative timeout",
			check: VerifyCheck{Type: "command", Run: "x", TimeoutSec: -1},
			want:  CodeInvalidField, wantFld: "/verify/3/timeout_sec",
		},
		{
			name:  "negative retries",
			check: VerifyCheck{Type: "command", Run: "x", Retries: -2},
			want:  CodeInvalidField, wantFld: "/verify/3/retries",
		},
		{
			name:  "clean check",
			check: VerifyCheck{Type: "command", Run: "true", Severity: "warning"},
			want:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issues := ValidateCheckCompatibility(tc.check, 3)
			if tc.want == "" {
				if len(issues) != 0 {
					t.Fatalf("want no issues, got %+v", issues)
				}
				return
			}
			var hit *ValidationIssue
			for i := range issues {
				if issues[i].Code == tc.want {
					hit = &issues[i]
				}
			}
			if hit == nil {
				t.Fatalf("want code %s, got %+v", tc.want, issues)
			}
			if hit.Severity != "error" {
				t.Fatalf("severity = %q, want error", hit.Severity)
			}
			if tc.wantFld != "" && hit.Field != tc.wantFld {
				t.Fatalf("field = %q, want %q", hit.Field, tc.wantFld)
			}
			if hit.Parameters["index"] != 3 {
				t.Fatalf("parameters.index = %v, want 3", hit.Parameters["index"])
			}
		})
	}
}

// Multiple violations on one check all surface — the GUI needs the
// full list, not just the first.
func TestValidateCheckCompatibilityMultiple(t *testing.T) {
	issues := ValidateCheckCompatibility(VerifyCheck{
		Type: "bogus", Expect: "x",
		Platforms: []string{"amiga"}, Severity: "fatal",
	}, 0)
	codes := map[string]bool{}
	for _, is := range issues {
		codes[is.Code] = true
	}
	for _, want := range []string{
		CodeExpectSilentCheck, // bogus isn't silent — actually not emitted
	} {
		_ = want
	}
	// bogus type is not in silentCheckTypes → no expect issue; the
	// real expectations: unknown platform + unknown type + severity.
	for _, want := range []string{
		CodeUnknownPlatform, CodeUnknownCheckType, CodeInvalidField,
	} {
		if !codes[want] {
			t.Fatalf("missing code %s in %+v", want, issues)
		}
	}
	if codes[CodeExpectSilentCheck] {
		t.Fatal("non-silent bogus type must not emit expect issue")
	}
}

// validateProfileIssues aggregates: coded check issues + the
// fail-fast semantic error as PROFILE_INVALID, valid=false.
func TestValidateProfileIssuesAggregation(t *testing.T) {
	pf := writeProfile(t, `
[system]
os = "ubuntu-server"
release = "24.04"
[[verify]]
name = "svc"
type = "service"
service = "ssh"
expect = "active"
[[verify]]
name = "ok"
type = "command"
run = "true"
`)
	issues, valid := validateProfileIssues(pf, false)
	if valid {
		t.Fatal("profile with forbidden expect must be invalid")
	}
	var coded, profile int
	for _, is := range issues {
		switch is.Code {
		case CodeExpectSilentCheck:
			coded++
			if is.Field != "/verify/0/expect" {
				t.Fatalf("field = %q", is.Field)
			}
		case CodeProfileInvalid:
			profile++
			if !strings.Contains(is.Message, "expect") {
				t.Fatalf("profile issue lost the engine message: %q",
					is.Message)
			}
		default:
			t.Fatalf("unexpected code %s", is.Code)
		}
	}
	if coded != 1 || profile != 1 {
		t.Fatalf("coded=%d profile=%d, want 1+1 (%+v)", coded, profile, issues)
	}
}

func TestValidateProfileIssuesClean(t *testing.T) {
	pf := writeProfile(t, `
[system]
os = "ubuntu-server"
release = "24.04"
[[verify]]
name = "svc"
type = "service"
service = "ssh"
[[verify]]
name = "cmd"
type = "command"
run = "true"
expect = "ok"
`)
	issues, valid := validateProfileIssues(pf, false)
	if !valid || len(issues) != 0 {
		t.Fatalf("valid=%v issues=%+v", valid, issues)
	}
}

// A TOML/parse failure collapses to a single PROFILE_INVALID — there
// is no expanded profile to run per-check rules against.
func TestValidateProfileIssuesParseFailure(t *testing.T) {
	pf := writeProfile(t, "this is not = toml [")
	issues, valid := validateProfileIssues(pf, false)
	if valid || len(issues) != 1 || issues[0].Code != CodeProfileInvalid {
		t.Fatalf("valid=%v issues=%+v", valid, issues)
	}
}

// Missing required fields (system.os) also collapse to PROFILE_INVALID.
func TestValidateProfileIssuesMissingOS(t *testing.T) {
	pf := writeProfile(t, "[system]\nrelease = \"1\"\n")
	issues, valid := validateProfileIssues(pf, false)
	if valid || len(issues) != 1 || issues[0].Code != CodeProfileInvalid {
		t.Fatalf("valid=%v issues=%+v", valid, issues)
	}
}
