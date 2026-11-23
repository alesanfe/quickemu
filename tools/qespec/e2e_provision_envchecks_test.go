package qespec

// e2e_provision_envchecks_test.go — the runner_envchecks.go
// osFamily table must cover every OS the matrix provisions, so a
// missing pkg-manager check is always a deliberate "none" entry,
// never an omission. Same source-parsing precedent as
// live-clone-layouts (the table cannot silently drift from the
// matrix it claims to cover).

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func osFamilyTable(t *testing.T) map[string]bool {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "quickprovision",
		"envchecks_family.go"))
	if err != nil {
		t.Fatalf("read runner_envchecks.go: %v", err)
	}
	re := regexp.MustCompile(`"([a-z0-9][a-z0-9+-]*)":\s*"(apt|dnf|zypper|pacman|apk|xbps|emerge|nix|guix|eopkg|aptrpm|urpmi|slack|opkg|bsdpkg|openbsd|netbsd|ips|tazpkg|tce|petget|snap|ostree|haiku|moss|pisi|luet|crux|gobo|pakfire|windows|macos|routeros|none)"`)
	fam := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		fam[m[1]] = true
	}
	return fam
}

func TestEnvCheckFamilyCoversMatrix(t *testing.T) {
	fam := osFamilyTable(t)
	if len(fam) < 200 {
		t.Fatalf("osFamily table parsed %d entries — expected ~390", len(fam))
	}
	var missing []string
	for _, c := range provisionMatrix {
		if !fam[c.os] {
			missing = append(missing, c.os)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("matrix OSes absent from osFamily table (unclassified = accidental): %v", missing)
	}
}

// The family vocabulary itself is closed: an unknown family string
// would silently drop the pkg/repos probes for that OS.
func TestEnvCheckFamilyVocabClosed(t *testing.T) {
	fam := osFamilyTable(t)
	re := regexp.MustCompile(`"[a-z0-9][a-z0-9+-]*":\s*"([a-z]+)"`)
	src, err := os.ReadFile(filepath.Join("..", "quickprovision",
		"envchecks_family.go"))
	if err != nil {
		t.Fatalf("read runner_envchecks.go: %v", err)
	}
	known := map[string]bool{
		"apt": true, "dnf": true, "zypper": true, "pacman": true,
		"apk": true, "xbps": true, "emerge": true, "nix": true,
		"guix": true, "eopkg": true, "aptrpm": true, "urpmi": true,
		"slack": true, "opkg": true, "bsdpkg": true, "openbsd": true,
		"netbsd": true, "ips": true, "tazpkg": true, "tce": true,
		"petget": true, "snap": true, "ostree": true, "haiku": true,
		"moss": true, "pisi": true, "luet": true, "crux": true,
		"gobo": true, "pakfire": true, "windows": true, "macos": true,
		"routeros": true, "none": true,
	}
	// Values inside the osFamily block only — stop at the next var.
	body := string(src)
	start := 0
	if i := regexp.MustCompile(`var osFamily`).FindStringIndex(body); i != nil {
		start = i[1]
	}
	end := len(body)
	if i := regexp.MustCompile(`\nvar `).FindStringIndex(body[start:]); i != nil {
		end = start + i[0]
	}
	for _, m := range re.FindAllStringSubmatch(body[start:end], -1) {
		if !known[m[1]] {
			t.Fatalf("osFamily uses unregistered family %q", m[1])
		}
	}
	_ = fam
}

func validateEnvironmentEvidence(raw []byte, failAllow map[string]bool, naOK bool) error {
	var ev struct {
		Env *struct {
			Complete bool   `json:"complete"`
			Status   string `json:"status"`
			Planned  int    `json:"planned"`
			Total    int    `json:"total"`
			Pass     int    `json:"pass"`
			Fail     int    `json:"fail"`
			Skip     int    `json:"skip"`
			Checks   []struct {
				ID string `json:"id"`
				RC *int   `json:"rc"`
			} `json:"checks"`
		} `json:"envChecks"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return fmt.Errorf("invalid guest evidence: %w", err)
	}
	e := ev.Env
	// envNA guests legitimately produce no POSIX battery at all —
	// but only a missing or fully-unexecuted one is tolerated; a
	// partial battery on a declared channel is still suspect.
	if e == nil || e.Planned <= 0 {
		if naOK {
			return nil
		}
		return fmt.Errorf("missing or incomplete environment battery")
	}
	if !e.Complete {
		if naOK && e.Total == 0 {
			return nil
		}
		return fmt.Errorf("missing or incomplete environment battery")
	}
	if e.Pass <= 0 {
		return fmt.Errorf("environment verdict %q: pass=%d fail=%d skip=%d", e.Status, e.Pass, e.Fail, e.Skip)
	}
	if e.Total != e.Planned || len(e.Checks) != e.Total || e.Pass+e.Fail+e.Skip != e.Total || e.Skip < 0 {
		return fmt.Errorf("inconsistent environment counters")
	}
	seen := map[string]bool{}
	pass, skip := 0, 0
	var bad []string
	for _, c := range e.Checks {
		if c.ID == "" || seen[c.ID] || c.RC == nil {
			return fmt.Errorf("missing or duplicate check identity/result: %q", c.ID)
		}
		seen[c.ID] = true
		switch *c.RC {
		case 0:
			pass++
		case 77:
			skip++
		default:
			if !failAllow[c.ID] {
				bad = append(bad, fmt.Sprintf("%s(rc=%d)", c.ID, *c.RC))
			}
		}
	}
	// Name every unallowed failure, not just the first — an
	// empty-allowlist case otherwise prints only the counters and
	// the check ids die with the vm dir.
	if len(bad) > 0 {
		return fmt.Errorf("environment checks failed: %s", strings.Join(bad, ", "))
	}
	if pass != e.Pass || skip != e.Skip {
		return fmt.Errorf("environment counters disagree with results")
	}
	if e.Status != "passed" && len(failAllow) == 0 {
		return fmt.Errorf("environment verdict %q: pass=%d fail=%d skip=%d", e.Status, e.Pass, e.Fail, e.Skip)
	}
	return nil
}

func assertEnvironmentEvidence(t *testing.T, work string, failAllow []string, naOK bool) {
	t.Helper()
	allow := map[string]bool{}
	for _, id := range failAllow {
		allow[id] = true
	}
	found := false
	err := filepath.WalkDir(work, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "guest-evidence.json" {
			return nil
		}
		found = true
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := validateEnvironmentEvidence(b, allow, naOK); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		return nil
	})
	if err != nil || !found {
		t.Errorf("environment acceptance failed (evidence found=%t): %v", found, err)
	}
}

func TestEnvironmentEvidenceAcceptance(t *testing.T) {
	good := `{"envChecks":{"complete":true,"status":"passed","planned":2,"total":2,"pass":1,"fail":0,"skip":1,"checks":[{"id":"a","rc":0},{"id":"b","rc":77}]}}`
	if err := validateEnvironmentEvidence([]byte(good), nil, false); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`, `{"envChecks":{"pass":1}}`,
		`{"envChecks":{"complete":true,"status":"passed","planned":200,"total":1,"pass":1,"checks":[{"id":"a","rc":0}]}}`,
		`{"envChecks":{"complete":true,"status":"passed","planned":2,"total":2,"pass":2,"checks":[{"id":"a","rc":0},{"id":"a","rc":0}]}}`,
		`{"envChecks":{"complete":true,"status":"passed","planned":1,"total":1,"pass":1,"checks":[{"id":"a"}]}}`,
		`{"envChecks":{"complete":true,"status":"failed","planned":1,"total":1,"fail":1,"checks":[{"id":"a","rc":1}]}}`,
	} {
		if validateEnvironmentEvidence([]byte(raw), nil, false) == nil {
			t.Fatalf("false green for %s", raw)
		}
	}
	// Case-allowed gaps: the battery must still be complete and
	// consistent — the allowlist only forgives declared check ids,
	// never undeclared failures or counter lies.
	allowed := `{"envChecks":{"complete":true,"status":"failed","planned":2,"total":2,"pass":1,"fail":1,"checks":[{"id":"a","rc":0},{"id":"b","rc":1}]}}`
	if err := validateEnvironmentEvidence([]byte(allowed), map[string]bool{"b": true}, false); err != nil {
		t.Fatalf("allowlisted gap rejected: %v", err)
	}
	if err := validateEnvironmentEvidence([]byte(allowed), map[string]bool{"c": true}, false); err == nil {
		t.Fatal("undeclared failure slipped through the allowlist")
	}
	if err := validateEnvironmentEvidence([]byte(allowed), nil, false); err == nil {
		t.Fatal("failed battery accepted with no allowlist")
	}
	// envNA: a missing or fully-unexecuted battery is the declared
	// verdict for channel-less guests, but partial output stays a red.
	for _, raw := range []string{
		`{}`,
		`{"envChecks":{"complete":false,"status":"incomplete","planned":216,"total":0,"checks":[]}}`,
	} {
		if err := validateEnvironmentEvidence([]byte(raw), nil, true); err != nil {
			t.Fatalf("envNA battery rejected: %v", err)
		}
	}
	partial := `{"envChecks":{"complete":false,"status":"incomplete","planned":216,"total":3,"checks":[{"id":"a","rc":0},{"id":"b","rc":77},{"id":"c","rc":1}]}}`
	if err := validateEnvironmentEvidence([]byte(partial), nil, true); err == nil {
		t.Fatal("envNA forgave a partial battery")
	}
	if err := validateEnvironmentEvidence([]byte(`{}`), nil, false); err == nil {
		t.Fatal("missing battery accepted without envNA")
	}
}
