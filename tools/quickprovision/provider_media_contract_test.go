// provider_media_contract_test.go — HP-14: media/conf contract++.
// Every conf key the provisioning layer writes, reads, or drops must
// exist in the quickemu-toml declarative schema. A typo'd key is a
// silently-dead write: confSet upserts happily and the launcher never
// reads it. The schema lives in another module, so its keys are
// extracted by scanning schema.go — the same source-scan pattern the
// inventory tests use for provider files.
package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	// edits["key"] = … — the conf-edit map convention; other
	// receivers (shared/got/data/manifest) are JSON or package maps.
	reConfAssign = regexp.MustCompile(`\bedits\["([a-z_][a-z_0-9]*)"\]\s*=`)
	// confGet(path, "key") / confDrop(path, "a", "b", …).
	reConfCall = regexp.MustCompile(`conf(?:Get|Drop)\(([^)]*)\)`)
	reQuoted   = regexp.MustCompile(`"([a-z_][a-z_0-9]*)"`)
	// confSet(path, map[string]string{ "key": … }) inline literals —
	// confSet context makes the keys unambiguous (bare map literals
	// are also used for ISO volume files and event payloads).
	reConfSetInline = regexp.MustCompile(`confSet\([^,]+,\s*map\[string\]string\{([^}]*)\}`)
	// edits := map[string]string{ "key": … } — the declarative form
	// of the same convention (var literally named edits).
	reEditsLiteral = regexp.MustCompile(`\bedits\s*:?=\s*map\[string\]string\{([^}]*)\}`)
	reMapKey       = regexp.MustCompile(`"([a-z_][a-z_0-9]*)"\s*:`)
)

// schemaConfKeys extracts the declarative .conf key set from
// quickemu-toml's schema.go — the authoritative list of keys a conf
// may express.
func schemaConfKeys(t *testing.T) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "quickemu-toml", "schema.go"))
	if err != nil {
		t.Fatalf("schema.go unreadable: %v", err)
	}
	keys := map[string]bool{}
	// "name": pairs — quoted strings used as values (enum members,
	// kind names) lack the trailing colon.
	reKeyVal := regexp.MustCompile(`"([a-z_][a-z_0-9]*)"\s*:`)
	for _, m := range reKeyVal.FindAllStringSubmatch(string(b), -1) {
		keys[m[1]] = true
	}
	if len(keys) < 80 {
		t.Fatalf("schema key extraction suspiciously small: %d", len(keys))
	}
	return keys
}

// providerConfKeys scans the provisioning sources for every conf key
// they write, read, or drop.
func providerConfKeys(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		b, err := os.ReadFile(fn)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, m := range reConfAssign.FindAllStringSubmatch(src, -1) {
			keys[m[1]] = true
		}
		for _, m := range reConfCall.FindAllStringSubmatch(src, -1) {
			for _, q := range reQuoted.FindAllStringSubmatch(m[1], -1) {
				keys[q[1]] = true
			}
		}
		for _, re := range []*regexp.Regexp{reConfSetInline, reEditsLiteral} {
			for _, m := range re.FindAllStringSubmatch(src, -1) {
				for _, k := range reMapKey.FindAllStringSubmatch(m[1], -1) {
					keys[k[1]] = true
				}
			}
		}
	}
	return keys
}

// HP-14: a conf key the provisioning layer touches but the schema
// doesn't declare is a dead write — pin the invariant.
func TestProviderConfKeysInSchema(t *testing.T) {
	schema := schemaConfKeys(t)
	used := providerConfKeys(t)
	var unknown []string
	for k := range used {
		if !schema[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		t.Fatalf("conf keys outside toml schema: %v", unknown)
	}
	// Sanity: the media keys providers are known to write must be
	// present in the scan — an empty/regex-broken scan passes
	// vacuously otherwise.
	for _, want := range []string{"iso", "kernel", "initrd", "seed",
		"fixed_iso", "unattended_iso", "boot_args"} {
		if !used[want] {
			t.Fatalf("scan missed known media key %q — extractor broken", want)
		}
	}
}

// HP-14: remote media fetches must be TLS — the only cleartext http
// allowed is the QEMU user-network seed server (10.0.2.2) and the
// pinned Apple DTD namespace inside generated plists.
func TestProviderRemoteURLsAreTLS(t *testing.T) {
	files, err := filepath.Glob("provider_*.go")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		// Seed/artifact server reachable only inside the guest via
		// QEMU user networking — never a remote cleartext fetch.
		"http://10.0.2.2": true,
		// PropertyList DOCTYPE namespace — a document identifier,
		// never fetched by the provisioning layer.
		"http://www.apple.com/DTDs/": true,
	}
	var bad []string
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		b, err := os.ReadFile(fn)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`"http://[^"]*"`).FindAllString(string(b), -1) {
			lit := strings.Trim(m, `"`)
			ok := false
			for prefix := range allowed {
				if strings.HasPrefix(lit, prefix) {
					ok = true
				}
			}
			if !ok {
				bad = append(bad, fn+": "+lit)
			}
		}
	}
	if len(bad) > 0 {
		t.Fatalf("cleartext remote URLs in providers: %v", bad)
	}
}
