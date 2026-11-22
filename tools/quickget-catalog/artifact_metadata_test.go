// artifact_metadata_test.go — E4 contract: metadata.artifacts
// declarations in catalog.json must reference real release+edition
// pairs and carry only well-formed fields, so --list-json never emits
// artifact facts that cannot match a catalogue row.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestArtifactMetadataDeclarations(t *testing.T) {
	raw, err := os.ReadFile(
		filepath.Join("..", "..", "catalog", "data", "catalog.json"))
	if err != nil {
		t.Fatalf("read catalog: %v", err)
	}
	var cat struct {
		Entries []struct {
			OS       string         `json:"os"`
			Releases []string       `json:"releases"`
			Editions []string       `json:"editions"`
			Metadata map[string]any `json:"metadata"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &cat); err != nil {
		t.Fatalf("parse catalog: %v", err)
	}
	declared := 0
	for _, e := range cat.Entries {
		arts, ok := e.Metadata["artifacts"].([]any)
		if !ok {
			continue
		}
		relSet := map[string]bool{}
		for _, r := range e.Releases {
			relSet[r] = true
		}
		edSet := map[string]bool{}
		for _, ed := range e.Editions {
			edSet[ed] = true
		}
		seen := map[string]bool{}
		for _, item := range arts {
			declared++
			a, ok := item.(map[string]any)
			if !ok {
				t.Errorf("%s: artifact entry is not an object", e.OS)
				continue
			}
			rel, _ := a["release"].(string)
			ed, _ := a["edition"].(string)
			// "" is the wildcard: scrape-resolved OSes declare
			// edition/OS-level rows that apply to every release.
			// Non-empty values must be declared on the entry.
			if rel != "" && !relSet[rel] {
				t.Errorf("%s: artifact release %q not in releases", e.OS, rel)
			}
			if ed != "" && !edSet[ed] {
				t.Errorf("%s: artifact edition %q not in editions", e.OS, ed)
			}
			key := rel + "|" + ed
			if seen[key] {
				t.Errorf("%s: duplicate artifact declaration %s", e.OS, key)
			}
			seen[key] = true
			if tags, ok := a["tags"].([]any); ok {
				for _, tag := range tags {
					s, ok := tag.(string)
					if !ok || s == "" {
						t.Errorf("%s %s: non-string tag %v", e.OS, key, tag)
						continue
					}
					if !knownArtifactTags[s] {
						t.Errorf("%s %s: tag %q is outside the closed vocabulary", e.OS, key, s)
					}
				}
			}
		}
		// Every declared edition must be covered by an exact or
		// wildcard edition row — an untagged edition is a UI-visible
		// classification gap.
		for ed := range edSet {
			covered := false
			for _, item := range arts {
				a, _ := item.(map[string]any)
				if rowEd, _ := a["edition"].(string); rowEd == "" || rowEd == ed {
					if tags, _ := a["tags"].([]any); len(tags) > 0 {
						covered = true
						break
					}
				}
			}
			if !covered {
				t.Errorf("%s: edition %q has no tagged artifact row", e.OS, ed)
			}
		}
	}
	if declared == 0 {
		t.Fatal("no metadata.artifacts declarations found — E4 seed regressed")
	}
	t.Logf("%d artifact declarations validated", declared)
}
