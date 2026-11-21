// covreport.go: BL-0002/BL-0003 — reproducible coverage baseline.
//
//	qedev covreport [--out FILE] [--gate] [--json]
//
// Runs `go test -count=1 -coverprofile` per module, aggregates the
// profile per package, and writes a Markdown report stamped with the
// commit SHA, timestamp and dirty flag so a stale report can never be
// mistaken for the current tree. With --gate it additionally compares
// each module against tools/coverage-gates.txt and exits 1 on any
// breach or test failure — that is the BL-0003 progressive gate.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// covPkg is one package's slice of a module coverage profile.
type covPkg struct {
	Name     string `json:"name"`
	Stmts    int    `json:"stmts"`
	Covered  int    `json:"covered"`
	Pct      string `json:"pct"`
	TestUtil bool   `json:"test_util,omitempty"`
}

// covModule is one tools/<name> module's rollup.
type covModule struct {
	Name     string   `json:"name"`
	Dir      string   `json:"dir"`
	Stmts    int      `json:"stmts"`
	Covered  int      `json:"covered"`
	Pct      string   `json:"pct"`
	Gate     string   `json:"gate,omitempty"`
	GateOK   bool     `json:"gate_ok"`
	TestsOK  bool     `json:"tests_ok"`
	Packages []covPkg `json:"packages"`
}

// isTestUtilPkg marks helper-only packages (qetest and friends) whose
// statements only execute inside OTHER modules' test binaries — inside
// their own module they legitimately read ~0% and would drag the gate.
func isTestUtilPkg(pkg string) bool {
	pkg = strings.TrimSuffix(pkg, "/")
	base := pkg[strings.LastIndex(pkg, "/")+1:]
	switch base {
	case "qetest", "qgatest", "fakebin": // shared test doubles/fixtures
		return true
	}
	return strings.HasSuffix(base, "testutil") || strings.HasSuffix(base, "testkit")
}

// parseCoverProfile folds a `go test -coverprofile` file into per
// package totals. Profile file paths are import paths, so the package
// is the directory portion.
func parseCoverProfile(path string) (map[string]*covPkg, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pkgs := map[string]*covPkg{}
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" || strings.HasPrefix(line, "mode:") {
			continue
		}
		loc, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		filePart, _, _ := strings.Cut(loc, ":")
		pkg := filePart[:strings.LastIndex(filePart, "/")+1]
		fields := strings.Fields(rest)
		if len(fields) != 2 {
			continue
		}
		stmts, err1 := strconv.Atoi(fields[0])
		cnt, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil {
			continue
		}
		p := pkgs[pkg]
		if p == nil {
			p = &covPkg{Name: pkg, TestUtil: isTestUtilPkg(pkg)}
			pkgs[pkg] = p
		}
		p.Stmts += stmts
		if cnt > 0 {
			p.Covered += stmts
		}
	}
	for _, p := range pkgs {
		if p.Stmts > 0 {
			p.Pct = fmt.Sprintf("%.1f", 100*float64(p.Covered)/float64(p.Stmts))
		}
	}
	return pkgs, nil
}

// covRun is the per-module coverage seam — tests substitute fakes so
// cmdCovreport never spawns a real `go test` sweep.
var covRun = moduleCoverage

// moduleCoverage runs the test suite with a fresh coverprofile and
// returns the module rollup (test-util packages excluded from the
// aggregate, still listed).
func moduleCoverage(dir string) (*covModule, error) {
	name := filepath.Base(dir)
	m := &covModule{Name: name, Dir: dir, TestsOK: true}
	tmp, err := os.MkdirTemp("", "qe-cov-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	prof := filepath.Join(tmp, name+".out")
	var out bytes.Buffer
	// A crashed test binary (os.Exit mid-test, signal kill) leaves a
	// missing or empty profile — indistinguishable from "no
	// statements" until parsed. Retry that signature once so a flake
	// doesn't read as a coverage collapse; populated-profile test
	// failures are real and are never retried.
	var pkgs map[string]*covPkg
	var perr error
	for attempt := 0; attempt < 2; attempt++ {
		out.Reset()
		cmd := execCommand(goTool(), "test", "-count=1",
			"-coverprofile="+prof, "./...")
		cmd.Dir = dir
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			m.TestsOK = false
		}
		pkgs, perr = parseCoverProfile(prof)
		if perr == nil && len(pkgs) > 0 {
			break
		}
		if m.TestsOK || attempt == 1 {
			break
		}
	}
	if perr != nil {
		return m, fmt.Errorf("%s: %w (test output tail: %s)",
			name, perr, tailString(out.String(), 400))
	}
	for _, p := range pkgs {
		cp := *p
		m.Packages = append(m.Packages, cp)
		if !p.TestUtil {
			m.Stmts += p.Stmts
			m.Covered += p.Covered
		}
	}
	sort.Slice(m.Packages, func(i, j int) bool { return m.Packages[i].Name < m.Packages[j].Name })
	if m.Stmts > 0 {
		m.Pct = fmt.Sprintf("%.1f", 100*float64(m.Covered)/float64(m.Stmts))
	}
	return m, nil
}

