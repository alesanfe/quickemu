// Command qedev is the repository task runner. It replaces the former
// tools/*.sh scripts with a single Go binary:
//
//	qedev build                  build entrypoints into bin/ and tool binaries in-place
//	qedev check                  vet + test (-race when gcc exists) + build, all modules
//	qedev test                   go test -race -cover per module
//	qedev specs                  run the Go spec suite (tools/qespec)
//	qedev quality [--full]       single root gate: gofmt + check [+ specs] + coverage summary
//	qedev metrics chaoss         CHAOSS snapshot from git history
//	qedev metrics record [k=v..] append a record to docs/quality/history.jsonl
//	qedev metrics structure      structural counts: LOC, tests, execs, deps
//	qedev metrics trend          report trends; exits 1 on regression
//	qedev probe                  nightly quickget --check against upstream sources
//	qedev check-catalog          validate bin/quickget --list-json emits valid JSON
//	qedev sbom <version>         emit a CycloneDX 1.5 SBOM of shipped binaries
//	qedev bench                  hyperfine startup benchmarks (on-demand)
//
// Run it via `go run ./tools/dev <cmd>` or the compiled binary.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// loadManifest reads tools/entries — the single shipping manifest
// shared with debian/rules and the release workflow: "<module> <name>"
// ships a bin/<name> copy, "<module> -" never ships.
func loadManifest(r string) (entries map[string]string, noBin map[string]bool, err error) {
	entries = map[string]string{}
	noBin = map[string]bool{}
	f, err := os.Open(filepath.Join(r, "tools", "entries"))
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if fields[1] == "-" {
			noBin[fields[0]] = true
		} else {
			entries[fields[0]] = fields[1]
		}
	}
	return entries, noBin, sc.Err()
}

// execCommand is the subprocess seam — tests substitute fake
// quickget/git/go executables via PATH or stub commands.
var execCommand = exec.Command

// runFn/isMainFn are in-process seams layered over execCommand: the
// per-module sweeps spawn one child per module×phase, which under
// -race costs minutes of binary load — tests stub these to record
// calls with zero subprocesses.
var (
	runFn    = run
	isMainFn = isMain
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: qedev build|check|test|specs|metrics ...")
		os.Exit(2)
	}
	var rc int
	switch os.Args[1] {
	case "build":
		rc = cmdBuild()
	case "check":
		rc = cmdCheck()
	case "test":
		rc = cmdTest()
	case "specs":
		rc = cmdSpecs()
	case "quality":
		rc = cmdQuality(os.Args[2:])
	case "metrics":
		rc = cmdMetrics(os.Args[2:])
	case "probe":
		rc = cmdProbe()
	case "check-catalog":
		rc = cmdCheckCatalog()
	case "sbom":
		rc = cmdSbom(os.Args[2:])
	case "bench":
		rc = cmdBench()
	case "release-notes":
		rc = cmdReleaseNotes()
	default:
		fmt.Fprintf(os.Stderr, "qedev: unknown command %q\n", os.Args[1])
		rc = 2
	}
	os.Exit(rc)
}

// root walks up from CWD to the directory holding go.work (repo root).
func root() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for {
		if st, err := os.Stat(filepath.Join(dir, "go.work")); err == nil && !st.IsDir() {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			wd, _ := os.Getwd()
			return wd
		}
		dir = up
	}
}

// goTool resolves the go binary, falling back to common install paths.
func goTool() string {
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, p := range []string{
		filepath.Join(home, "go", "bin", "go"),
		"/usr/local/go/bin/go",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "go"
}

// modules lists dirs under tools/ containing a go.mod.
func isELF(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 4)
	n, _ := f.Read(head)
	return n >= 4 && string(head[:4]) == "\x7fELF"
}

