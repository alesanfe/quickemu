// artifact_tags_test.go: offline tests of the catalog artifact-tags
// lookup — taxonomy ids declared on metadata.artifacts rows feed the
// `tags` subcommand, which quickget-vm stamps into generated conf
// files as catalog_tags= so a downloaded VM carries its classification.
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib/qetest"
)

func TestArtifactTagsMatchReleaseEdition(t *testing.T) {
	e := &Entry{Metadata: map[string]any{
		"artifacts": []any{
			map[string]any{"release": "3.20", "edition": "virt", "tags": []any{"desktop", "xfce"}},
			map[string]any{"release": "3.20", "edition": "standard", "tags": []any{"minimal"}},
		},
	}}
	if got := artifactTags(e, "3.20", "virt"); strings.Join(got, ",") != "desktop,xfce" {
		t.Fatalf("virt tags %v", got)
	}
	if got := artifactTags(e, "3.20", "standard"); strings.Join(got, ",") != "minimal" {
		t.Fatalf("standard tags %v", got)
	}
	if got := artifactTags(e, "3.19", "virt"); len(got) != 0 {
		t.Fatalf("non-matching release leaked tags: %v", got)
	}
	if got := artifactTags(e, "3.20", "lxqt"); len(got) != 0 {
		t.Fatalf("non-matching edition leaked tags: %v", got)
	}
}