func tailString(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

// loadGates reads tools/coverage-gates.txt — "<module> <min-pct>"
// lines, # comments. Missing file = no gates (report still works).
func loadGates(r string) (map[string]float64, error) {
	b, err := os.ReadFile(filepath.Join(r, "tools", "coverage-gates.txt"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	gates := map[string]float64{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			return nil, fmt.Errorf("coverage-gates.txt: bad line %q", line)
		}
		v, err := strconv.ParseFloat(f[1], 64)
		if err != nil {
			return nil, fmt.Errorf("coverage-gates.txt: %q: %w", line, err)
		}
		gates[f[0]] = v
	}
	return gates, nil
}

func gitInfo(r string) (sha, dirty string) {
	sha = "unknown"
	if b, err := execCommand("git", "-C", r, "rev-parse", "--short", "HEAD").Output(); err == nil {
		sha = strings.TrimSpace(string(b))
	}
	if b, err := execCommand("git", "-C", r, "status", "--porcelain").Output(); err == nil &&
		strings.TrimSpace(string(b)) != "" {
		dirty = " (working tree dirty)"
	}
	return sha, dirty
}

func cmdCovreport(args []string) int {
	outPath := ""
	gate, asJSON := false, false
	for _, a := range args {
		switch {
		case a == "--gate":
			gate = true
		case a == "--json":
			asJSON = true
		case strings.HasPrefix(a, "--out="):
			outPath = strings.TrimPrefix(a, "--out=")
		default:
			fmt.Fprintf(os.Stderr, "qedev: covreport: unknown arg %q\n", a)
			return 2
		}
	}
	r := root()
	sha, dirty := gitInfo(r)
	gates, err := loadGates(r)
	if err != nil {
		fmt.Fprintln(os.Stderr, "qedev: covreport:", err)
		return 1
	}
	var mods []*covModule
	for _, d := range modules(r) {
		fmt.Printf("== coverage %s\n", filepath.Base(d))
		m, err := covRun(d)
		if err != nil {
			fmt.Fprintln(os.Stderr, "qedev: covreport:", err)
			return 1
		}
		mods = append(mods, m)
	}
	for _, m := range mods {
		pct, _ := strconv.ParseFloat(m.Pct, 64)
		if g, ok := gates[m.Name]; ok {
			m.Gate = fmt.Sprintf("%.1f", g)
			m.GateOK = pct >= g
		}
	}
	stamp := time.Now().UTC().Format("2006-01-02 15:04 UTC")
	if asJSON {
		doc := map[string]any{
			"commit": sha + dirty, "timestamp": stamp, "modules": mods,
		}
		b, _ := json.MarshalIndent(doc, "", "  ")
		fmt.Println(string(b))
		if outPath != "" {
			if err := os.WriteFile(outPath, b, 0o644); err != nil {
				fmt.Fprintln(os.Stderr, "qedev: covreport:", err)
				return 1
			}
		}
	} else {
		var b strings.Builder
		fmt.Fprintf(&b, "# Go coverage report\n\n")
		fmt.Fprintf(&b, "Generated by `qedev covreport` — do not edit by hand.\n\n")
		fmt.Fprintf(&b, "- Commit: `%s`%s\n- Timestamp: %s\n\n", sha, dirty, stamp)
		b.WriteString("| Module | Coverage | Gate | Tests |\n|---|---|---|---|\n")
		for _, m := range mods {
			g := "—"
			if m.Gate != "" {
				g = m.Gate
				if !m.GateOK {
					g += " FAIL"
				}
			}
			ts := "ok"
			if !m.TestsOK {
				ts = "FAIL"
			}
			fmt.Fprintf(&b, "| %s | %s%% (%d/%d) | %s | %s |\n",
				m.Name, m.Pct, m.Covered, m.Stmts, g, ts)
		}
		b.WriteString("\nTest-helper packages (`qetest` & friends) are listed per\n" +
			"module but excluded from the module aggregate — they only run\n" +
			"inside other modules' test binaries.\n\n")
		for _, m := range mods {
			fmt.Fprintf(&b, "## %s — %s%%\n\n", m.Name, m.Pct)
			for _, p := range m.Packages {
				mark := ""
				if p.TestUtil {
					mark = " (test util)"
				}
				fmt.Fprintf(&b, "- `%s` %s%% (%d/%d)%s\n",
					p.Name, p.Pct, p.Covered, p.Stmts, mark)
			}
			b.WriteString("\n")
		}
		if outPath == "" {
			outPath = filepath.Join(r, "docs", "quality", "coverage-report.md")
		}
		if err := os.WriteFile(outPath, []byte(b.String()), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "qedev: covreport:", err)
			return 1
		}
		fmt.Printf("wrote %s\n", outPath)
	}
	if gate {
		rc := 0
		for _, m := range mods {
			if !m.TestsOK {
				fmt.Fprintf(os.Stderr, "GATE FAIL %s: tests failed\n", m.Name)
				rc = 1
			}
			if m.Gate != "" && !m.GateOK {
				fmt.Fprintf(os.Stderr, "GATE FAIL %s: %s%% < %s%%\n",
					m.Name, m.Pct, m.Gate)
				rc = 1
			}
		}
		if rc == 0 {
			fmt.Println("coverage gate: PASS")
		}
		return rc
	}
	return 0
}
