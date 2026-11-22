// template_fuzz_test.go — fuzz the bash-parameter expansion used by
// URL/hash templates: it must never panic and must stay a no-op on
// input without ${} markers (templates that carry no expansion reach
// the emitted URL byte-identical).

package main

import (
	"strings"
	"testing"
)

func FuzzExpandVars(f *testing.F) {
	seeds := [][5]string{
		{"https://x/${RELEASE}/${ISO}", "b", "a.iso", "1.0", "std"},
		{"${RELEASE#v}", "b", "i", "v2", ""},
		{"${RELEASE:0:2}", "b", "i", "2024", ""},
		{"${ISO//iso/img}", "b", "x.iso", "1", ""},
		{"${URL}/${ISO}.sha256", "https://m/dir", "x.iso", "1", ""},
		{"{", "}", "", "${", "$"},
		{"${RELEASE}", "", "", "", ""},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1], s[2], s[3], s[4])
	}
	f.Fuzz(func(t *testing.T, s, base, iso, rel, ed string) {
		out := expandVars(s, base, iso, rel, ed)
		if !strings.Contains(s, "${") && out != s {
			t.Errorf("input without ${ mutated: %q -> %q", s, out)
		}
	})
}

// FuzzSubTemplate fuzzes the full template substitution path a
// catalog url/iso/hash_url string travels — the arch-token registry,
// %RELEASE%/%EDITION% substitution and ${} expansion combined.
func FuzzSubTemplate(f *testing.F) {
	f.Add("https://m/%RELEASE%/%ARCH%/%ISO%", "a.iso", "1.0", "std", "amd64")
	f.Add("%OWRT_DIR%/%OWRT_SUB%/%FLATCAR_ART%", "i", "r", "e", "arm64")
	f.Add("%TARGETARCH%-%BSDISOARCH%-%NBPORT%", "i", "r", "e", "amd64")
	f.Fuzz(func(t *testing.T, tmpl, iso, rel, ed, arch string) {
		e := &Entry{OS: "fuzz", URL: tmpl, ISO: iso}
		r1 := resolveEntry(e, rel, ed, arch)
		u := r1.URL
		if strings.Contains(u, "${") && !strings.Contains(tmpl+iso, "${") {
			t.Errorf("expansion produced a marker: %q -> %q", tmpl, u)
		}
	})
}
