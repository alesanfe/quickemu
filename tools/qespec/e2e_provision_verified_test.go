package qespec

// e2e_provision_verified_test.go — unit coverage for the
// "automation already works" registry: path precedence, tolerant
// load, atomic mark, and the SKIP_VERIFIED selection filter. No VM
// is involved — these exercise the metadata layer only.

import (
	"os"
	"path/filepath"
	"testing"
)

// withVerifiedPath points the registry at a temp file for the test's
// duration and restores the environment afterwards.
func withVerifiedPath(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "verified.json")
	t.Setenv("QESPEC_PROVISION_VERIFIED", p)
	t.Setenv("QESPEC_PROVISION_DIR", "")
	return p
}

func TestProvisionVerifiedRoundtrip(t *testing.T) {
	withVerifiedPath(t)
	if got := provisionVerifiedNames(); len(got) != 0 {
		t.Fatalf("fresh registry not empty: %v", got)
	}
	markProvisionCaseVerified("fedora-server", "fedora")
	markProvisionCaseVerified("rockylinux", "rockylinux")

	names := provisionVerifiedNames()
	for _, n := range []string{"fedora-server", "rockylinux"} {
		if !names[n] {
			t.Fatalf("%s not recorded verified", n)
		}
	}
	if names["ubuntu-server"] {
		t.Fatal("unmarked case reported verified")
	}
	v := loadProvisionVerified()
	if v.Cases["fedora-server"].OS != "fedora" {
		t.Fatalf("os not stored: %+v", v.Cases["fedora-server"])
	}
	if v.Cases["fedora-server"].VerifiedAt == "" {
		t.Fatal("verifiedAt not stamped")
	}
}

func TestProvisionVerifiedIdempotent(t *testing.T) {
	withVerifiedPath(t)
	markProvisionCaseVerified("kali", "kali")
	markProvisionCaseVerified("kali", "kali")
	if n := len(loadProvisionVerified().Cases); n != 1 {
		t.Fatalf("re-mark duplicated entry: %d cases", n)
	}
}

func TestProvisionVerifiedTolerantLoad(t *testing.T) {
	p := withVerifiedPath(t)
	// A corrupt registry must degrade to "nothing verified", never
	// break the campaign or wrongly skip cases.
	if err := os.WriteFile(p, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := provisionVerifiedNames(); len(got) != 0 {
		t.Fatalf("corrupt registry produced entries: %v", got)
	}
}

func TestProvisionVerifiedMissingFile(t *testing.T) {
	withVerifiedPath(t) // path never written
	if got := provisionVerifiedNames(); len(got) != 0 {
		t.Fatalf("missing registry produced entries: %v", got)
	}
	// …and marking still works from a clean slate.
	markProvisionCaseVerified("cirros", "cirros")
	if !provisionVerifiedNames()["cirros"] {
		t.Fatal("mark on missing registry failed")
	}
}

func TestProvisionVerifiedPathPrecedence(t *testing.T) {
	t.Setenv("QESPEC_PROVISION_VERIFIED", "/tmp/explicit-verified.json")
	t.Setenv("QESPEC_PROVISION_DIR", "/tmp/dir-verified")
	if got := provisionVerifiedPath(); got != "/tmp/explicit-verified.json" {
		t.Fatalf("explicit env lost: %s", got)
	}
	t.Setenv("QESPEC_PROVISION_VERIFIED", "")
	want := filepath.Join("/tmp/dir-verified", "provision-verified.json")
	if got := provisionVerifiedPath(); got != want {
		t.Fatalf("DIR fallback wrong: %s want %s", got, want)
	}
}

func TestFilterUnverified(t *testing.T) {
	cases := []provisionCase{
		{name: "a", os: "x"}, {name: "b", os: "y"}, {name: "c", os: "z"},
	}
	got := filterUnverified(cases, map[string]bool{"b": true})
	var names []string
	for _, tc := range got {
		names = append(names, tc.name)
	}
	if len(names) != 2 || names[0] != "a" || names[1] != "c" {
		t.Fatalf("filter kept %v, want [a c]", names)
	}
	// Nothing verified ⇒ everything kept, order preserved.
	got = filterUnverified(cases, map[string]bool{})
	if len(got) != 3 {
		t.Fatalf("empty verified dropped cases: %d", len(got))
	}
	// All verified ⇒ empty selection (caller reports executed=0).
	if got := filterUnverified(cases, map[string]bool{"a": true, "b": true, "c": true}); len(got) != 0 {
		t.Fatalf("all-verified kept %d cases", len(got))
	}
}

// filterUnverified keeps only cases NOT already proven — the
// SKIP_VERIFIED selection stage. cases[:0] reuses the backing array,
// matching the other selection stages' in-place filter style. Lives
// beside the tests: provisionCase is a _test.go type, so the filter
// cannot live in the compiled (non-test) registry file.
func filterUnverified(cases []provisionCase, verified map[string]bool) []provisionCase {
	out := cases[:0]
	for _, tc := range cases {
		if !verified[tc.name] {
			out = append(out, tc)
		}
	}
	return out
}
