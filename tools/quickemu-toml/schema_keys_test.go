// schema_keys_test.go: declarativeKeys registry invariants — a key the
// launcher reads must validate with its declared kind, tomlKeyOrder must
// be duplicate-free and fully known, and every registered key must
// survive conf -> TOML emission outside [extra].
package main

import (
	"strings"
	"testing"
)

// BL-0001: unattended_iso is the provider-written install media path
// quickemu-launch/boot.go prefers over the _vmdir stat probe. It is a
// kindPath key — same family as iso/fixed_iso/seed.
func TestUnattendedISOAccepted(t *testing.T) {
	spec, ok := declarativeKeys["unattended_iso"]
	if !ok {
		t.Fatal("unattended_iso missing from declarativeKeys")
	}
	if spec.kind != kindPath {
		t.Fatalf("unattended_iso kind = %v, want kindPath", spec.kind)
	}
	for _, good := range []string{
		"vm/unattended.iso",
		"/abs/path/with space/unattended.iso",
		"./rel/unattended.iso",
	} {
		if msg := checkValue("unattended_iso", spec, good); msg != "" {
			t.Fatalf("checkValue(%q) = %q, want valid", good, msg)
		}
	}
	for _, bad := range []string{"", "a\x00b", "a\nb", "a\rb"} {
		if msg := checkValue("unattended_iso", spec, bad); msg == "" {
			t.Fatalf("checkValue(%q) accepted invalid path", bad)
		}
	}
}

// A .conf carrying unattended_iso must emit it as a root TOML key, not
// buried under [extra] — that is the whole point of registering it.
func TestUnattendedISORoundTripsDeclarative(t *testing.T) {
	conf := "guest_os=\"linux\"\n" +
		"disk_img=\"vm/disk.qcow2\"\n" +
		"unattended_iso=\"vm/unattended.iso\"\n"
	_, _, tomlText := roundTrip(t, conf)
	if !strings.Contains(tomlText, `unattended_iso = "vm/unattended.iso"`) {
		t.Fatalf("unattended_iso not emitted declaratively:\n%s", tomlText)
	}
	if strings.Contains(tomlText, "[extra]") {
		t.Fatalf("unattended_iso leaked into [extra]:\n%s", tomlText)
	}
}

// tomlKeyOrder is the canonical emission order; duplicates would emit a
// key twice and unknown entries would silently drop from ordering.
func TestTomlKeyOrderUniqueAndKnown(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range tomlKeyOrder {
		if seen[k] {
			t.Fatalf("tomlKeyOrder contains %q twice", k)
		}
		seen[k] = true
		if !knownKey(k) {
			t.Fatalf("tomlKeyOrder entry %q is not a declarative key", k)
		}
	}
}

// Every registered key must validate without panicking across the value
// kinds callers actually produce (string, int64, bool, list).
func TestDeclarativeKeysValidateSanity(t *testing.T) {
	for key, spec := range declarativeKeys {
		// Empty values are rejected before kind dispatch — except list
		// kinds, where an empty list is a legitimate "no entries" value.
		if spec.kind != kindFwdList && spec.kind != kindStrList && spec.kind != kindAny {
			if msg := checkValue(key, spec, ""); msg == "" {
				t.Fatalf("%s: empty value accepted", key)
			}
		}
		// A plausible scalar of the right family must not panic.
		var v any = "x"
		switch spec.kind {
		case kindInt, kindPort:
			v = int64(1)
		case kindBool:
			v = "on"
		case kindSize:
			v = "1G"
		case kindMAC:
			v = "52:54:00:aa:bb:cc"
		case kindStrList, kindFwdList, kindAny:
			v = []any{"a", "b"}
		}
		_ = checkValue(key, spec, v) // message content is kind-specific
	}
}
