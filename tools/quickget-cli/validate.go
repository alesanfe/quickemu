// tools/quickget-cli/validate.go: os/release/edition validation, trust gating, --check/--url actions
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// combinations returns release—edition pairs to iterate for --url/--check
// (test_all parity: no release → all releases; editions expanded when the
// OS has them and none was given; windows → language list).
func combinations(e *Entry, release, edition string) [][2]string {
	rels := e.Releases
	if release != "" {
		rels = []string{release}
	}
	editionsFor := func(rel string) []string {
		switch {
		case edition != "":
			return []string{edition}
		case len(e.ReleaseEditions[rel]) > 0:
			return e.ReleaseEditions[rel]
		case len(e.Editions) > 0:
			return e.Editions
		}
		// Editions that depend on the release (editions_<os>() uses
		// ${RELEASE}, e.g. blackarch) come from a live catalog scrape.
		if out, err := tool("quickget-catalog", "editions", e.OS, rel); err == nil && strings.TrimSpace(out) != "" {
			return strings.Fields(out)
		}
		switch e.OS {
		case "windows":
			return winLangs
		case "windows-server":
			return winSrvLangs
		default:
			return []string{""}
		}
	}
	var out [][2]string
	for _, r := range rels {
		for _, ed := range editionsFor(r) {
			out = append(out, [2]string{r, ed})
		}
	}
	return out
}

func actURL(osName, release, edition, arch string) int {
	cat := loadCatalog()
	e := findEntry(cat, osName)
	if e == nil {
		fmt.Fprintf(os.Stdout, "ERROR! You must specify a valid OS.\n")
		return 1
	}
	rc := 0
	// With a release arg, Bash's bottom flow applies: arch-skip for
	// non-edition OSes, trust gate + warn, edition required, release
	// validated. test_all (no release) iterates freely.
	if release != "" {
		if rc := releaseScopedPrecheck(osName, release, edition, arch, e); rc >= 0 {
			return rc
		}
	}
	for _, c := range combinations(e, release, edition) {
		out, err := tool("quickget-catalog", "url", osName, c[0], c[1], arch)
		if err != nil {
			// get_* die() text is a stdout contract, not a diagnostic.
			fmt.Fprint(os.Stdout, out+"\n")
			rc = 1
			continue
		}
		label := osName + "-" + c[0]
		if c[1] != "" {
			label += "-" + c[1]
		}
		u := ""
		if f := strings.Fields(out); len(f) > 0 {
			u = f[0]
		}
		fmt.Printf("%-36s %s\n", label+":", u)
	}
	return rc
}

// releaseScopedPrecheck runs the pre-resolution gates Bash applies in
// its bottom flow for ops with an explicit release (test/show/download).
// Returns an exit code when the op should terminate, -1 to continue.
// editionsFor lists the editions a release actually ships — the
// per-release subset when declared, the OS-wide list otherwise, and
// nil when editions are resolved live (no local evidence).
func editionsFor(e *Entry, release string) []string {
	if eds := e.ReleaseEditions[release]; len(eds) > 0 {
		return eds
	}
	return e.Editions
}

// editionValidFor reports whether an explicitly requested edition can
// exist for the release under catalog declarations. Empty evidence
// (no release_editions, no editions list — dynamically scraped OSes)
// stays permissive: only declared impossibility is rejected locally.
func editionValidFor(e *Entry, release, edition string) bool {
	if edition == "" {
		return true
	}
	eds := editionsFor(e, release)
	if len(eds) == 0 {
		return true
	}
	for _, ed := range eds {
		if ed == edition {
			return true
		}
	}
	return false
}

