// covreport_test.go — BL-0002/BL-0003: coverprofile parsing, gate
// manifest loading, test-util exclusion and the --gate decision path.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCoverProfile(t *testing.T) {
	prof := "mode: atomic\n" +
		"github.com/x/mod/main.go:10.2,12.1 2 1\n" +
		"github.com/x/mod/main.go:20.2,22.1 3 0\n" +
		"github.com/x/mod/sub/helper.go:5.2,5.9 1 4\n" +
		"github.com/x/mod/qetest/qetest.go:9.2,9.9 1 0\n"
	f := filepath.Join(t.TempDir(), "m.out")
	if err := os.WriteFile(f, []byte(prof), 0o600); err != nil {
		t.Fatal(err)
	}
	pkgs, err := parseCoverProfile(f)
	if err != nil {
		t.Fatal(err)
	}
	main := pkgs["github.com/x/mod/"]
	if main == nil || main.Stmts != 5 || main.Covered != 2 {
		t.Fatalf("main pkg = %+v", main)
	}
	if main.Pct != "40.0" {
		t.Fatalf("pct %q", main.Pct)
	}
	sub := pkgs["github.com/x/mod/sub/"]
	if sub == nil || sub.Covered != 1 || sub.Stmts != 1 {
		t.Fatalf("sub pkg = %+v", sub)
	}
	qe := pkgs["github.com/x/mod/qetest/"]
	if qe == nil || !qe.TestUtil {
		t.Fatalf("qetest not flagged test-util: %+v", qe)
	}
}

func TestIsTestUtilPkg(t *testing.T) {
	for _, p := range []string{
		"github.com/x/qelib/qetest/", "a/b/qgatest/", "a/b/fakebin/",
		"a/b/foo_testutil/", "a/b/foo_testkit/",
	} {
		if !isTestUtilPkg(p) {
			t.Fatalf("%s should be test-util", p)
		}
	}
	for _, p := range []string{
		"github.com/x/mod/", "a/b/latest/", "a/b/protest/",
	} {
		if isTestUtilPkg(p) {
			t.Fatalf("%s wrongly flagged test-util", p)
		}
	}
}

