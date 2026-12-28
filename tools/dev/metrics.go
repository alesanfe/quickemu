// tools/dev/metrics.go: metrics record/trend/chaoss/structure + helpers (history.jsonl series)
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func git(args ...string) string {
	out, err := execCommand("git", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func metricChaoss() int {
	commits30 := lines(git("log", "--since=30 days ago", "--oneline"))
	commits90 := lines(git("log", "--since=90 days ago", "--oneline"))
	authors := uniq(git("log", "--since=90 days ago", "--format=%an"))
	topPct := 0
	if commits90 > 0 {
		counts := map[string]int{}
		for _, a := range strings.Split(git("log", "--since=90 days ago", "--format=%an"), "\n") {
			if a != "" {
				counts[a]++
			}
		}
		top := 0
		for _, c := range counts {
			if c > top {
				top = c
			}
		}
		topPct = top * 100 / commits90
	}
	last := git("log", "-1", "--format=%ci")
	if i := strings.IndexByte(last, ' '); i > 0 {
		last = last[:i]
	}
	out := map[string]any{
		"tool":      "qedev metrics chaoss",
		"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"metrics": map[string]any{
			"commits_30d":          commits30,
			"commits_90d":          commits90,
			"active_authors_90d":   authors,
			"top_author_share_pct": topPct,
			"last_commit":          last,
			"release_tags":         lines(git("tag")),
		},
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
	return 0
}

func metricRecord(kvs []string) int {
	r := root()
	rec := map[string]string{
		"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"commit":    or(git("rev-parse", "--short", "HEAD"), "unknown"),
		"branch":    or(git("rev-parse", "--abbrev-ref", "HEAD"), "unknown"),
	}
	rec["spec_files"] = strconv.Itoa(countSpecs(r))
	rec["catalog_os"] = strconv.Itoa(countCatalogOS(r))
	// goCoverage re-runs `go test -cover` in every module — minutes of
	// duplicate work in CI jobs that already tested, and a hang risk
	// when the job left residual qemu/port state behind (the provision
	// matrix step hung here for 30+ minutes after a failure, blocking
	// the evidence upload that follows). A coverage_go kv override
	// skips the computation entirely: callers that only annotate get
	// their record without paying for tests they just ran.
	skipCover := false
	for _, kv := range kvs {
		if strings.HasPrefix(kv, "coverage_go=") {
			skipCover = true
		}
	}
	if !skipCover {
		rec["coverage_go"] = goCoverage(r)
	}
	for _, kv := range kvs {
		if i := strings.IndexByte(kv, '='); i > 0 {
			rec[kv[:i]] = kv[i+1:]
		}
	}
	// QEDEV_HISTORY overrides the series path — tests must not append
	// fake records (stubbed git data) to the real history.jsonl.
	out := filepath.Join(r, "docs", "quality", "history.jsonl")
	if p := os.Getenv("QEDEV_HISTORY"); p != "" {
		out = p
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return 1
	}
	f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 1
	}
	defer f.Close()
	b, _ := json.Marshal(rec)
	f.Write(append(b, '\n'))
	fmt.Println(string(b))
	return 0
}

func countSpecs(r string) int {
	n := 0
	filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() &&
			(strings.HasSuffix(p, "_spec.sh") || strings.HasSuffix(p, "_test.go")) &&
			!strings.Contains(p, string(filepath.Separator)+"vendor"+string(filepath.Separator)) &&
			!strings.Contains(p, "shellspec-") {
			n++
		}
		return nil
	})
	return n
}

func countCatalogOS(r string) int {
	// QUICKGET_OFFLINE pins the count to the static catalog: --list
	// otherwise folds in live-scraped releases/editions, so the metric
	// would measure upstream network reachability (CI runner egress,
	// github rate limits) rather than the product's catalog breadth.
	// Network health is catalog-health.yml's job; the trend gate must
	// be deterministic.
	cmd := execCommand(filepath.Join(r, "bin", "quickget"), "--list")
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, "QUICKGET_OFFLINE=1")
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	set := map[string]bool{}
	for _, w := range strings.Fields(string(out)) {
		set[w] = true
	}
	return len(set)
}