func releaseScopedPrecheck(osName, release, edition, arch string, e *Entry) int {
	if len(e.Editions) == 0 && !archSupportFor(e, release, edition, arch) {
		// catalog_check_os_arch → test/show ops SKIP instead of dying.
		label := osName + "-" + release
		fmt.Printf("%s: %-35s (not available for %s)\n", "SKIP", label, arch)
		return 0
	}
	// edition-ful OSes gate only cells the catalog explicitly declares
	// (fedora amd64-only spins); other arch mismatches reach resolution.
	if gated, ok := archGateExplicit(e, release, edition, arch); gated && !ok {
		label := osName + "-" + release
		if edition != "" {
			label += "-" + edition
		}
		fmt.Printf("%s: %-35s (not available for %s)\n", "SKIP", label, arch)
		return 0
	}
	// A release/edition pair the catalog marks impossible must die
	// before any network probe — an upstream 404 is not a substitute
	// for local validation (e.g. void 20250202 enterprise-*).
	if !editionValidFor(e, release, edition) {
		fmt.Fprintf(os.Stdout, "ERROR! '%s' is not an edition of %s %s (valid: %s)\n",
			edition, osName, release, strings.Join(editionsFor(e, release), ", "))
		return 1
	}
	lvl := trustLevel(osName, release, edition, arch)
	if !trustOK(lvl, minTrust) {
		fmt.Fprintf(os.Stderr, "ERROR! %s source trust level %s is below --minimum-trust %s\n", osName, lvl, minTrust)
		return 1
	}
	warnTrust(lvl, osName)
	if !validateRelease(osName, release) {
		return 1
	}
	if len(e.Editions) > 0 && edition == "" {
		specifyReleaseInfo(osName)
		if out, err := tool("quickget-catalog", "editions", osName); err == nil {
			fmt.Println(" - Editions:\t" + out)
		}
		fmt.Fprintln(os.Stdout, "\nERROR! You must specify an edition.")
		return 1
	}
	return -1
}

func actCheck(osName, release, edition, arch string) int {
	cat := loadCatalog()
	e := findEntry(cat, osName)
	if e == nil {
		fmt.Fprintf(os.Stdout, "ERROR! You must specify a valid OS.\n")
		return 1
	}
	rc := 0
	combos := combinations(e, release, edition)
	if release != "" && checkAllArc {
		// catalog_check_all_arch: validates the release, but runs no
		// trust gate and resolves exactly the release/edition given.
		if !validateRelease(osName, release) {
			return 1
		}
		combos = [][2]string{{release, edition}}
	} else if release != "" {
		if rc := releaseScopedPrecheck(osName, release, edition, arch, e); rc >= 0 {
			return rc
		}
	}
	for _, c := range combos {
		// catalog_check_all_arch windows branch: for a supported arch
		// the SKIP carries the "(Windows not supported in check mode)"
		// reason; unsupported arches keep the catalog's own SKIP.
		if checkAllArc && release != "" &&
			(osName == "windows" || osName == "windows-server") && archSupport(e, arch) {
			label := osName + "-" + c[0]
			if c[1] != "" {
				label += "-" + c[1]
			}
			fmt.Printf("SKIP: %-35s (Windows not supported in check mode)\n", label)
			continue
		}
		out, err := tool("quickget-catalog", "check", osName, c[0], c[1], arch)
		fmt.Println(out)
		if err != nil || strings.HasPrefix(out, "FAIL") {
			rc = 1
		}
	}
	return rc
}

// trustLevel maps catalog trust output A-E. Release/edition/arch feed
// the live resolution probe (trust_os ran get_<os> with the globals
// already set).
func trustLevel(osName, release, edition, arch string) string {
	lvl := trustProbe(osName, release, edition, arch)
	if lvl != "E" {
		return lvl
	}
	// E means the resolution probe itself failed (scrape error or empty
	// result) — frequently transient upstream flakiness: mirror
	// reachability gaps, rate limits, momentary DNS/CDN issues. Retry
	// once after a short pause so a momentary blip does not reject a
	// source that resolves fine moments later; a genuinely broken
	// source simply fails the retry and stays fail-closed at E.
	time.Sleep(trustProbeRetryDelay)
	return trustProbe(osName, release, edition, arch)
}

// trustProbeRetryDelay paces the single E-retry inside trustLevel —
// long enough for a transient scrape error to clear, short enough to
// stay invisible on the rare path that reaches it. A var so tests can
// collapse the wait.
var trustProbeRetryDelay = 3 * time.Second

func trustProbe(osName, release, edition, arch string) string {
	out, err := tool("quickget-catalog", "trust", osName, release, edition, arch)
	if err != nil || out == "" {
		return "E"
	}
	return out
}

// archSupport: is_arch_supported parity — Entry.Arch empty means the
// Bash default (amd64 only).
func archSupport(e *Entry, arch string) bool {
	return qelib.ArchSupported(e.Arch, arch)
}

// archSupportFor gates arch per release/edition: entries declaring
// release_arches or edition_arches apply the matching map's list,
// falling back to the global Arch otherwise.
func archSupportFor(e *Entry, release, edition, arch string) bool {
	if a := e.ReleaseArches[release]; len(a) > 0 {
		return qelib.ArchSupported(a, arch)
	}
	if a := e.EditionArches[edition]; len(a) > 0 {
		return qelib.ArchSupported(a, arch)
	}
	return archSupport(e, arch)
}

