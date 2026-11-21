package main

// profile_keys_test.go — profile key handling: ssh_key_file→authorized_keys derivation, input sanitizers, purposes names, pure profile helpers.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// ---- profile: ssh_key_file → authorized_keys derivation ---------------

func TestLoadProfileDerivesKeyPub(t *testing.T) {
	keyDir := t.TempDir()
	k, err := genKeypair(keyDir)
	if err != nil {
		t.Fatal(err)
	}
	// Relative key file resolves against the profile's directory.
	pf := filepath.Join(keyDir, "p.toml")
	os.WriteFile(pf, []byte(`[system]
os = "debian"
release = "12"
[identity]
username = "dev"
ssh_key_file = "id_ed25519"
`), 0o600)
	p, err := loadProfile(pf)
	if err != nil {
		t.Fatalf("loadProfile: %v", err)
	}
	found := false
	for _, kk := range p.Identity.SSHAuthorizedKeys {
		if strings.HasPrefix(kk, "ssh-ed25519 ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("derived pubkey missing: %v (kpub=%q)",
			p.Identity.SSHAuthorizedKeys, k.pub)
	}

	// Missing and unparseable key files stay non-fatal.
	for _, kf := range []string{"absent-key", "garbage"} {
		if kf == "garbage" {
			os.WriteFile(filepath.Join(keyDir, "garbage"),
				[]byte("not a key"), 0o600)
		}
		pf2 := filepath.Join(keyDir, "p2.toml")
		os.WriteFile(pf2, []byte(`[system]
os = "debian"
release = "12"
[identity]
username = "dev"
ssh_key_file = "`+kf+`"
`), 0o600)
		p2, err := loadProfile(pf2)
		if err != nil {
			t.Fatalf("%s: loadProfile must stay non-fatal: %v", kf, err)
		}
		if len(p2.Identity.SSHAuthorizedKeys) != 0 {
			t.Fatalf("%s: unexpected keys %v", kf, p2.Identity.SSHAuthorizedKeys)
		}
	}
}

// ---- sanitizers: every switch arm ------------------------------------

func TestSanitizerEdgeArms(t *testing.T) {
	// safeHostname: unicode runes drop, '-' survives verbatim while
	// '_'/space/'.' fold to '-'; all-invalid collapses to "".
	for in, want := range map[string]string{
		"héllo_wörld":   "hllo-wrld",
		"a-b_c.d e":     "a-b-c-d-e",
		"":              "",
		"-already--ok-": "already--ok",
		"MixedCASE9":    "mixedcase9",
	} {
		if got := safeHostname(in); got != want {
			t.Fatalf("safeHostname(%q)=%q want %q", in, got, want)
		}
	}
	// safeUsername: same charset minus '.', digit-first gets the 'u'
	// prefix, 32-char cap, empty/only-invalid collapses to "user".
	for in, want := range map[string]string{
		"0day":      "u0day",
		"a.b_c-d":   "a-b_c-d",
		"ALL CAPS!": "all-caps",
		"":          "user",
		"...":       "user",
	} {
		if got := safeUsername(in); got != want {
			t.Fatalf("safeUsername(%q)=%q want %q", in, got, want)
		}
	}
	long := strings.Repeat("z", 40)
	if got := safeUsername(long); len(got) != 32 {
		t.Fatalf("safeUsername cap: len=%d", len(got))
	}
}

// ---- authorized_keys shape: every accepted key type ------------------

func TestCleanSSHKeysTypeMatrix(t *testing.T) {
	blob := "AAAAC3NzaC1lZDI1NTE5AAAAIOM="
	good := []string{
		"ssh-ed25519 " + blob,
		"ssh-ed25519 " + blob + " user@host",
		"ssh-ed25519 " + blob + " deploy key (prod)",
		"ssh-rsa " + blob,
		"ecdsa-sha2-nistp256 " + blob,
		"ecdsa-sha2-nistp384 " + blob,
		"ecdsa-sha2-nistp521 " + blob,
		"sk-ssh-ed25519@openssh.com " + blob,
		"sk-ecdsa-sha2-nistp256@openssh.com " + blob,
	}
	out := cleanSSHKeys(append([]string(nil), good...))
	if len(out) != len(good) {
		t.Fatalf("cleanSSHKeys dropped valid keys: %d/%d\n%v",
			len(out), len(good), out)
	}
	bad := []string{
		"ssh-dss " + blob,                      // unknown type
		"ssh-ed25519",                          // no blob
		"ssh-ed25519 " + blob + " bad;comment", // metachar in comment
		"ssh-ed25519 " + blob + " $HOME",       // $ in comment
		"command=\"x\" ssh-ed25519 " + blob,    // option prefix
		"ssh-ed25519\nssh-rsa " + blob,         // embedded newline
		"  ",                                   // blank
	}
	for _, b := range bad {
		if got := cleanSSHKeys([]string{b}); len(got) != 0 {
			t.Fatalf("cleanSSHKeys kept hostile line %q → %v", b, got)
		}
	}
}

