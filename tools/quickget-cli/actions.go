package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// actions.go: the verb handlers — list/show/update/open-homepage/
// get/create-config.

func actListCSV() int {
	fmt.Println("Display Name,OS,Release,Option,Downloader,PNG,SVG")
	for _, r := range csvRows(loadCatalog(), loadInfo()) {
		fmt.Println(strings.Join(r, ","))
	}
	return 0
}

func actList() int {
	// list_supported = list_csv cols 2,3,4 — the CSV header becomes
	// "OS Release Option".
	fmt.Println("OS Release Option")
	for _, r := range csvRows(loadCatalog(), loadInfo()) {
		fmt.Println(r[1], r[2], r[3])
	}
	return 0
}

func actListJSON() int {
	// list_json = list_csv through jq — object keys keep the CSV
	// column order (a Go map would marshal alphabetically).
	keys := []string{"Display Name", "OS", "Release", "Option", "Downloader", "PNG", "SVG"}
	cat := loadCatalog()
	info := loadInfo()
	architectures := make(map[string][]string, len(cat))
	artifacts := make(map[string]any, len(cat))
	facts := make(map[string]map[string]string, len(cat))
	for _, entry := range cat {
		architectures[entry.OS] = entry.Arch
		artifacts[entry.OS] = entry.Metadata["artifacts"]
		facts[entry.OS] = map[string]string{
			"status": entry.Status, "imageType": entry.ImageType,
			"downloadMode": entry.DownloadMode, "license": entry.License,
			"bootMode": entry.BootMode, "supportLevel": entry.SupportLevel,
			"homepage": info[entry.OS].Homepage,
		}
	}
	var b strings.Builder
	b.WriteString("[\n")
	edVars := liveEditionVariants()
	for i, r := range csvRows(cat, info) {
		if i > 0 {
			b.WriteString(",\n")
		}
		b.WriteString("  {")
		for j, k := range keys {
			if j > 0 {
				b.WriteString(", ")
			}
			kb, _ := json.Marshal(k)
			vb, _ := json.Marshal(r[j])
			b.WriteString(string(kb) + ": " + string(vb))
		}
		// vom rows carry per-edition curator metadata: facet tags
		// replace the cli-only/minimal wildcard (vomMachineTags is
		// the complete set, same rule artifactTags applies), and the
		// museum detail rides as a top-level "Detail" object.
		rowArts := artifacts[r[1]]
		var detail any
		if r[1] == "vom" {
			if ev, ok := edVars[r[3]]; ok {
				if len(ev.Tags) > 0 {
					rowArts = []any{map[string]any{
						"release": r[2], "edition": r[3], "tags": ev.Tags,
					}}
				}
				detail = ev.Detail
			}
		}
		metadata, _ := json.Marshal(map[string]any{
			"schemaVersion":       1,
			"artifacts":           rowArts,
			"systemArchitectures": architectures[r[1]],
			"facts":               facts[r[1]],
			"source":              "quickget catalog declarations; not release-specific test evidence",
		})
		b.WriteString(", \"Metadata\": " + string(metadata))
		if detail != nil {
			db, _ := json.Marshal(detail)
			b.WriteString(", \"Detail\": " + string(db))
		}
		b.WriteString("}")
	}
	b.WriteString("\n]\n")
	fmt.Print(b.String())
	return 0
}

func actShow(osName string) int {
	info := loadInfo()
	inf, ok := info[osName]
	if !ok {
		fmt.Fprintf(os.Stdout, "ERROR! You must specify a valid OS.\n")
		return 1
	}
	fmt.Println()
	fmt.Println(displayName(inf, osName))
	fmt.Println(" - Credentials:\t" + inf.Credentials)
	fmt.Println(" - Website:\t" + inf.Homepage)
	fmt.Println(" - Description:\t" + inf.Info)
	return 0
}

// actUpdate: catalog_update_check parity — newest upstream release vs
// local <os>-* VM directories in the cwd.
func actUpdate(osName string) int {
	out, err := tool("quickget-catalog", "releases", osName)
	if err != nil || strings.TrimSpace(out) == "" {
		fmt.Fprintf(os.Stdout, "ERROR! You must specify a valid OS.\n")
		return 1
	}
	latest := strings.Fields(out)[0]
	fmt.Println("Latest " + osName + " release upstream: " + latest)
	dirs, _ := filepath.Glob(osName + "-*")
	var local []string
	for _, d := range dirs {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			local = append(local, d)
		}
	}
	slices.Sort(local)
	if len(local) == 0 {
		fmt.Println("No local " + osName + " VM directories found.")
		return 0
	}
	fmt.Println("Local VM dirs:")
	for _, d := range local {
		if d == osName+"-"+latest {
			fmt.Println("  " + d + "  (up to date)")
		} else {
			fmt.Println("  " + d + "  (older release available)")
		}
	}
	return 0
}

