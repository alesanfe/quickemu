// tools/dev/teststats.go: metrics teststats — spec-suite statistics
// from a `go test -json` / `go tool test2json` report, appended to the
// quality history series. Counts top-level tests (subtests roll up
// into their parent), package wall time, skipped test names and the
// slowest tests — the flakiness/slow-test evidence QEM-062 asks for.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type testJSONEvent struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
	Output  string  `json:"Output"`
}

var (
	// `--- PASS: TestX (1.23s)` — top-level result line; subtests are
	// indented so the anchored match excludes them. test2json reports
	// carry no Elapsed field, so durations come from these lines.
	testResultRe = regexp.MustCompile(`^--- (?:PASS|FAIL|SKIP): (\S+) \(([\d.]+)s\)`)
	// `ok  pkg  1.23s` / `FAIL pkg 1.23s` — package wall time.
	pkgResultRe = regexp.MustCompile(`^(?:ok|FAIL)\s+\S+\s+([\d.]+)s`)
)

// metricTestStats parses a test2json report at path and appends one
// history record: spec_pass/spec_fail/spec_skip (top-level tests),
// spec_skip_events (incl. subtests), spec_elapsed_s (package wall
// sum), spec_slowest (top-5 "name=secs") and spec_skipped (names).
func metricTestStats(path string) int {
	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "qedev: teststats: %v\n", err)
		return 1
	}
	defer f.Close()

	// Top-level terminal state per test (last action wins); subtest
	// events only feed the skip counter.
	type term struct {
		action  string
		elapsed float64
	}
	top := map[string]term{}
	durations := map[string]float64{}
	skipEvents := 0
	var pkgElapsed float64

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev testJSONEvent
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		if ev.Action == "output" {
			out := ev.Output
			if ev.Test == "" {
				if m := pkgResultRe.FindStringSubmatch(out); m != nil {
					pkgElapsed += mustParseFloat(m[1])
				}
			} else if m := testResultRe.FindStringSubmatch(out); m != nil {
				durations[m[1]] = mustParseFloat(m[2])
			}
			continue
		}
		switch ev.Action {
		case "pass", "fail", "skip":
			if ev.Test == "" {
				if pkgElapsed == 0 {
					pkgElapsed += ev.Elapsed
				}
				continue
			}
			if strings.Contains(ev.Test, "/") {
				if ev.Action == "skip" {
					skipEvents++
				}
				continue
			}
			el := ev.Elapsed
			if d, ok := durations[ev.Test]; ok {
				el = d
			}
			top[ev.Package+"|"+ev.Test] = term{ev.Action, el}
			if ev.Action == "skip" {
				skipEvents++
			}
		}
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "qedev: teststats: read %s: %v\n", path, err)
		return 1
	}
	if len(top) == 0 && pkgElapsed == 0 {
		fmt.Fprintf(os.Stderr, "qedev: teststats: no test events in %s\n", path)
		return 1
	}

	var pass, fail, skip int
	slowest := make([]term2, 0, len(top))
	skipped := []string{}
	for key, t := range top {
		name := key[strings.LastIndexByte(key, '|')+1:]
		switch t.action {
		case "pass":
			pass++
		case "fail":
			fail++
		case "skip":
			skip++
			skipped = append(skipped, name)
		}
		slowest = append(slowest, term2{name, t.elapsed})
	}
	sort.Slice(slowest, func(i, j int) bool { return slowest[i].elapsed > slowest[j].elapsed })
	if len(slowest) > 5 {
		slowest = slowest[:5]
	}
	sort.Strings(skipped)

	parts := make([]string, 0, len(slowest))
	for _, s := range slowest {
		parts = append(parts, fmt.Sprintf("%s=%.1fs", s.name, s.elapsed))
	}

	rec := map[string]string{
		"timestamp":        time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"commit":           or(git("rev-parse", "--short", "HEAD"), "unknown"),
		"branch":           or(git("rev-parse", "--abbrev-ref", "HEAD"), "unknown"),
		"spec_pass":        fmt.Sprint(pass),
		"spec_fail":        fmt.Sprint(fail),
		"spec_skip":        fmt.Sprint(skip),
		"spec_skip_events": fmt.Sprint(skipEvents),
		"spec_elapsed_s":   fmt.Sprintf("%.1f", pkgElapsed),
		"spec_slowest":     strings.Join(parts, ","),
		"spec_skipped":     strings.Join(skipped, ","),
	}
	out := filepath.Join(root(), "docs", "quality", "history.jsonl")
	if p := os.Getenv("QEDEV_HISTORY"); p != "" {
		out = p
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return 1
	}
	fh, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 1
	}
	defer fh.Close()
	b, _ := json.Marshal(rec)
	fmt.Fprintln(fh, string(b))
	fmt.Printf("spec stats: %d pass, %d fail, %d skip (top-level) | %.1fs | slowest: %s\n",
		pass, fail, skip, pkgElapsed, strings.Join(parts, ", "))
	return 0
}

type term2 struct {
	name    string
	elapsed float64
}

func mustParseFloat(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	return v
}