func TestProfilePureHelpers(t *testing.T) {
	// safeAlnum: alnum only, 32-char cap.
	if got := safeAlnum("ab-c_d.e f"); got != "abcdef" {
		t.Fatalf("safeAlnum=%q", got)
	}
	if got := safeAlnum(strings.Repeat("x", 40)); len(got) != 32 {
		t.Fatalf("safeAlnum cap len=%d", len(got))
	}
	// safeZone keeps the zoneinfo charset incl. + / . _ -.
	for _, ok := range []string{"UTC", "Europe/Madrid", "Etc/GMT+3", "a_b-c.d"} {
		if got := safeZone(ok); got != ok {
			t.Fatalf("safeZone(%q)=%q", ok, got)
		}
	}
	if got := safeZone("bad;zone\ninject"); got != "badzoneinject" {
		t.Fatalf("safeZone strip=%q", got)
	}
	// safeKeymap lowercases and keeps [a-z0-9_-].
	if got := safeKeymap("US-Latin1"); got != "us-latin1" {
		t.Fatalf("safeKeymap=%q", got)
	}
	// safeLocale keeps @ modifiers.
	if got := safeLocale("ca_ES.UTF-8@valencia"); got != "ca_ES.UTF-8@valencia" {
		t.Fatalf("safeLocale=%q", got)
	}
	if got := safeLocale("en'US\"\n"); got != "enUS" {
		t.Fatalf("safeLocale strip=%q", got)
	}

	// alpineReleaseOK: only 3.19–3.22 pass.
	for rel, want := range map[string]bool{
		"3.19": true, "3.20": true, "3.21": true, "3.22": true,
		"v3.20.1": true, "3.18": false, "3.23": false,
		"latest": true, "": true, "3": false, "4.0": false,
	} {
		if got := alpineReleaseOK(rel); got != want {
			t.Fatalf("alpineReleaseOK(%q)=%v want %v", rel, got, want)
		}
	}
	// releaseAtLeast: unknown tags count as current.
	for rel, want := range map[string]bool{
		"12.5": true, "12.1": true, "11.9": false,
		"13.0": true, "latest": true, "": true, "abc": true,
	} {
		if got := releaseAtLeast(rel, 12, 1); got != want {
			t.Fatalf("releaseAtLeast(%q)=%v want %v", rel, got, want)
		}
	}

	// rewriteDepNames: alias expansion + dedup + passthrough.
	alias := map[string][]string{"oldpkg": {"newpkg", "extra"}}
	deps := []string{"oldpkg", "newpkg", "other"}
	got := rewriteDepNames(deps, alias)
	want := []string{"newpkg", "extra", "other"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("rewrite=%v want %v", got, want)
	}
	if rewriteDepNames(nil, alias) != nil {
		t.Fatal("nil deps must pass through")
	}
	same := []string{"a", "b"}
	if rewriteDepNames(same, nil)[0] != "a" {
		t.Fatal("empty alias must pass through")
	}

	// deriveArchetype whitelist.
	for _, n := range []string{"tool", "service", "daemon", "web-service", "mount"} {
		if !deriveArchetype(n) {
			t.Fatalf("archetype %q rejected", n)
		}
	}
	for _, n := range []string{"", "random", "Tool"} {
		if deriveArchetype(n) {
			t.Fatalf("archetype %q accepted", n)
		}
	}

	// svcRestartCmd + diskGiB.
	if svcRestartCmd(nil) != "" {
		t.Fatal("empty svcs must give empty cmd")
	}
	cmd := svcRestartCmd([]string{"ssh", "cron"})
	if !strings.Contains(cmd, "systemctl restart ssh cron") ||
		!strings.Contains(cmd, "service $s restart") {
		t.Fatalf("svcRestartCmd=%q", cmd)
	}
	p := &Profile{}
	for ds, want := range map[string]int{
		"32G": 32, "64G": 64, "1T": 1, "": 0, "abc": 0, "16": 16,
	} {
		p.Machine.DiskSize = ds
		if got := diskGiB(p); got != want {
			t.Fatalf("diskGiB(%q)=%d want %d", ds, got, want)
		}
	}
}

// Serial-driver pure helpers: whitespace squash, ANSI escape strip,
// Ultramarine fail-tail scan, firstOf fallback, abs/min3, itoa and
// the authorized_keys joiner.

func TestPurposeNames(t *testing.T) {
	names := purposeNames()
	if names == "" {
		t.Fatal("empty purpose catalog")
	}
	parts := strings.Split(names, ", ")
	if !sort.StringsAreSorted(parts) {
		t.Fatalf("purposeNames unsorted: %s", names)
	}
	for n := range purposes {
		if !strings.Contains(names, n) {
			t.Fatalf("purpose %q missing from names", n)
		}
	}
}

// jsonUnmarshal surfaces parse errors instead of swallowing them.