func actOpenHomepage(osName string) int {
	info := loadInfo()
	inf, ok := info[osName]
	if !ok || inf.Homepage == "" {
		// open_homepage parity: os_info miss → error_specify_os.
		errSpecifyOS()
		return 1
	}
	for _, opener := range []string{"xdg-open", "sensible-browser", "x-www-browser", "gnome-open"} {
		if bin, err := exec.LookPath(opener); err == nil {
			if err := execCommand(bin, inf.Homepage).Start(); err == nil {
				return 0
			}
		}
	}
	fmt.Println(inf.Homepage)
	return 0
}

func actGet(osName, release, edition string, noConf bool) int {
	// Bash order: os_supported → release required → validate_release →
	// resolve edition → trust gate → download.
	if !validateOS(osName) {
		return 1
	}
	if release == "" {
		return specifyRelease(osName)
	}
	e := findEntry(loadCatalog(), osName)
	// catalog_check_os_arch parity: OSes without editions gate before
	// release validation; download ops die, test/show SKIP.
	if e != nil && len(e.Editions) == 0 && !archSupport(e, arch) {
		fmt.Fprintf(os.Stdout, "ERROR! %s is not available for %s architecture.\n", prettyName(osName), arch)
		return 1
	}
	lvl := trustLevel(osName, release, edition, arch)
	if !trustOK(lvl, minTrust) {
		fmt.Fprintf(os.Stderr, "ERROR! %s source trust level %s is below --minimum-trust %s\n", osName, lvl, minTrust)
		return 1
	}
	// trust_warn parity: unverifiable sources warn on every download
	// (before release/edition validation, like main.sh). The catalog
	// trust probe already ran get_<os>-equivalent resolution, so a
	// checksum source whose hash fails to resolve reports D here.
	warnTrust(lvl, osName)
	if !validateRelease(osName, release) {
		return 1
	}
	if !resolveEdition(osName, release, edition) {
		return 1
	}
	// catalog_resolve_edition parity: edition OSes gate arch after the
	// edition resolves; handle_missing rejects the Fedora pre-40
	// Onyx/Sericea combinations.
	if e != nil && len(e.Editions) > 0 {
		if !archSupportFor(e, release, edition, arch) {
			fmt.Fprintf(os.Stdout, "ERROR! %s %s is not available for %s architecture.\n", prettyName(osName), edition, arch)
			return 1
		}
		if osName == "fedora" {
			nrel := strings.TrimSuffix(release, "_Beta")
			if n, err := strconv.Atoi(nrel); err == nil && n < 40 && (edition == "Onyx" || edition == "Sericea") {
				fmt.Fprintln(os.Stdout, "ERROR! Unsupported combination")
				fmt.Fprintf(os.Stdout, "       Fedora %s %s is not available, please choose another Release or Edition\n", release, edition)
				return 1
			}
		}
	}
	return runPassthru("quickget-vm", getArgs(osName, release, edition, noConf)...)
}

// getArgs builds the quickget-vm argv for a get/download op from the
// parsed globals — mirrors the Bash flag forwarding order.
func getArgs(osName, release, edition string, noConf bool) []string {
	args := []string{"get", osName}
	if release != "" {
		args = append(args, release)
	}
	if edition != "" {
		args = append(args, edition)
	}
	if arch != "" && arch != "amd64" {
		args = append(args, "--arch", arch)
	}
	if cloudInit {
		args = append(args, "--cloud-init")
	}
	if noConf {
		args = append(args, "--no-conf")
	}
	if unattended {
		args = append(args, "--unattended")
	}
	if cacheGet {
		args = append(args, "--cache")
	}
	if offlineGet {
		args = append(args, "--offline")
	}
	if overlayGet {
		args = append(args, "--overlay")
	}
	if profile != "" {
		args = append(args, "--profile", profile)
	}
	return args
}

// actCreateConfig: --create-config <vm-path> <input> [--flags] —
// create_config parity: build a VM dir+conf from a local image or URL.
func actCreateConfig(vmPath, input string) int {
	args := []string{"customconf", vmPath, input}
	if unattended {
		args = append(args, "--unattended")
	}
	if disableUnattended {
		args = append(args, "--disable-unattended")
	}
	if profile != "" {
		args = append(args, "--profile", profile)
	}
	return runPassthru("quickget-vm", args...)
}
