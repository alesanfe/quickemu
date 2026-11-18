package main

import "fmt"

// ValidationIssue is one structured profile problem — the machine
// contract `quickprovision validate --profile` emits so a GUI can
// render coded, localizable errors instead of parsing prose. Codes
// are stable; messages are for humans only.
type ValidationIssue struct {
	Code       string         `json:"code"`
	Severity   string         `json:"severity"` // error|warning
	Field      string         `json:"field"`    // JSON-pointer-ish path, e.g. /verify/2/expect
	Message    string         `json:"message"`
	Parameters map[string]any `json:"parameters,omitempty"`
}

// Stable issue codes — the GUI mirrors these, never the messages.
const (
	CodeExpectSilentCheck  = "EXPECT_NOT_ALLOWED_FOR_SILENT_CHECK"
	CodeUnknownPlatform    = "UNKNOWN_PLATFORM"
	CodeUnknownCheckType   = "UNKNOWN_CHECK_TYPE"
	CodeMissingField       = "MISSING_REQUIRED_FIELD"
	CodeInvalidField       = "INVALID_FIELD_VALUE"
	CodeProfileInvalid     = "PROFILE_INVALID"
	CodeDuplicateCheckName = "DUPLICATE_CHECK_NAME"
	CodeUnknownPreset      = "UNKNOWN_PRESET"
)

// guestPlatforms is the closed platforms[] vocabulary — mirrors the
// inline switch in validateProfile; keep both in sync (the drift test
// compares them).
var guestPlatforms = map[string]bool{
	"linux": true, "windows": true, "macos": true, "freebsd": true,
	"openbsd": true, "netbsd": true, "dragonflybsd": true,
	"routeros": true, "illumos": true, "haiku": true,
}

// silentCheckTypes emit no stdout on POSIX/Windows — they are rc-only
// probes, so `expect` (an output-substring match) can never satisfy
// them there. RouterOS compiles the same types to :put-emitting
// commands, so a routeros-only platforms[] gate keeps expect usable.
var silentCheckTypes = map[string]bool{
	"service": true, "file": true, "port": true, "http": true,
	"binary": true, "mount": true, "listener": true, "dns": true,
	"process": true,
	// sysctl emits the key's value — expect can match, so it is NOT
	// silent (keep aligned with validateProfile's inline switch).
}

// checkTypeRequiresField maps typed checks to the param they cannot
// run without — mirrors the per-type switch in validateProfile.
var checkTypeRequiresField = map[string]struct {
	field, param string
}{
	"service":  {"service", "service="},
	"file":     {"path", "path="},
	"port":     {"port", "port= 1-65535"},
	"listener": {"port", "port= 1-65535"},
	"http":     {"url_or_port", "url= or port="},
	"package":  {"package", "package="},
	"process":  {"process", "process="},
	"binary":   {"bin", "bin="},
	"mount":    {"path", "path="},
	"sysctl":   {"path", "path="},
	"dns":      {"host", "host="},
	"version":  {"bin_expect", "bin= and expect=<version>"},
	"tcp":      {"port", "port= 0-65535"},
	"derive":   {"derive", "derive= archetype"},
}

// expectForbidden reports whether `expect` can never match for this
// check — the single source for the rule validateProfile enforces
// fail-fast and the coded validator reports. A silent type gated to
// anything but routeros-only emits no output on POSIX/Windows, so the
// substring can never match; RouterOS compiles those types to
// :put-emitting commands where expect stays meaningful.
func expectForbidden(v VerifyCheck) bool {
	if v.Expect == "" || !silentCheckTypes[v.Type] {
		return false
	}
	if len(v.Platforms) == 0 {
		return true
	}
	for _, pl := range v.Platforms {
		if pl != "routeros" {
			return true
		}
	}
	return false
}