func TestArtifactTagsDropsUnsafeAndDuplicates(t *testing.T) {
	e := &Entry{Metadata: map[string]any{
		"artifacts": []any{
			map[string]any{"release": "", "edition": "", "tags": []any{
				"desktop", "has space", "quo\"te", "desktop", "ok-tag_1.2", "-lead",
			}},
		},
	}}
	got := artifactTags(e, "", "")
	if want := "desktop,ok-tag_1.2"; strings.Join(got, ",") != want {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestArtifactTagsEmptyFieldsAreWildcards(t *testing.T) {
	e := &Entry{Metadata: map[string]any{
		"artifacts": []any{
			// Edition-level row for scrape-resolved OSes: applies to
			// every release carrying that edition.
			map[string]any{"release": "", "edition": "xfce", "tags": []any{"xfce"}},
			// OS-level row: applies to every release+edition.
			map[string]any{"release": "", "edition": "", "tags": []any{"security"}},
			// Exact row still wins its own slot and unions with wildcards.
			map[string]any{"release": "42", "edition": "xfce", "tags": []any{"xfce", "minimal"}},
		},
	}}
	// Any release + xfce → edition wildcard + OS wildcard union.
	if got := artifactTags(e, "43", "xfce"); strings.Join(got, ",") != "xfce,security" {
		t.Fatalf("wildcard union %v", got)
	}
	// Exact row unions with the OS wildcard too.
	if got := artifactTags(e, "42", "xfce"); strings.Join(got, ",") != "xfce,security,minimal" {
		t.Fatalf("exact+wildcard union %v", got)
	}
	// Non-matching edition sees only the OS wildcard.
	if got := artifactTags(e, "42", "kde"); strings.Join(got, ",") != "security" {
		t.Fatalf("edition miss %v", got)
	}
}

func TestArtifactTagsEditionCaseInsensitive(t *testing.T) {
	e := &Entry{Metadata: map[string]any{
		"artifacts": []any{
			map[string]any{"release": "", "edition": "mate", "tags": []any{"mate"}},
		},
	}}
	// quickget_data spells editions MATE/XFCE; the catalog uses
	// lowercase — the lookup must not be case-sensitive.
	if got := artifactTags(e, "24.10", "MATE"); strings.Join(got, ",") != "mate" {
		t.Fatalf("MATE tags %v", got)
	}
}

func TestArtifactTagsFamilyFallback(t *testing.T) {
	e := &Entry{Metadata: map[string]any{
		"artifacts": []any{
			// Uniform family: every cinnamon-* row shares the tag.
			map[string]any{"release": "", "edition": "cinnamon-openrc", "tags": []any{"cinnamon"}},
			map[string]any{"release": "", "edition": "cinnamon-dinit", "tags": []any{"cinnamon"}},
			// Non-uniform family: deck-* members disagree → exact-only.
			map[string]any{"release": "", "edition": "deck-kde", "tags": []any{"kde-plasma"}},
			map[string]any{"release": "", "edition": "deck-gnome", "tags": []any{"gnome"}},
		},
	}}
	// Bare family query unions the uniform members.
	if got := artifactTags(e, "1", "cinnamon"); strings.Join(got, ",") != "cinnamon" {
		t.Fatalf("family tags %v", got)
	}
	// _preinstalled strips to the base edition's family.
	e2 := &Entry{Metadata: map[string]any{
		"artifacts": []any{
			map[string]any{"release": "", "edition": "Xfce", "tags": []any{"xfce"}},
		},
	}}
	if got := artifactTags(e2, "42", "Xfce_preinstalled"); strings.Join(got, ",") != "xfce" {
		t.Fatalf("preinstalled tags %v", got)
	}
	// Ambiguous family must not union contradictory tags.
	if got := artifactTags(e, "1", "deck"); len(got) != 0 {
		t.Fatalf("non-uniform family leaked tags %v", got)
	}
	// Atomic variant of a known edition resolves via family.
	if got := artifactTags(e2, "42", "Budgie-Atomic"); len(got) != 0 {
		t.Fatalf("unrelated family leaked tags %v", got)
	}
}

func TestArtifactTagsToleratesMalformedMetadata(t *testing.T) {
	for _, md := range []map[string]any{
		nil,
		{},
		{"artifacts": "nope"},
		{"artifacts": []any{"junk", 42, map[string]any{"release": "1"}}},
		{"artifacts": []any{map[string]any{"release": "1", "edition": "", "tags": "nope"}}},
	} {
		if got := artifactTags(&Entry{Metadata: md}, "1", ""); len(got) != 0 {
			t.Fatalf("metadata %v leaked tags %v", md, got)
		}
	}
}

func TestCmdTagsPrintsJoinedTags(t *testing.T) {
	dir := t.TempDir()
	cat := `{"entries":[
	 {"os":"tiny","releases":["1.0"],"editions":["virt","net"],"arch":["amd64"],
	  "url":"http://mirror.example/t.iso","scrape":false,
	  "metadata":{"artifacts":[
	   {"release":"1.0","edition":"virt","tags":["desktop","xfce","installer"]},
	   {"release":"1.0","edition":"net","tags":["cli-only","network-installer"]}]}}]}`
	os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(cat), 0o600)
	os.WriteFile(filepath.Join(dir, "info.json"), []byte(`{"entries":{}}`), 0o600)
	env := []string{
		"QUICKEMU_CATALOG=" + filepath.Join(dir, "catalog.json"),
		"QUICKEMU_INFO=" + filepath.Join(dir, "info.json"),
	}

	out, _, rc := qetest.RunToolFull(t, env, "", "tags", "tiny", "1.0", "virt")
	if rc != 0 || strings.TrimSpace(out) != "desktop,xfce,installer" {
		t.Fatalf("tags virt rc=%d %q", rc, out)
	}
	out, _, rc = qetest.RunToolFull(t, env, "", "tags", "tiny", "1.0", "net")
	if rc != 0 || strings.TrimSpace(out) != "cli-only,network-installer" {
		t.Fatalf("tags net rc=%d %q", rc, out)
	}
	// Release/edition without an artifacts row prints nothing, rc 0.
	out, _, rc = qetest.RunToolFull(t, env, "", "tags", "tiny", "9.9")
	if rc != 0 || strings.TrimSpace(out) != "" {
		t.Fatalf("tags miss rc=%d %q", rc, out)
	}
	// Unknown OS is a lookup failure.
	if _, _, rc = qetest.RunToolFull(t, env, "", "tags", "ghost"); rc == 0 {
		t.Fatal("tags accepted an unknown OS")
	}
}
