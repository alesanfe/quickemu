// scrape_vom.go — Virtual OS Museum machine-image resolver.
//
// The museum (virtualosmuseum.org) publishes each preinstalled guest
// installation as a Debian package os-museum-machine-<slug>-image on
// downloads.virtualosmuseum.org/apt. The .deb carries a plain
// qcow2/img/vmdk disk image plus a RUN_QEMU scriptlet — quickget-vm
// extracts the disk and wires it as the VM system disk.
//
// vom_index.json is a snapshot of the QEMU-compatible machine set
// (x86 PC guests — MAME/SIMH/GXEmul machines cannot boot under
// quickemu and are excluded). It maps edition slug → latest known
// .deb path+sha256 so resolution still works when the apt index is
// unreachable; a live Packages.gz fetch refreshes filename+digest.
package main

import (
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/alesanfe/quickemu/tools/qelib"
)

const vomAptBase = "https://downloads.virtualosmuseum.org/apt/"
const vomPackagesPath = "dists/bookworm/main/binary-amd64/Packages.gz"

//go:embed vom_index.json
var vomIndexJSON []byte

type vomMachine struct {
	Name       string `json:"name"`
	Deb        string `json:"deb"`
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
	BootScript string `json:"boot_script,omitempty"` // museum-designated launcher (qemu_*/86box/pcem/…); audit data, unused by resolution
}

var (
	vomIndexOnce sync.Once
	vomIndexMap  map[string]vomMachine
	vomIndexErr  error
)

func vomIndex() (map[string]vomMachine, error) {
	vomIndexOnce.Do(func() {
		vomIndexMap = map[string]vomMachine{}
		vomIndexErr = json.Unmarshal(vomIndexJSON, &vomIndexMap)
	})
	return vomIndexMap, vomIndexErr
}

type vomPkgRef struct {
	filename, sha256, version string
}

// vomLivePackages parses the live apt Packages index once per
// process, keeping the newest version of each -image package:
// slug → {filename, sha256, version}.
var (
	vomPkgOnce sync.Once
	vomPkgs    map[string]vomPkgRef
)

// parseVomPackages parses Debian Packages index text, keeping the
// newest version of each -image package: slug → {filename, sha256,
// version}. Pure function — unit-testable without network.
func parseVomPackages(data string) map[string]vomPkgRef {
	pkgs := map[string]vomPkgRef{}
	var name, filename, sha256, version string
	flush := func() {
		if strings.HasPrefix(name, "os-museum-machine-") &&
			strings.HasSuffix(name, "-image") && filename != "" {
			slug := strings.TrimSuffix(
				strings.TrimPrefix(name, "os-museum-machine-"), "-image")
			if cur, ok := pkgs[slug]; !ok || versionLess(cur.version, version) {
				pkgs[slug] = vomPkgRef{filename, sha256, version}
			}
		}
		name, filename, sha256, version = "", "", "", ""
	}
	for _, line := range strings.Split(data, "\n") {
		if line == "" {
			flush()
			continue
		}
		k, v, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		switch k {
		case "Package":
			name = v
		case "Filename":
			filename = v
		case "SHA256":
			sha256 = v
		case "Version":
			version = v
		}
	}
	flush()
	return pkgs
}

func vomLivePackages() map[string]vomPkgRef {
	vomPkgOnce.Do(func() {
		vomPkgs = map[string]vomPkgRef{}
		body, err := qelib.FetchString(vomAptBase+vomPackagesPath, 8<<20)
		if err != nil {
			return
		}
		gz, err := gzip.NewReader(strings.NewReader(body))
		if err != nil {
			return
		}
		defer gz.Close()
		data, err := io.ReadAll(gz)
		if err != nil {
			return
		}
		vomPkgs = parseVomPackages(string(data))
	})
	return vomPkgs
}

// vomLiveFn indirection lets tests stub the live index fetch.
var vomLiveFn = func() map[string]vomPkgRef { return vomLivePackages() }

// vomSlugs returns the sorted edition list (machine slugs).
func vomSlugs() []string {
	idx, err := vomIndex()
	if err != nil {
		return nil
	}
	slugs := make([]string, 0, len(idx))
	for s := range idx {
		slugs = append(slugs, s)
	}
	sort.Strings(slugs)
	return slugs
}

// scrapeVOM resolves "vom <release> <machine-slug>" to the .deb URL
// plus its sha256 digest. Release is a museum snapshot label — any
// value resolves to the newest package version in the index.
func scrapeVOM(osName, release, edition, arch string) (string, string, error) {
	if osName != "vom" {
		return "", "", errScrapeSkip
	}
	slug := edition
	if slug == "" {
		return "", "", fmt.Errorf("vom: machine slug required as edition")
	}
	idx, err := vomIndex()
	if err != nil {
		return "", "", err
	}
	m, ok := idx[slug]
	if !ok {
		return "", "", fmt.Errorf("vom: unknown machine %q", slug)
	}
	// Live index first (freshest filename+digest); embedded snapshot
	// is the offline fallback. vomLiveFn is a seam for tests.
	if live, ok := vomLiveFn()[slug]; ok && live.filename != "" {
		return vomAptBase + live.filename, live.sha256, nil
	}
	return vomAptBase + m.Path, m.SHA256, nil
}
