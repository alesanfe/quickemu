package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// probes.go: qedev probe/check-catalog/sbom/bench/release-notes
// subcommands (the former scripts absorbed into the runner).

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