// goCoverage averages `go test -cover` percentages across modules.
func goCoverage(r string) string {
	var sum, n float64
	for _, d := range modules(r) {
		cmd := execCommand(goTool(), "test", "-cover", "./...")
		cmd.Dir = d
		out, _ := cmd.Output()
		for _, l := range strings.Split(string(out), "\n") {
			if i := strings.Index(l, "coverage: "); i >= 0 {
				s := strings.TrimSuffix(strings.TrimSpace(l[i+10:]), "% of statements")
				if v, err := strconv.ParseFloat(s, 64); err == nil {
					sum, n = sum+v, n+1
				}
			}
		}
	}
	if n == 0 {
		return "0%"
	}
	return fmt.Sprintf("%.0f%%", sum/n)
}

// metricStructure walks the tree and reports structural counts:
// prod/test LOC, test funcs, exec sites, seams, deps, oversized
// files, and modules missing from go.work. Read-only; reproducible.
func metricStructure() int {
	r := root()
	sep := string(filepath.Separator)
	skip := func(rel string) bool {
		return rel == "vendor" || strings.HasPrefix(rel, "vendor"+sep) ||
			strings.Contains(rel, sep+".git"+sep) ||
			strings.Contains(rel, sep+"node_modules"+sep)
	}
	st := &structureStats{deps: map[string]int{}}
	filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(r, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == "vendor" || d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if skip(rel) {
			return nil
		}
		switch {
		case d.Name() == "go.mod":
			st.mods = append(st.mods, filepath.Dir(rel))
			st.scanGoMod(p)
		case strings.HasSuffix(d.Name(), ".go"):
			st.scanGoFile(p, rel, d.Name())
		}
		return nil
	})
	// Workspace drift: module dirs not listed in go.work's use blocks.
	missing := workspaceDrift(r, st.mods)
	locP, locT, tests, execCalls, seamVars := st.locP, st.locT, st.tests, st.execCalls, st.seamVars
	deps, big, mods := st.deps, st.big, st.mods
	ratio := 0.0
	if locP > 0 {
		ratio = float64(locT) / float64(locP)
	}
	// Advisory thresholds — warn but don't fail (per backlog: not
	// blocking until the series matures).
	warns := []string{}
	if ratio < 0.5 {
		warns = append(warns, fmt.Sprintf("test/product ratio %.2f below 0.50", ratio))
	}
	if execCalls > 10 {
		warns = append(warns, fmt.Sprintf("%d direct exec.Command sites (seam coverage should keep this low)", execCalls))
	}
	if len(missing) > 0 {
		warns = append(warns, fmt.Sprintf("%d modules outside go.work", len(missing)))
	}
	for _, f := range big {
		if n, _ := strconv.Atoi(f[strings.LastIndex(f, ":")+1:]); n > 1500 {
			warns = append(warns, f+" exceeds 1500 LOC — candidate for domain split")
		}
	}
	out := map[string]any{
		"tool":      "qedev metrics structure",
		"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"warnings":  warns,
		"metrics": map[string]any{
			"loc_product":            locP,
			"loc_test":               locT,
			"test_product_ratio":     fmt.Sprintf("%.2f", ratio),
			"test_funcs":             tests,
			"exec_command_sites":     execCalls,
			"exec_command_seam_vars": seamVars,
			"go_modules":             len(mods),
			"modules_outside_work":   missing,
			"dep_require_refs":       len(deps),
			"files_over_500_loc":     big,
		},
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
	return 0
}

var growMetrics = map[string]bool{
	"coverage_bash": true, "coverage_go": true,
	"catalog_os": true, "spec_files": true,
}

