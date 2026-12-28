// tools/quickget-cli/format.go: list/show formatting, usage text, icon mapping
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// windows language tables — shared in qelib (languages_windows /
// languages_windows-server contract with quickget-vm).
var winLangs = qelib.WinLangs
var winSrvLangs = qelib.WinServerLangs

func iconFunc(osName string) string {
	switch {
	case strings.Contains(osName, "ubuntu-server"):
		return "ubuntu-server"
	case strings.Contains(osName, "ubuntu"):
		return "ubuntu"
	}
	return osName
}

// releasesAllTimeout bounds the releases-all sibling call: it fans
// out live release scrapes (parallel inside quickget-catalog), so a
// wedged network must degrade to the static catalog lists rather than
// hang --list/--list-json. Scrape fetches are ProbeClient-bounded
// (30s), so 60s covers the slowest legit run with margin.
const releasesAllTimeout = 60 * time.Second

// offlineMode reports QUICKGET_OFFLINE=1 — the list paths skip live
// scrape overrides and answer from the static catalog only. Besides
// offline operation this gives callers that need a deterministic,
// network-independent answer (the dev metrics trend gate) a supported
// way to get one.
func offlineMode() bool { return os.Getenv("QUICKGET_OFFLINE") == "1" }

// liveReleasesAll resolves merged static+live release lists for the
// whole catalog in one `quickget-catalog releases-all` process —
// scrape:true entries (artixlinux, pureos, slitaz, …) have empty
// static releases and only exist through live resolution, matching
// what `releases <os>` answers per-OS. Nil → csvRows falls back to
// the static Entry.Releases (offline, old sibling binary, timeout).
// Var seam: tests stub it instead of forking the tool.
var liveReleasesAll = func() map[string][]string {
	if offlineMode() {
		return nil
	}
	out, err := qelib.ToolT("quickget-catalog", releasesAllTimeout, nil, "releases-all")
	if err != nil {
		return nil
	}
	m := make(map[string][]string)
	for _, line := range strings.Split(out, "\n") {
		name, rest, ok := strings.Cut(line, "\t")
		if !ok {
			continue // stderr noise merged by CombinedOutput
		}
		m[name] = strings.Fields(rest)
	}
	return m
}

// editionKey joins os+release for the live editions map — \x1f can't
// appear in either component.
func editionKey(osName, release string) string { return osName + "\x1f" + release }

// editionVariant is the per-edition slice of `quickget-catalog
// variants <os>` a --list-json row needs: closed-vocabulary facet
// tags plus curator detail (museum machines carry name/version/
// release_date/provided_by/boot_script/…).
type editionVariant struct {
	Tags   []string
	Detail map[string]any
}

// liveEditionVariants resolves per-edition variant metadata in one
// `quickget-catalog variants vom` process — the embedded index makes
// it local and fast. Keyed by edition slug; nil → csvRows/actListJSON
// fall back to catalog-declared artifacts. Var seam: tests stub it.
// Only vom declares per-edition curator metadata today; extend the OS
// list here when another scrape family gains it.
var liveEditionVariants = func() map[string]editionVariant {
	out, err := qelib.ToolT("quickget-catalog", releasesAllTimeout, nil, "variants", "vom")
	if err != nil {
		return nil
	}
	var cells []struct {
		Edition   string         `json:"edition"`
		RelatedOS []string       `json:"related_os"`
		Tags      []string       `json:"tags"`
		Detail    map[string]any `json:"detail"`
	}
	if json.Unmarshal([]byte(out), &cells) != nil {
		return nil
	}
	m := make(map[string]editionVariant, len(cells))
	for _, c := range cells {
		if c.Edition == "" {
			continue
		}
		d := c.Detail
		if d == nil && (len(c.Tags) > 0 || len(c.RelatedOS) > 0) {
			d = map[string]any{}
		}
		if d != nil {
			if len(c.RelatedOS) > 0 {
				d["related_os"] = c.RelatedOS
			}
		}
		m[c.Edition] = editionVariant{Tags: c.Tags, Detail: d}
	}
	return m
}