// archGateExplicit reports whether a release_arches/edition_arches map
// declares this cell and, if so, whether the arch is allowed. The
// global Arch fallback stays with archSupportFor so edition-ful OSes
// only gate cells the catalog explicitly declares.
func archGateExplicit(e *Entry, release, edition, arch string) (gated, ok bool) {
	if a := e.ReleaseArches[release]; len(a) > 0 {
		return true, qelib.ArchSupported(a, arch)
	}
	if a := e.EditionArches[edition]; len(a) > 0 {
		return true, qelib.ArchSupported(a, arch)
	}
	return false, true
}

func prettyName(osName string) string {
	if inf, ok := loadInfo()[osName]; ok {
		return displayName(inf, osName)
	}
	return osName
}

// trustDefault maps MINIMUM_TRUST env to the gate's default: a valid
// A-E level wins; anything else (unset included) fails closed at D.
func trustDefault(env string) string {
	v := strings.ToUpper(env)
	switch v {
	case "A+", "A", "B", "C", "D", "E":
		return v
	}
	return "D"
}

// trustRank orders grades best→worst. A+ (signature-verified
// checksum document) outranks A and cannot be expressed by a plain
// lexicographic compare ("A+" > "A" as strings), so rank explicitly.
func trustRank(level string) int {
	switch level {
	case "A+":
		return 0
	case "A":
		return 1
	case "B":
		return 2
	case "C":
		return 3
	case "D":
		return 4
	default: // E and anything unexpected fail closed
		return 5
	}
}

func trustOK(level, min string) bool {
	if min == "" {
		return true
	}
	return trustRank(level) <= trustRank(min)
}

// warnTrust emits the trust_warn stderr notice for unverifiable
// sources (D: https only, E: community mirror) — same wording at
// every call site.
func warnTrust(level, osName string) {
	switch level {
	case "D":
		fmt.Fprintf(os.Stderr, "warning: %s source integrity not verifiable (trust D: https only)\n", osName)
	case "E":
		fmt.Fprintf(os.Stderr, "warning: %s source unverifiable (trust E: community mirror)\n", osName)
	}
}

// actGet is the default/download pipeline: quickget-vm get (or --no-conf
// for --download). VirtIO/unattended/seed extras run inside quickget-vm.
// validateOS: os_supported parity — exits the error contract
// ("ERROR! <os> is not a supported OS." + wrapped list) and returns
// false for unknown OS names.
func validateOS(osName string) bool {
	if findEntry(loadCatalog(), osName) != nil {
		return true
	}
	fmt.Fprintf(os.Stdout, "ERROR! %s is not a supported OS.\n\n", osName)
	var names []string
	for _, e := range loadCatalog() {
		names = append(names, e.OS)
	}
	fmt.Fprintln(os.Stdout, wrapLines(names, 80))
	return false
}

// printOSInfo: the - Credentials/Website/Description info block
// shared by specifyRelease and specifyReleaseInfo.
func printOSInfo(osName string) {
	info := loadInfo()
	if inf, ok := info[osName]; ok {
		fmt.Println()
		fmt.Println(displayName(inf, osName))
		fmt.Println(" - Credentials:	" + inf.Credentials)
		fmt.Println(" - Website:	" + inf.Homepage)
		fmt.Println(" - Description:	" + inf.Info)
	}
}

// specifyRelease: error_specify_release parity — OS info + releases +
// editions/archs then "ERROR! You must specify a release."
func specifyRelease(osName string) int {
	printOSInfo(osName)
	if out, err := tool("quickget-catalog", "releases", osName); err == nil {
		fmt.Println(" - Releases:\t" + out)
	}
	if out, err := tool("quickget-catalog", "editions", osName); err == nil && strings.TrimSpace(out) != "" {
		fmt.Println(" - Editions:\t" + out)
	}
	if out, err := tool("quickget-catalog", "arch", osName); err == nil && strings.TrimSpace(out) != "" {
		fmt.Println(" - Archs:\t" + out)
	}
	fmt.Fprintln(os.Stdout, "\nERROR! You must specify a release.")
	return 1
}

