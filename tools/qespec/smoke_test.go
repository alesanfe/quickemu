package qespec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// ---- spec/smoke/smoke_spec.sh ----
//
// The smoke contract is centralized here (QEM-010): every shipped
// product answers its canonical probes. Adding a tool is one row —
// the suite cannot silently skip a binary the manifest ships.

// smokeProbe is one canonical invocation: args run against the fresh
// test build, want (when non-empty) must appear in the declared
// stream, and the exit code must match the contract — success for
// flag-parsing tools, deliberate failure for usage dispatchers.
type smokeProbe struct {
	args    []string
	want    string // substring required; "" = non-empty output suffices
	wantErr bool   // want lives on stderr instead of stdout
	failOK  bool   // non-zero exit IS the contract (usage dispatchers)
	rc      int    // exact exit code when >= 0; -1 = legacy failOK/0 rule
}

// smokeContract is the per-binary probe set. `usage` tools
// (quickemu-vm, quickemu-net) answer every flag with their usage
// line — their contract IS the usage text.
var smokeContracts = []struct {
	name   string
	probes []smokeProbe
}{
	{"quickemu", []smokeProbe{
		{args: []string{"--version"}},
		{args: []string{"--capabilities"}, want: `"schemaVersion"`},
		{args: []string{"--help"}, want: "--vm"},
		{args: []string{"--qe-bogus-flag-xyz"}, want: "not a supported parameter", rc: 1},
	}},
	{"quickemu-env", []smokeProbe{
		{args: []string{"--version"}},
		{args: []string{"--help"}},
		{args: []string{"--qe-bogus-flag-xyz"}, want: "unknown command", wantErr: true, rc: 2},
	}},
	{"quickemu-net", []smokeProbe{
		// Subcommand dispatcher: unknown flags are a usage error
		// (EX_USAGE=64) with the usage text on stderr.
		{args: []string{"--help"}, want: "usage:", wantErr: true, failOK: true, rc: -1},
		{args: []string{"--qe-bogus-flag-xyz"}, want: "usage:", wantErr: true, rc: 64},
	}},
	{"quickemu-vm", []smokeProbe{
		{args: []string{"--help"}, want: "usage:", wantErr: true, failOK: true, rc: -1},
		{args: []string{"--qe-bogus-flag-xyz"}, want: "usage:", wantErr: true, rc: 2},
	}},
	{"quickget", []smokeProbe{
		{args: []string{"--version"}},
		{args: []string{"--help"}},
		{args: []string{"--qe-bogus-flag-xyz"}, want: "Not supported argument", rc: 1},
	}},
	{"quickgetc", []smokeProbe{
		{args: []string{"--version"}},
		{args: []string{"--help"}},
		{args: []string{"--qe-bogus-flag-xyz"}, want: "Not supported argument", rc: 1},
	}},
	{"quickprovision", []smokeProbe{
		{args: []string{"--version"}},
		{args: []string{"--help"}},
		{args: []string{"--qe-bogus-flag-xyz"}, want: "unknown command",
			wantErr: true, rc: 2},
	}},
	{"quickreport", []smokeProbe{
		{args: []string{"--version"}, want: "Quickemu"},
		{args: []string{"--help"}, want: "usage:", wantErr: true},
		// Unknown args must fail — a typo'd flag silently running a
		// full host report was a real contract gap (fixed with this).
		{args: []string{"--qe-bogus-flag-xyz"}, want: "unsupported argument",
			wantErr: true, rc: 2},
	}},
}

// TestSmokeContract probes every shipped binary: the host-native
// executable magic first (ELF on linux, Mach-O on darwin — the suite
// is primarily linux-oriented, but this probe is portable), then
// each canonical flag must exit 0, print something, and contain the
// expected marker when one is declared.
func TestSmokeContract(t *testing.T) {
	// Mach-O magics: 0xfeedface (32-bit), 0xfeedfacf (64-bit) and
	// the fat-binary 0xcafebabe — all big-endian, unlike ELF's
	// byte-order-independent \x7fELF header.
	wantMagic := [][]byte{{'\x7f', 'E', 'L', 'F'}}
	if runtime.GOOS == "darwin" {
		wantMagic = [][]byte{
			{0xfe, 0xed, 0xfa, 0xce}, {0xfe, 0xed, 0xfa, 0xcf},
			{0xca, 0xfe, 0xba, 0xbe}, {0xcf, 0xfa, 0xed, 0xfe},
		}
	}
	for _, c := range smokeContracts {
		bin := Bin(t, c.name)
		b, err := os.ReadFile(bin)
		if err != nil {
			t.Fatal(err)
		}
		magicOK := false
		for _, m := range wantMagic {
			if len(b) >= 4 && string(b[:4]) == string(m) {
				magicOK = true
				break
			}
		}
		if !magicOK {
			t.Errorf("%s is not a compiled binary", c.name)
			continue
		}
		for _, p := range c.probes {
			r := Run(t, c.name, nil, p.args...)
			label := c.name + " " + strings.Join(p.args, " ")
			// rc >= 0 pins the exact exit code (QE-010); failOK keeps
			// the legacy "any non-zero" contract for usage dispatchers.
			if p.rc >= 0 {
				if r.Code != p.rc {
					t.Errorf("%s: exit %d, want %d\nstdout: %.200s\nstderr: %.200s",
						label, r.Code, p.rc, r.Stdout, r.Stderr)
					continue
				}
			} else if p.failOK {
				if r.OK() {
					t.Errorf("%s: expected usage-error exit, got 0", label)
					continue
				}
			} else if r.Failed() {
				t.Errorf("%s: exit %d\nstderr: %.300s", label, r.Code, r.Stderr)
				continue
			}
			stream := r.Stdout
			if p.wantErr {
				stream = r.Stderr
			}
			if strings.TrimSpace(stream) == "" && !p.failOK {
				t.Errorf("%s: empty output", label)
				continue
			}
			if p.want != "" && !strings.Contains(stream, p.want) {
				t.Errorf("%s: %s missing %q\ngot: %.300s", label,
					map[bool]string{true: "stderr", false: "stdout"}[p.wantErr],
					p.want, stream)
			}
		}
	}
}

// TestSmokeToolSources keeps the module invariant honest: every
// tools/ dir is an independent Go module (go.mod) with at least one
// non-test .go file — a dir that only holds tests or data is not a
// product and must not ship silently.
func TestSmokeToolSources(t *testing.T) {
	ents, err := os.ReadDir(filepath.Join(Root(), "tools"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		d := filepath.Join(Root(), "tools", e.Name())
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err != nil {
			t.Errorf("tools/%s has no go.mod — not a module", e.Name())
			continue
		}
		found := false
		fs, _ := os.ReadDir(d)
		for _, f := range fs {
			if filepath.Ext(f.Name()) == ".go" && !strings.HasSuffix(f.Name(), "_test.go") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("tools/%s has no non-test .go files", e.Name())
		}
	}
}

// TestCatalogJSON replaces tools/check-catalog: --list-json must emit
// a non-empty JSON array.
func TestCatalogJSON(t *testing.T) {
	out := Run(t, "quickget", nil, "--list-json").Stdout
	var entries []any
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		t.Fatalf("--list-json emitted invalid JSON: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("--list-json emitted an empty catalog")
	}
}