func modules(r string) []string {
	ents, err := os.ReadDir(filepath.Join(r, "tools"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		d := filepath.Join(r, "tools", e.Name())
		if st, err := os.Stat(filepath.Join(d, "go.mod")); err == nil && !st.IsDir() {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// isMain reports whether the module's root package is a main package.
func isMain(dir string) bool {
	cmd := execCommand(goTool(), "list", "-f", "{{.Name}}", ".")
	cmd.Dir = dir
	b, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(b)) == "main"
}

func run(dir, name string, env []string, args ...string) error {
	cmd := execCommand(name, args...)
	cmd.Dir = dir
	if len(env) > 0 {
		if cmd.Env == nil {
			cmd.Env = os.Environ() // seam may have pre-set Env — keep it
		}
		cmd.Env = append(cmd.Env, env...)
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func cmdBuild() int {
	r := root()
	entries, noBin, err := loadManifest(r)
	if err != nil {
		fmt.Fprintf(os.Stderr, "qedev: read tools/entries: %v\n", err)
		return 1
	}
	rc := 0
	for _, d := range modules(r) {
		name := filepath.Base(d)
		if !isMainFn(d) {
			continue
		}
		if noBin[name] {
			continue // dev/test helpers stay out of bin/ and tools in-place
		}
		// Entry modules build twice: the public bin/<entry> plus the
		// in-place tools/<name>/<name> binary that qelib.FindTool's
		// dev-tree resolution (and qespec's Bin) expects.
		outs := []string{name}
		if pub, ok := entries[name]; ok {
			outs = append([]string{filepath.Join(r, "bin", pub)}, outs...)
		}
		for _, out := range outs {
			if err := runFn(d, goTool(), nil, "build", "-o", out, "."); err != nil {
				fmt.Fprintf(os.Stderr, "FAIL %s\n", name)
				rc = 1
				continue
			}
			fmt.Printf("built %s -> %s\n", name, out)
		}
	}
	return rc
}

func cmdCheck() int {
	r := root()
	rc := 0
	gcc := ""
	if _, err := exec.LookPath("gcc"); err == nil {
		gcc = "-race"
	}
	for _, d := range modules(r) {
		name := filepath.Base(d)
		fmt.Printf("=== tools/%s\n", name)
		env := []string{"GOWORK=off"}
		if err := runFn(d, goTool(), env, "vet", "./..."); err != nil {
			rc = 1
			continue
		}
		test := []string{"test"}
		if gcc != "" {
			test = append(test, gcc)
		}
		test = append(test, "-coverprofile=coverage.out", "./...")
		if err := runFn(d, goTool(), env, test...); err != nil {
			rc = 1
			continue
		}
		tmp := filepath.Join(os.TempDir(), name)
		if isMainFn(d) {
			if err := runFn(d, goTool(), env, "build", "-o", tmp, "."); err != nil {
				rc = 1
				continue
			}
		}
		for _, extra := range []string{"govulncheck", "staticcheck"} {
			if p, err := exec.LookPath(extra); err == nil {
				if err := runFn(d, p, env, "./..."); err != nil {
					rc = 1
				}
			}
		}
	}
	return rc
}

func cmdTest() int {
	r := root()
	rc := 0
	for _, d := range modules(r) {
		name := filepath.Base(d)
		fmt.Printf("== %s\n", name)
		if err := runFn(d, goTool(), nil, "test", "-race", "-cover", "./..."); err != nil {
			rc = 1
		}
	}
	return rc
}

// cmdSpecs runs the Go spec suite; kept a separate command so CI/docs
// have a stable name for the former ShellSpec runner.
func cmdSpecs() int {
	r := root()
	d := filepath.Join(r, "tools", "qespec")
	if _, err := os.Stat(filepath.Join(d, "go.mod")); err != nil {
		fmt.Fprintln(os.Stderr, "qedev: tools/qespec not found")
		return 1
	}
	return errRc(runFn(d, goTool(), nil, "test", "-timeout", "15m", "-v", "./..."))
}

// cmdQuality is the single root gate a developer (and CI) runs:
// gofmt check -> per-module vet/test(-race)/build [+ qespec in --full]
// -> coverage summary. Fast mode skips the QEMU-backed suite so a
// pre-commit run stays under a minute.
func cmdQuality(args []string) int {
	full := slices.Contains(args, "--full")
	r := root()
	rc := 0
	fmt.Println("== gofmt")
	out, err := execCommand("gofmt", "-l", filepath.Join(r, "tools")).Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gofmt failed:", err)
		rc = 1
	} else if strings.TrimSpace(string(out)) != "" {
		fmt.Fprintf(os.Stderr, "unformatted files:\n%s\n", out)
		rc = 1
	}
	fmt.Println("== check (vet + test + build per module)")
	if cmdCheck() != 0 {
		rc = 1
	}
	if full {
		fmt.Println("== specs (qespec)")
		if cmdSpecs() != 0 {
			rc = 1
		}
	} else {
		fmt.Println("== specs skipped (fast mode; --full runs qespec)")
	}
	fmt.Println("== coverage")
	for _, d := range modules(r) {
		cmd := execCommand(goTool(), "test", "-cover", "./...")
		cmd.Dir = d
		b, _ := cmd.Output()
		for _, l := range strings.Split(string(b), "\n") {
			// Match only go's own "coverage: N% of statements" summary —
			// test stdout may print lines containing the substring too.
			if i := strings.Index(l, "coverage: "); i >= 0 &&
				strings.HasSuffix(strings.TrimSpace(l), "of statements") {
				fmt.Printf("%-26s %s\n", filepath.Base(d), strings.TrimSpace(l[i:]))
			}
		}
	}
	if rc == 0 {
		fmt.Println("quality: PASS")
	} else {
		fmt.Fprintln(os.Stderr, "quality: FAIL")
	}
	return rc
}

func errRc(err error) int {
	if err != nil {
		return 1
	}
	return 0
}

// ---- probes / sbom / bench (former probes/, scripts/, tools/ scripts) ----

// probeOSes mirrors probes/check-sources.sh: live upstream checks for
// OSes whose download sources churn most. Nightly CI, not PR-blocking.
var probeOSes = []string{
	"blackarch", "blissos", "kaos", "midnightbsd", "nobara",
	"openmandriva", "openmediavault", "opnsense", "q4os",
	"systemrescue", "truenas-scale", "vyos",
}

func cmdProbe() int {
	r := root()
	fail := 0
	for _, name := range probeOSes {
		cmd := execCommand(filepath.Join(r, "bin", "quickget"), "--check", name)
		if err := cmd.Run(); err != nil {
			fmt.Printf("FAIL %s\n", name)
			fail = 1
		}
	}
	return fail
}

// cmdCheckCatalog replaces tools/check-catalog: --list-json must emit
// a non-empty JSON array (no python3 needed anymore).
func cmdCheckCatalog() int {
	r := root()
	out, err := execCommand(filepath.Join(r, "bin", "quickget"), "--list-json").Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, "check-catalog: quickget --list-json failed")
		return 1
	}
	var entries []any
	if err := json.Unmarshal(out, &entries); err != nil {
		fmt.Fprintf(os.Stderr, "check-catalog: invalid JSON: %v\n", err)
		return 1
	}
	if len(entries) == 0 {
		fmt.Fprintln(os.Stderr, "check-catalog: empty catalog")
		return 1
	}
	fmt.Printf("%d catalog entries OK\n", len(entries))
	return 0
}

// cmdSbom replaces scripts/gen-sbom.sh: CycloneDX 1.5 over the shipped
// binaries (bin/ entries + in-place tool binaries).
func cmdSbom(args []string) int {
	r := root()
	ver := "unknown"
	if len(args) > 0 {
		ver = args[0]
	}
	var files []string
	add := func(dir string) {
		ents, _ := os.ReadDir(filepath.Join(r, dir))
		for _, e := range ents {
			if e.IsDir() {
				continue
			}
			if strings.HasSuffix(e.Name(), ".md") || strings.HasSuffix(e.Name(), ".out") {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if isELF(filepath.Join(r, p)) {
				files = append(files, filepath.ToSlash(p))
			}
		}
	}
	add("bin")
	for _, d := range modules(r) {
		name := filepath.Base(d)
		p := filepath.Join("tools", name, name)
		if isELF(filepath.Join(r, p)) {
			files = append(files, filepath.ToSlash(p))
		}
	}
	slices.Sort(files)
	type comp struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	comps := make([]comp, 0, len(files))
	for _, f := range files {
		comps = append(comps, comp{"file", f})
	}
	bom := map[string]any{
		"bomFormat": "CycloneDX", "specVersion": "1.5", "version": 1,
		"metadata": map[string]any{
			"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
			"tools":     map[string]string{"vendor": "quickemu", "name": "qedev sbom"},
			"component": map[string]string{"type": "application", "name": "quickemu", "version": ver},
		},
		"components": comps,
	}
	b, _ := json.MarshalIndent(bom, "", "  ")
	fmt.Println(string(b))
	return 0
}

// cmdBench replaces tools/benchmark: hyperfine startup benchmarks.
func cmdBench() int {
	r := root()
	hf, err := exec.LookPath("hyperfine")
	if err != nil {
		fmt.Fprintln(os.Stderr, "hyperfine not installed")
		return 1
	}
	q := filepath.Join(r, "bin", "quickemu")
	return errRc(runFn(r, hf, nil,
		q+" --capabilities",
		q+" --list-vms --format json",
		q+" --help",
		"--warmup", "3", "--export-json", "benchmark.json"))
}

// cmdReleaseNotes replaces tools/release-notes: commits since the last tag.
func cmdReleaseNotes() int {
	r := root()
	base := git("describe", "--tags", "--abbrev=0")
	if base == "" {
		base = git("rev-list", "--max-parents=0", "HEAD")
	}
	out := git("log", "--pretty=format:- %s", base+"..HEAD")
	if out != "" {
		fmt.Println(out)
	}
	_ = r
	return 0
}

// ---- metrics ----

func cmdMetrics(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: qedev metrics chaoss|record|trend|structure [k=v...]")
		return 2
	}
	switch args[0] {
	case "chaoss":
		return metricChaoss()
	case "record":
		return metricRecord(args[1:])
	case "trend":
		return metricTrend()
	case "structure":
		return metricStructure()
	}
	return 2
}
