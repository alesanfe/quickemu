package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestConfKeysDocumented: drift guard — every conf key the launcher
// reads via .get("k"), confOn(c,"k") or c["k"] must appear in
// docs/quickemu_conf.5.md. The audit found 34 real user-facing keys
// (balloon, iothreads, vsock, watchdog, share_dirs, qga, nested, pxe,
// loadvm, ...) that were implemented but never documented — features
// invisible to anyone writing a .conf by hand.
//
// Keys prefixed "_" are internal runtime state set by the launcher
// itself. A small allowlist covers keys read through a different
// accessor shape the patterns below do not reach.
func TestConfKeysDocumented(t *testing.T) {
	// Internal/derived keys set by the launcher, not user-facing conf.
	internal := map[string]bool{
		"_accel": true, "_fwd": true, "_hypervisor": true,
		"_lcores": true, "_public": true, "_run": true,
		"_swtpm": true, "_threads": true, "_virtiofsd": true,
		"_virtiofsd_bin": true, "_vmdir": true, "_vmname": true,
		"_vsock_cid": true,
	}
	getRe := regexp.MustCompile(`\.get\(\s*"([a-z_0-9]+)"`)
	onRe := regexp.MustCompile(`confOn\(\s*\w+,\s*"([a-z_0-9]+)"`)
	idxRe := regexp.MustCompile(`\bc\[\s*"([a-z_0-9]+)"\s*\]`)

	readKeys := map[string]bool{}
	err := filepath.Walk(".", func(p string, i os.FileInfo, e error) error {
		if e != nil || i.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return e
		}
		src, _ := os.ReadFile(p)
		for _, re := range []*regexp.Regexp{getRe, onRe, idxRe} {
			for _, m := range re.FindAllStringSubmatch(string(src), -1) {
				k := m[1]
				if !strings.HasPrefix(k, "_") {
					readKeys[k] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	doc, err := os.ReadFile("../../docs/quickemu_conf.5.md")
	if err != nil {
		t.Fatalf("conf man page: %v", err)
	}
	docKeys := map[string]bool{}
	for _, m := range regexp.MustCompile(`\b([a-z_0-9]+)="`).FindAllStringSubmatch(string(doc), -1) {
		docKeys[m[1]] = true
	}
	for _, m := range regexp.MustCompile("`([a-z_0-9]+)=").FindAllStringSubmatch(string(doc), -1) {
		docKeys[m[1]] = true
	}

	var missing []string
	for k := range readKeys {
		if !docKeys[k] && !internal[k] {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("conf keys read by the launcher but undocumented in quickemu_conf.5.md: %v", missing)
	}
}
