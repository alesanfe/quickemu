package qespec

// e2e_provision_liveclone_test.go — D-002: live-clone-layouts.json is
// a contract: every live-clone matrix case carries an expected
// boot-file family drawn from the same closed set liveBootCands
// defines in provider_serial_liveclone.go. A case missing from the
// table, or a family the provider does not know, fails here — before
// an ISO is ever downloaded.

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"
)

func TestLiveCloneLayoutTable(t *testing.T) {
	var doc struct {
		Families map[string]string `json:"families"`
		Cases    map[string]struct {
			OS     string `json:"os"`
			Layout string `json:"layout"`
		} `json:"cases"`
	}
	b, err := os.ReadFile("testdata/live-clone-layouts.json")
	if err != nil {
		t.Fatalf("live-clone-layouts.json: %v — regenerate with prov-e2e/gen-liveclone-layouts.py", err)
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("malformed: %v", err)
	}

	// The table's family vocabulary must equal the provider's —
	// parse liveBootCands family names out of the provider source so
	// the contract cannot drift.
	src, err := os.ReadFile("../quickprovision/provider_serial_liveclone.go")
	if err != nil {
		t.Fatalf("provider source: %v", err)
	}
	famRe := regexp.MustCompile(`\{"(archiso|debianlive|casper|modular|generic)", \[\]\[\]string`)
	codeFams := map[string]bool{}
	for _, m := range famRe.FindAllStringSubmatch(string(src), -1) {
		codeFams[m[1]] = true
	}
	for fam := range doc.Families {
		if !codeFams[fam] {
			t.Errorf("table family %q not present in provider liveBootCands", fam)
		}
	}
	for fam := range codeFams {
		if _, ok := doc.Families[fam]; !ok {
			t.Errorf("provider family %q missing from layout table", fam)
		}
	}

	// Every live-clone case in the matrix is present in the table,
	// with a layout from the closed set, and the table names the
	// same OS.
	liveCases := 0
	for _, c := range provisionMatrix {
		if c.wantProvide != "live-clone" {
			continue
		}
		liveCases++
		row, ok := doc.Cases[c.name]
		if !ok {
			t.Errorf("live-clone case %q missing from layout table", c.name)
			continue
		}
		if row.OS != c.os {
			t.Errorf("%s: table os %q != matrix %q", c.name, row.OS, c.os)
		}
		if !codeFams[row.Layout] {
			t.Errorf("%s: layout %q outside liveBootCands vocabulary", c.name, row.Layout)
		}
	}
	// And no phantom rows: every table entry is a real matrix case.
	for name := range doc.Cases {
		found := false
		for _, c := range provisionMatrix {
			if c.name == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("layout table entry %q has no matrix case", name)
		}
	}
	t.Logf("live-clone cases covered: %d", liveCases)
}