// resolveLatest maps a literal "latest" release to the catalog's
// first (newest) release when the OS publishes a static list and
// "latest" is not itself a release name (archlinux ships one
// literally). Scrape-resolved OSes return an empty/unknown list and
// keep "latest" for their live resolver.
func resolveLatest(osName, release string) string {
	if release != "latest" {
		return release
	}
	out, err := tool("quickget-catalog", "releases", osName)
	if err != nil {
		return release
	}
	for _, r := range strings.Fields(out) {
		if r == "latest" {
			return release
		}
	}
	if f := strings.Fields(out); len(f) > 0 {
		return f[0]
	}
	return release
}

// validateRelease: validate_release parity — the chosen release must
// appear in the catalog releases list.
func validateRelease(osName, release string) bool {
	out, err := tool("quickget-catalog", "releases", osName)
	if err != nil {
		return true // catalog can't answer — let the download path decide
	}
	for _, r := range strings.Fields(out) {
		if r == release {
			return true
		}
	}
	name := osName
	if inf, ok := loadInfo()[osName]; ok {
		name = displayName(inf, osName)
	}
	fmt.Fprintf(os.Stdout, "ERROR! %s %s is not a supported release.\n\n - Supported releases: %s\n", name, release, out)
	return false
}

// resolveEdition: catalog_resolve_edition parity — OSes with an
// editions list require a valid edition argument. The release arg
// narrows the list for release_editions catalogs (kdeneon dev).
func resolveEdition(osName, release, edition string) bool {
	args := []string{"editions", osName}
	if release != "" {
		args = append(args, release)
	}
	out, err := tool("quickget-catalog", args...)
	if err != nil || strings.TrimSpace(out) == "" {
		return true // no editions for this OS
	}
	eds := strings.Fields(out)
	name := osName
	if inf, ok := loadInfo()[osName]; ok {
		name = displayName(inf, osName)
	}
	if edition == "" {
		specifyReleaseInfo(osName)
		fmt.Println(" - Editions:\t" + out)
		fmt.Fprintln(os.Stdout, "\nERROR! You must specify an edition.")
		return false
	}
	for _, e := range eds {
		if e == edition {
			return true
		}
	}
	fmt.Fprintf(os.Stdout, "ERROR! %s is not a supported %s edition\n\n - Supported editions: %s\n", edition, name, out)
	return false
}

func specifyReleaseInfo(osName string) {
	printOSInfo(osName)
}