func metricTrend() int {
	r := root()
	path := filepath.Join(r, "docs", "quality", "history.jsonl")
	if p := os.Getenv("QEDEV_HISTORY"); p != "" {
		path = p
	}
	f, err := os.Open(path)
	if err != nil {
		fmt.Println("no history yet")
		return 0
	}
	defer f.Close()
	series := map[string][]float64{}
	seriesRow := map[string][]int{}
	rebaseRows := map[int]bool{}
	var rows int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	rowIdx := 0
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" {
			continue
		}
		rows++
		var rec map[string]any
		if json.Unmarshal([]byte(l), &rec) != nil {
			continue
		}
		if _, ok := rec["rebaseline"]; ok {
			rebaseRows[rowIdx] = true
		}
		for k, v := range rec {
			if k == "timestamp" || k == "commit" || k == "branch" || k == "run" {
				continue
			}
			if f := num(v); f != nil {
				series[k] = append(series[k], *f)
				seriesRow[k] = append(seriesRow[k], rowIdx)
			}
		}
		rowIdx++
	}
	if rows < 2 {
		fmt.Println("need >=2 records for trend")
		return 0
	}
	regress := 0
	keys := make([]string, 0, len(series))
	for k := range series {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		vs := series[k]
		// Adjacent-record comparison, not first-vs-last: the series
		// mixes composition changes (modules added after the baseline
		// enter the unweighted coverage mean at their own level) with
		// genuine erosion, and only the recent delta is signal for a
		// regression gate. Lifetime drift is rebaselined deliberately —
		// a human commits a fresh record — not silently absorbed.
		if len(vs) < 2 {
			fmt.Printf("= %s: %g (single record)\n", k, vs[0])
			continue
		}
		first, last := vs[len(vs)-2], vs[len(vs)-1]
		delta := last - first
		mark := byte('=')
		note := ""
		if delta > 0 {
			mark = '+'
		} else if delta < 0 {
			mark = '-'
			if growMetrics[k] {
				// A drop landing ON a rebaseline row is the deliberate
				// human reset the series design calls for — the fresh
				// floor against which future records are compared — not
				// a regression. Flag it, don't fail it.
				if rebaseRows[seriesRow[k][len(seriesRow[k])-1]] {
					note = " (rebaselined)"
				} else {
					regress = 1
				}
			}
		}
		fmt.Printf("%c %s: %g -> %g (%+g)%s\n", mark, k, first, last, delta, note)
	}
	return regress
}

// num coerces "42", "42.5%" and json numbers to float; nil otherwise.
func num(v any) *float64 {
	switch t := v.(type) {
	case float64:
		return &t
	case string:
		s := strings.TrimSuffix(t, "%")
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return &f
		}
	}
	return nil
}

func lines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func uniq(s string) int {
	set := map[string]bool{}
	for _, l := range strings.Split(s, "\n") {
		if l != "" {
			set[l] = true
		}
	}
	return len(set)
}

func or(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

// structureStats accumulates the structure metrics walk.
type structureStats struct {
	locP, locT, tests, execCalls, seamVars int
	deps                                   map[string]int
	big                                    []string
	mods                                   []string
}

// scanGoMod counts require refs from one go.mod.
func (st *structureStats) scanGoMod(p string) {
	b, e := os.ReadFile(p)
	if e != nil {
		return
	}
	inReq := false
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "require (" {
			inReq = true
			continue
		}
		if l == ")" {
			inReq = false
		}
		if strings.HasPrefix(l, "require ") && !strings.Contains(l, "(") {
			st.deps[strings.Fields(l)[1]]++
		} else if inReq && l != "" {
			st.deps[strings.Fields(l)[0]]++
		}
	}
}

// scanGoFile counts LOC, test funcs, exec sites and big files.
func (st *structureStats) scanGoFile(p, rel, name string) {
	b, e := os.ReadFile(p)
	if e != nil {
		return
	}
	n := bytes.Count(b, []byte("\n")) + 1
	if strings.HasSuffix(name, "_test.go") {
		st.locT += n
		st.tests += bytes.Count(b, []byte("\nfunc Test"))
		return
	}
	st.locP += n
	st.execCalls += bytes.Count(b, []byte("exec.Command("))
	st.seamVars += bytes.Count(b, []byte("var execCommand"))
	if n > 500 {
		st.big = append(st.big, fmt.Sprintf("%s:%d", rel, n))
	}
}

// workspaceDrift lists module dirs absent from go.work's use blocks.
func workspaceDrift(r string, mods []string) []string {
	var missing []string
	wb, err := os.ReadFile(filepath.Join(r, "go.work"))
	if err != nil {
		return nil
	}
	for _, m := range mods {
		if m != "." && !strings.Contains(string(wb), "./"+filepath.ToSlash(m)) {
			missing = append(missing, filepath.ToSlash(m))
		}
	}
	return missing
}

// ---- metrics ----

func cmdMetrics(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: qedev metrics chaoss|record|trend|structure|teststats [args]")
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
	case "teststats":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: qedev metrics teststats <go-test-json-report>")
			return 2
		}
		return metricTestStats(args[1])
	}
	return 2
}
