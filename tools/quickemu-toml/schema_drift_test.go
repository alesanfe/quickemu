// schema_drift_test.go: drift guard — every conf key quickemu-launch
// reads (.get/confOn/c[...]) must be a declarative TOML key, or
// --migrate-conf dumps a real feature into [extra] as "unrecognised"
// and toml-validate warns users to bury it there. The audit found 26
// such orphans (balloon, vsock, watchdog, qga, ipv6, tpm_dev, ...).
package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestDeclarativeKeysCoverLaunch(t *testing.T) {
	getRe := regexp.MustCompile(`\.get\(\s*"([a-z_0-9]+)"`)
	onRe := regexp.MustCompile(`confOn\(\s*\w+,\s*"([a-z_0-9]+)"`)
	idxRe := regexp.MustCompile(`\bc\[\s*"([a-z_0-9]+)"\s*\]`)

	readKeys := map[string]bool{}
	err := filepath.Walk("../quickemu-launch", func(p string, i os.FileInfo, e error) error {
		if e != nil || i.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return e
		}
		src, _ := os.ReadFile(p)
		for _, re := range []*regexp.Regexp{getRe, onRe, idxRe} {
			for _, m := range re.FindAllStringSubmatch(string(src), -1) {
				if !strings.HasPrefix(m[1], "_") {
					readKeys[m[1]] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Launcher reads a few keys via other accessor shapes; also keys
	// consumed only by other tools (CLI monitor/viewer) are out of
	// the launch schema's remit — they still belong declarative if a
	// .conf may carry them, so the allowlist stays empty on purpose.
	var missing []string
	for k := range readKeys {
		if !knownKey(k) {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("launch conf keys missing from declarativeKeys ([extra] orphans): %v", missing)
	}
}