// checkProbeResult is one artifact's structured preflight verdict —
// the row `quickget --check-json` emits per release/edition/arch
// combination. Status vocabulary: pass|fail|skip|error.
type checkProbeResult struct {
	OS      string `json:"os"`
	Release string `json:"release"`
	Edition string `json:"edition,omitempty"`
	Arch    string `json:"arch"`
	Status  string `json:"status"`
	URL     string `json:"url,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// ART-001 staged depth — populated by --check-artifact-json;
	// --check-json leaves them empty (reachable is its ceiling).
	Level    string `json:"level,omitempty"`
	Artifact string `json:"artifact,omitempty"`
	// Typed integrity state from the catalog probe — "digest" means a
	// checksum was resolved alongside the URL, "none" that the
	// download is unverifiable. Absent on skip/error rows.
	Integrity string `json:"integrity,omitempty"`
}

// runChecksJSON is the machine-readable sibling of runChecks: same
// arch/release/edition expansion, but every combination resolves to a
// coded result inside the v1 envelope instead of prose lines. Exit
// code mirrors --check: 1 when any probe failed or errored.
func runChecksJSON(osName, release, edition string) int {
	archs := []string{arch}
	if checkAllArc {
		archs = []string{"amd64", "arm64"}
	}
	var results []checkProbeResult
	rc := 0
	emit := func() int {
		counts := map[string]int{}
		for _, r := range results {
			counts[r.Status]++
			if r.Status == "fail" || r.Status == "error" {
				rc = 1
			}
		}
		qelib.EmitOK("quickget.check", "quickget/"+qelib.QEVersion,
			map[string]any{
				"results": results,
				"summary": counts,
			})
		return rc
	}
	if osName == "" {
		for _, a := range archs {
			for _, e := range loadCatalog() {
				results = append(results, actCheckJSON(e.OS, "", "", a)...)
			}
		}
		return emit()
	}
	for _, a := range archs {
		results = append(results, actCheckJSON(osName, release, edition, a)...)
	}
	return emit()
}

// runChecksArtifact is runChecks at the artifact stage (ART-001):
// same arch/release/edition fan-out; rc is 1 unless every probed
// combo demonstrated recognizable image magic bytes.
func runChecksArtifact(osName, release, edition string) int {
	archs := []string{arch}
	if checkAllArc {
		archs = []string{"amd64", "arm64"}
	}
	if osName == "" {
		for _, a := range archs {
			for _, e := range loadCatalog() {
				actCheckArtifact(e.OS, "", "", a)
			}
		}
		return 0
	}
	rc := 0
	for _, a := range archs {
		if r := actCheckArtifact(osName, release, edition, a); r != 0 {
			rc = r
		}
	}
	return rc
}

// runChecksArtifactJSON is the machine-readable sibling of
// runChecksArtifact: identical fan-out and gating, but rows carry
// level/artifact and rc stays 1 unless every pass reached
// level=="artifact" — reachable-but-unrecognized is REACH, not PASS.
func runChecksArtifactJSON(osName, release, edition string) int {
	archs := []string{arch}
	if checkAllArc {
		archs = []string{"amd64", "arm64"}
	}
	var results []checkProbeResult
	rc := 0
	emit := func() int {
		counts := map[string]int{}
		for _, r := range results {
			counts[r.Status+":"+r.Level]++
			if r.Status == "fail" || r.Status == "error" ||
				(r.Status == "pass" && r.Level != "artifact") {
				rc = 1
			}
		}
		qelib.EmitOK("quickget.check", "quickget/"+qelib.QEVersion,
			map[string]any{
				"results": results,
				"summary": counts,
			})
		return rc
	}
	if osName == "" {
		for _, a := range archs {
			for _, e := range loadCatalog() {
				results = append(results,
					actCheckArtifactJSON(e.OS, "", "", a)...)
			}
		}
		return emit()
	}
	for _, a := range archs {
		results = append(results,
			actCheckArtifactJSON(osName, release, edition, a)...)
	}
	return emit()
}

// actCheckArtifact mirrors actCheck but probes one stage deeper
// (ART-001): each combo must reach the artifact-magic stage for the
// overall rc to stay 0 — REACH (reachable, unrecognized format) and
// FAIL both count as not-verified.
func actCheckArtifact(osName, release, edition, arch string) int {
	cat := loadCatalog()
	e := findEntry(cat, osName)
	if e == nil {
		fmt.Fprintf(os.Stdout, "ERROR! You must specify a valid OS.\n")
		return 1
	}
	rc := 0
	combos := combinations(e, release, edition)
	if release != "" && checkAllArc {
		if !validateRelease(osName, release) {
			return 1
		}
		combos = [][2]string{{release, edition}}
	} else if release != "" {
		if rc := releaseScopedPrecheck(osName, release, edition, arch, e); rc >= 0 {
			return rc
		}
	}
	for _, c := range combos {
		out, err := tool("quickget-catalog", "check-artifact",
			osName, c[0], c[1], arch)
		fmt.Println(out)
		if err != nil || !strings.HasPrefix(out, "PASS") {
			rc = 1
		}
	}
	return rc
}

// actCheckJSON mirrors actCheck's gating (arch support, trust,
// release/edition validation, check-all-arch windows skip) but returns
// coded results — precheck prose stays off stdout because the caller
// emits a single JSON envelope.
func actCheckJSON(osName, release, edition, arch string) []checkProbeResult {
	return actCheckProbe(osName, release, edition, arch, "check-json")
}

// actCheckArtifactJSON is the artifact-stage sibling (ART-001): same
// gating and combo expansion, but each row probes image magic bytes
// and carries level/artifact — "pass" alone no longer certifies the
// download, level=="artifact" does.
func actCheckArtifactJSON(osName, release, edition, arch string) []checkProbeResult {
	return actCheckProbe(osName, release, edition, arch, "check-artifact-json")
}

func actCheckProbe(osName, release, edition, arch, probeCmd string) []checkProbeResult {
	cat := loadCatalog()
	e := findEntry(cat, osName)
	if e == nil {
		return []checkProbeResult{{
			OS: osName, Arch: arch, Status: "error",
			Reason: "unknown os",
		}}
	}
	combos := combinations(e, release, edition)
	if release != "" && checkAllArc {
		if ok, msg := validateReleaseQuiet(osName, release); !ok {
			return []checkProbeResult{{
				OS: osName, Release: release, Edition: edition,
				Arch: arch, Status: "error", Reason: msg,
			}}
		}
		combos = [][2]string{{release, edition}}
	} else if release != "" {
		// Structured releaseScopedPrecheck: same gates, coded results.
		if len(e.Editions) == 0 && !archSupportFor(e, release, edition, arch) {
			return []checkProbeResult{{
				OS: osName, Release: release, Arch: arch,
				Status: "skip",
				Reason: "not available for " + arch,
			}}
		}
		if gated, ok := archGateExplicit(e, release, edition, arch); gated && !ok {
			return []checkProbeResult{{
				OS: osName, Release: release, Edition: edition, Arch: arch,
				Status: "skip",
				Reason: "not available for " + arch,
			}}
		}
		lvl := trustLevel(osName, release, edition, arch)
		if !trustOK(lvl, minTrust) {
			return []checkProbeResult{{
				OS: osName, Release: release, Edition: edition,
				Arch: arch, Status: "error",
				Reason: fmt.Sprintf(
					"source trust level %s below --minimum-trust %s",
					lvl, minTrust),
			}}
		}
		warnTrust(lvl, osName)
		if ok, msg := validateReleaseQuiet(osName, release); !ok {
			return []checkProbeResult{{
				OS: osName, Release: release, Edition: edition,
				Arch: arch, Status: "error", Reason: msg,
			}}
		}
		if len(e.Editions) > 0 && edition == "" {
			return []checkProbeResult{{
				OS: osName, Release: release, Arch: arch,
				Status: "error", Reason: "edition required",
			}}
		}
	}
	var results []checkProbeResult
	for _, c := range combos {
		if checkAllArc && release != "" &&
			(osName == "windows" || osName == "windows-server") && archSupport(e, arch) {
			results = append(results, checkProbeResult{
				OS: osName, Release: c[0], Edition: c[1], Arch: arch,
				Status: "skip", Reason: "windows check not supported",
			})
			continue
		}
		out, err := tool("quickget-catalog", probeCmd,
			osName, c[0], c[1], arch)
		res := checkProbeResult{
			OS: osName, Release: c[0], Edition: c[1], Arch: arch,
			Status: "error",
		}
		var probe struct {
			Status    string `json:"status"`
			URL       string `json:"url"`
			Reason    string `json:"reason"`
			Level     string `json:"level"`
			Artifact  string `json:"artifact"`
			Integrity string `json:"integrity"`
		}
		if err == nil && json.Unmarshal([]byte(out), &probe) == nil {
			res.Status, res.URL, res.Reason =
				probe.Status, probe.URL, probe.Reason
			res.Level, res.Artifact, res.Integrity =
				probe.Level, probe.Artifact, probe.Integrity
		} else {
			res.Reason = strings.TrimSpace(out)
			if res.Reason == "" {
				res.Reason = "check probe failed"
			}
		}
		results = append(results, res)
	}
	return results
}

// validateReleaseQuiet mirrors validateRelease without the prose —
// JSON consumers get the failure as a coded reason instead.
func validateReleaseQuiet(osName, release string) (bool, string) {
	out, err := tool("quickget-catalog", "releases", osName)
	if err != nil {
		return true, ""
	}
	for _, r := range strings.Fields(out) {
		if r == release {
			return true, ""
		}
	}
	name := osName
	if inf, ok := loadInfo()[osName]; ok {
		name = displayName(inf, osName)
	}
	return false, fmt.Sprintf("%s %s is not a supported release", name, release)
}

// runVariantsJSON passes the catalog availability matrix through the
// v1 envelope — the structured variant list quickgui filters by
// (available/reason/tags per release × edition × arch cell) instead of
// probing each cell itself. `quickget --variants <os> [release]`.
func runVariantsJSON(osName, release string) int {
	if osName == "" {
		return qelib.EmitErr("quickget.variants", "quickget/"+qelib.QEVersion,
			"USAGE", "variants requires an OS name")
	}
	out, err := tool("quickget-catalog", "variants", osName, release)
	var cells []json.RawMessage
	if err != nil || json.Unmarshal([]byte(out), &cells) != nil {
		return qelib.EmitErr("quickget.variants", "quickget/"+qelib.QEVersion,
			"BACKEND", "catalog variants unavailable for "+osName)
	}
	qelib.EmitOK("quickget.variants", "quickget/"+qelib.QEVersion,
		map[string]any{
			"os":       osName,
			"variants": cells,
		})
	return 0
}