// ValidateCheckCompatibility returns the coded issues a single
// [[verify]] entry violates — the same rules validateProfile enforces,
// exposed per-check so the GUI can predict engine rejection before
// writing the profile. index is the check's position in [[verify]]
// (used for issue paths only).
func ValidateCheckCompatibility(v VerifyCheck, index int) []ValidationIssue {
	var issues []ValidationIssue
	path := func(field string) string {
		return fmt.Sprintf("/verify/%d/%s", index, field)
	}

	// platforms[] vocabulary — closed enum.
	for _, pl := range v.Platforms {
		if !guestPlatforms[pl] {
			issues = append(issues, ValidationIssue{
				Code: CodeUnknownPlatform, Severity: "error",
				Field:   path("platforms"),
				Message: fmt.Sprintf("unknown platform %q", pl),
				Parameters: map[string]any{
					"platform": pl, "index": index,
				},
			})
		}
	}

	// expect on a silent type can never match — see expectForbidden.
	if expectForbidden(v) {
		issues = append(issues, ValidationIssue{
			Code: CodeExpectSilentCheck, Severity: "error",
			Field: path("expect"),
			Message: fmt.Sprintf(
				"type %s emits no output on POSIX/Windows — expect %q can never match",
				v.Type, v.Expect),
			Parameters: map[string]any{
				"type": v.Type, "expect": v.Expect, "index": index,
			},
		})
	}

	// severity vocabulary.
	switch v.Severity {
	case "", "required", "warning", "info":
	default:
		issues = append(issues, ValidationIssue{
			Code: CodeInvalidField, Severity: "error",
			Field:   path("severity"),
			Message: fmt.Sprintf("severity %q is not required|warning|info", v.Severity),
			Parameters: map[string]any{
				"severity": v.Severity, "index": index,
			},
		})
	}

	// negative bounds.
	if v.TimeoutSec < 0 {
		issues = append(issues, ValidationIssue{
			Code: CodeInvalidField, Severity: "error",
			Field:   path("timeout_sec"),
			Message: fmt.Sprintf("timeout_sec %d is negative", v.TimeoutSec),
			Parameters: map[string]any{
				"timeoutSec": v.TimeoutSec, "index": index,
			},
		})
	}
	if v.Retries < 0 {
		issues = append(issues, ValidationIssue{
			Code: CodeInvalidField, Severity: "error",
			Field:   path("retries"),
			Message: fmt.Sprintf("retries %d is negative", v.Retries),
			Parameters: map[string]any{
				"retries": v.Retries, "index": index,
			},
		})
	}

	// unknown type — the engine's closed enum (command|manual|metric|
	// service|file|port|http|package|process|tcp|binary|mount|sysctl|
	// listener|dns|version|log|derive|chain|group|qmp|qmp-probe|proc|
	// snapshot|manifest|preset).
	knownTypes := map[string]bool{
		"": true, "command": true, "manual": true, "metric": true,
		"service": true, "file": true, "port": true, "http": true,
		"package": true, "process": true, "tcp": true, "binary": true,
		"mount": true, "sysctl": true, "listener": true, "dns": true,
		"version": true, "log": true, "derive": true, "chain": true,
		"group": true, "qmp": true, "qmp-probe": true, "proc": true,
		"snapshot": true, "manifest": true, "preset": true,
	}
	if !knownTypes[v.Type] {
		issues = append(issues, ValidationIssue{
			Code: CodeUnknownCheckType, Severity: "error",
			Field:   path("type"),
			Message: fmt.Sprintf("unknown type %q", v.Type),
			Parameters: map[string]any{
				"type": v.Type, "index": index,
			},
		})
	}
	return issues
}

// firstCompatibilityIssue adapts the coded issues into validateProfile's
// fail-fast error contract — the message keeps the historical wording
// so CLI users see no regression.
func firstCompatibilityIssue(v VerifyCheck, index int) error {
	for _, iss := range ValidateCheckCompatibility(v, index) {
		switch iss.Code {
		case CodeExpectSilentCheck:
			return fmt.Errorf("verify[%d] (%s) type %s emits no "+
				"output on POSIX/Windows — expect %q can never "+
				"match (gate platforms to routeros, which emits "+
				"verdicts, or drop expect)",
				index, v.Name, v.Type, v.Expect)
		case CodeUnknownPlatform:
			return fmt.Errorf("verify[%d] (%s) unknown platform — "+
				"linux|windows|macos|freebsd|openbsd|netbsd|"+
				"dragonflybsd|routeros|illumos|haiku",
				index, v.Name)
		case CodeInvalidField:
			return fmt.Errorf("verify[%d] (%s) %s", index, v.Name, iss.Message)
		}
	}
	return nil
}