// liveEditionsAll resolves merged static+scraped edition lists per
// (os, release) in one `quickget-catalog editions-all` process —
// scrape-resolved editions (vom machine slugs, aros arches,
// webos-ose variants) surface as real options in --list/--list-json
// instead of a single blank one. Nil → csvRows falls back to the
// static Entry.Editions. Var seam: tests stub it.
var liveEditionsAll = func() map[string][]string {
	if offlineMode() {
		return nil
	}
	out, err := qelib.ToolT("quickget-catalog", releasesAllTimeout, nil, "editions-all")
	if err != nil {
		return nil
	}
	m := make(map[string][]string)
	for _, line := range strings.Split(out, "\n") {
		osName, rest, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		rel, eds, ok := strings.Cut(rest, "\t")
		if !ok {
			continue
		}
		m[editionKey(osName, rel)] = strings.Fields(eds)
	}
	return m
}

func csvRows(cat []Entry, info map[string]InfoEntry) [][]string {
	hasZsync := false
	if _, err := exec.LookPath("zsync"); err == nil {
		hasZsync = true
	}
	live := liveReleasesAll()
	liveEd := liveEditionsAll()
	var rows [][]string
	for _, e := range cat {
		inf := info[e.OS]
		name := displayName(inf, e.OS)
		fn := iconFunc(e.OS)
		png := "https://quickemu-project.github.io/quickemu-icons/png/" + fn + "/" + fn + "-quickemu-white-pinkbg.png"
		svg := "https://quickemu-project.github.io/quickemu-icons/svg/" + fn + "/" + fn + "-quickemu-white-pinkbg.svg"
		rels := e.Releases
		if r, ok := live[e.OS]; ok {
			rels = r
		}
		for _, rel := range rels {
			dl := ""
			if hasZsync && strings.Contains(e.OS, "ubuntu") && strings.Contains(rel, "daily") {
				dl = "zsync"
			}
			// editions-all already encodes release_editions > editions
			// > scrape precedence — prefer it, fall back to static.
			eds := e.Editions
			if le, ok := liveEd[editionKey(e.OS, rel)]; ok {
				eds = le
			}
			if len(eds) > 0 {
				for _, ed := range eds {
					rows = append(rows, []string{name, e.OS, rel, ed, dl, png, svg})
				}
			} else if e.OS == "windows" {
				for _, l := range winLangs {
					rows = append(rows, []string{name, e.OS, rel, l, dl, png, svg})
				}
			} else if e.OS == "windows-server" {
				for _, l := range winSrvLangs {
					rows = append(rows, []string{name, e.OS, rel, l, dl, png, svg})
				}
			} else {
				rows = append(rows, []string{name, e.OS, rel, "", dl, png, svg})
			}
		}
	}
	// sort -s -t',' -k2,2: stable sort by column 2 (OS).
	slices.SortStableFunc(rows, func(a, b []string) int { return strings.Compare(a[1], b[1]) })
	return rows
}

// errSpecifyOS: error_specify_os parity — message, supported-OS list,
// and the help hint.
func errSpecifyOS() {
	fmt.Fprintln(os.Stdout, "ERROR! You must specify an operating system.")
	fmt.Fprintln(os.Stdout, "- Supported Operating Systems:")
	var names []string
	for _, e := range loadCatalog() {
		names = append(names, e.OS)
	}
	fmt.Fprintln(os.Stdout, strings.Join(names, " "))
	fmt.Fprintln(os.Stdout, "\nTo see all possible arguments, use:\n   quickget -h  or  quickget --help")
}

// wrapLines: `fmt -w 80` approximation — space-separated words wrapped
// at width.
func wrapLines(words []string, width int) string {
	var b strings.Builder
	col := 0
	for _, w := range words {
		if col > 0 && col+1+len(w) > width {
			b.WriteByte('\n')
			col = 0
		}
		if col > 0 {
			b.WriteByte(' ')
			col++
		}
		b.WriteString(w)
		col += len(w)
	}
	return b.String()
}

func globDir(dir string) []string {
	var out []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// wrapCols: fmt -w 80 — greedy word wrap.
func wrapCols(s string, w int) string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		if line == "" {
			line = word
		} else if len(line)+1+len(word) <= w {
			line += " " + word
		} else {
			lines = append(lines, line)
			line = word
		}
	}
	return strings.Join(append(lines, line), "\n")
}