func TestLoadGates(t *testing.T) {
	dir := t.TempDir()
	// Missing file → nil gates, no error.
	g, err := loadGates(dir)
	if err != nil || g != nil {
		t.Fatalf("missing gates: %v %v", g, err)
	}
	// Write a manifest under <root>/tools/coverage-gates.txt.
	if err := os.MkdirAll(filepath.Join(dir, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	good := "# comment\nmod-a 80\nmod-b\t75.5\n"
	if err := os.WriteFile(filepath.Join(dir, "tools", "coverage-gates.txt"),
		[]byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	g, err = loadGates(dir)
	if err != nil {
		t.Fatal(err)
	}
	if g["mod-a"] != 80 || g["mod-b"] != 75.5 || len(g) != 2 {
		t.Fatalf("gates %v", g)
	}
	// Malformed line → error.
	if err := os.WriteFile(filepath.Join(dir, "tools", "coverage-gates.txt"),
		[]byte("bad line here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = loadGates(dir); err == nil {
		t.Fatal("malformed gates accepted")
	}
}

// cmdCovreport --gate: a module below its threshold or with failing
// tests must exit 1; everything green exits 0 and writes the report.
func TestCmdCovreportGate(t *testing.T) {
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Skip("chdir")
	}
	defer os.Chdir(old)
	// Minimal repo shape: go.work + tools/<mod>/go.mod.
	if err := os.WriteFile(filepath.Join(dir, "go.work"),
		[]byte("go 1.25.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	modDir := filepath.Join(dir, "tools", "mymod")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"),
		[]byte("module example.com/mymod\n\ngo 1.25.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", "coverage-gates.txt"),
		[]byte("mymod 50\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// covRun seam: 60% covered, tests ok.
	oldRun := covRun
	covRun = func(d string) (*covModule, error) {
		return &covModule{
			Name: "mymod", Dir: d, Stmts: 100, Covered: 60, Pct: "60.0",
			TestsOK: true,
			Packages: []covPkg{
				{Name: "example.com/mymod/", Stmts: 100, Covered: 60, Pct: "60.0"},
			},
		}, nil
	}
	t.Cleanup(func() { covRun = oldRun })
	out := filepath.Join(dir, "report.md")
	if rc := cmdCovreport([]string{"--gate", "--out=" + out}); rc != 0 {
		t.Fatalf("gate rc=%d", rc)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "mymod") || !strings.Contains(string(b), "60.0") {
		t.Fatalf("report missing module data:\n%s", b)
	}
	// Below gate → rc 1.
	covRun = func(d string) (*covModule, error) {
		return &covModule{Name: "mymod", Dir: d, Stmts: 100, Covered: 40,
			Pct: "40.0", TestsOK: true}, nil
	}
	if rc := cmdCovreport([]string{"--gate", "--out=" + out}); rc != 1 {
		t.Fatalf("below-gate rc=%d", rc)
	}
	// Failing tests → rc 1 even with coverage above gate.
	covRun = func(d string) (*covModule, error) {
		return &covModule{Name: "mymod", Dir: d, Stmts: 100, Covered: 90,
			Pct: "90.0", TestsOK: false}, nil
	}
	if rc := cmdCovreport([]string{"--gate", "--out=" + out}); rc != 1 {
		t.Fatalf("test-fail rc=%d", rc)
	}
	// JSON output path.
	covRun = func(d string) (*covModule, error) {
		return &covModule{Name: "mymod", Dir: d, Stmts: 100, Covered: 60,
			Pct: "60.0", TestsOK: true}, nil
	}
	if rc := cmdCovreport([]string{"--json", "--out=" + filepath.Join(dir, "r.json")}); rc != 0 {
		t.Fatalf("json rc=%d", rc)
	}
	if _, err := os.Stat(filepath.Join(dir, "r.json")); err != nil {
		t.Fatal("json report not written")
	}
}

// TestModuleCoverageRetryEmptyProfile: a crashed `go test` (empty or
// missing coverprofile) is retried once; a real test failure with a
// populated profile is not.
func TestModuleCoverageRetryEmptyProfile(t *testing.T) {
	dir := t.TempDir()
	prof := ""
	calls := 0
	old := execCommand
	execCommand = func(name string, args ...string) *exec.Cmd {
		calls++
		for _, a := range args {
			if strings.HasPrefix(a, "-coverprofile=") {
				prof = strings.TrimPrefix(a, "-coverprofile=")
			}
		}
		cmd := exec.Command("sh", "-c", "exit 1")
		if calls == 2 {
			// Second attempt: write a real profile, still exit 1
			// (test failure) — the retry must not loop forever.
			cmd = exec.Command("sh", "-c",
				"printf 'mode: set\\ngithub.com/x/m/main.go:1.1,2.1 1 1\\n' > \"$1\"; exit 1",
				"sh", prof)
		}
		return cmd
	}
	t.Cleanup(func() { execCommand = old })

	m, err := moduleCoverage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("exec calls=%d want 2 (one retry)", calls)
	}
	if m.TestsOK {
		t.Fatal("TestsOK should be false")
	}
	if m.Stmts != 1 || m.Covered != 1 {
		t.Fatalf("profile %+v", m.Packages)
	}
}

// TestModuleCoverageNoRetryOnRealFailure: populated profile + failed
// tests → single attempt, failure reported as-is.
func TestModuleCoverageNoRetryOnRealFailure(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	old := execCommand
	execCommand = func(name string, args ...string) *exec.Cmd {
		calls++
		prof := ""
		for _, a := range args {
			if strings.HasPrefix(a, "-coverprofile=") {
				prof = strings.TrimPrefix(a, "-coverprofile=")
			}
		}
		return exec.Command("sh", "-c",
			"printf 'mode: set\\ngithub.com/x/m/main.go:1.1,2.1 1 1\\n' > \"$1\"; exit 1",
			"sh", prof)
	}
	t.Cleanup(func() { execCommand = old })

	m, err := moduleCoverage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("exec calls=%d want 1 (no retry on real failure)", calls)
	}
	if m.TestsOK || m.Stmts != 1 {
		t.Fatalf("m=%+v", m)
	}
}
