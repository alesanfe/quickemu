package qespec

// e2e_provision_manifest_test.go — the campaign manifest: one file
// holding EVERY provision case, grouped into batches of growing size
// so a campaign ramps up (smoke → popular OSes → one-per-family →
// the full tail).
// The file is generated from provisionMatrix (never the reverse) and
// the consistency test below makes any drift a hard failure —
// regenerate with QESPEC_WRITE_MANIFEST=1.
//
// Execution contract (unchanged): cases run strictly one VM at a
// time; what the manifest adds is ORDER — the file's order IS the
// execution order, so a hand-edited manifest is a valid campaign.
//
//	QESPEC_PROVISION_BATCH=smoke,families   comma list of batch ids
//	QESPEC_PROVISION_BATCH=all              every batch in file order
//	QESPEC_PROVISION_MANIFEST=/path.json    override manifest file

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const campaignSchema = "provision-campaign/v1"

type campaignBatch struct {
	ID    string   `json:"id"`
	Cases []string `json:"cases"`
}

type campaignManifest struct {
	Schema      string          `json:"schema"`
	GeneratedAt string          `json:"generatedAt"`
	Cases       int             `json:"cases"`
	Batches     []campaignBatch `json:"batches"`
}

// smokeCampaignCases is the known-good seed batch — cheap installs
// that already prove every stage end-to-end before a campaign spends
// hours on the wide tiers.
var smokeCampaignCases = []string{
	"cirros", "alpine", "debian-netinst", "ubuntu-server",
	"openbsd-8-0", "mikrotik-chr",
}

// popularCampaignOS lists the OS families a realistic campaign hits
// early — the distros people actually run, picked by domain from
// public popularity data (DistroWatch 2025 desktop ranking,
// enterprise surveys — Ubuntu/RHEL-family/Debian/SUSE, cloud image
// usage, and niche leaders per category: security, network, SBC,
// BSD, retro). Every name must exist in the matrix.
var popularCampaignOS = []string{
	// desktop Linux — DistroWatch top-20 + mainstream choices
	"linuxmint", "fedora", "zorin", "elementary", "opensuse",
	"nixos", "archlinux", "manjaro", "cachyos", "mxlinux",
	"endeavouros", "popos", "bazzite", "nobara", "garuda",
	"deepin", "antix",
	// enterprise/server — post-CentOS RHEL rebuilds + cloud vendors
	"rockylinux", "alma", "oraclelinux", "centos-stream",
	"amazonlinux",
	// immutable/container hosts
	"flatcar", "ubuntu-core",
	// security & privacy
	"kali", "parrotsec", "tails", "qubes", "whonix",
	// BSD & storage appliances
	"freebsd", "netbsd", "dragonflybsd", "truenas-scale",
	// network appliances & firewalls
	"openwrt", "vyos", "pfsense", "opnsense",
	// SBC / retro / hobby
	"dietpi", "armbian", "postmarketos", "batocera",
	// proprietary desktops
	"windows", "macos",
	// hobby classics
	"haiku", "freedos",
}

func campaignManifestPath() string {
	if p := os.Getenv("QESPEC_PROVISION_MANIFEST"); p != "" {
		return p
	}
	return filepath.Join(Root(), "tools", "qespec", "testdata",
		"provision-campaign.json")
}

func loadCampaignManifest(t *testing.T) campaignManifest {
	t.Helper()
	b, err := os.ReadFile(campaignManifestPath())
	if err != nil {
		t.Fatalf("campaign manifest read: %v", err)
	}
	var m campaignManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("campaign manifest parse: %v", err)
	}
	if m.Schema != campaignSchema {
		t.Fatalf("campaign manifest schema %q, want %q", m.Schema, campaignSchema)
	}
	return m
}

// buildCampaignManifest derives the manifest from provisionMatrix:
// smoke first (hand-picked stable subset), then one representative
// per remaining OS family, then every leftover cell. Same rule as
// QESPEC_PROVISION_FAMILY=1 for the families tier.
func buildCampaignManifest(t *testing.T) campaignManifest {
	t.Helper()
	inMatrix := map[string]bool{}
	for _, tc := range provisionMatrix {
		inMatrix[tc.name] = true
	}
	for _, n := range smokeCampaignCases {
		if !inMatrix[n] {
			t.Fatalf("smoke case %q not in provisionMatrix", n)
		}
	}
	smoke := slices.Clone(smokeCampaignCases)
	used := map[string]bool{}
	for _, n := range smoke {
		used[n] = true
	}
	popularSet := map[string]bool{}
	for _, os := range popularCampaignOS {
		popularSet[os] = true
	}
	var popular, families, full []string
	seenFam := map[string]bool{}
	for _, tc := range provisionMatrix {
		if used[tc.name] {
			continue
		}
		if !seenFam[tc.os] {
			seenFam[tc.os] = true
			// The popular tier takes each famous family's first case —
			// families keeps the long tail's representatives.
			if popularSet[tc.os] {
				popular = append(popular, tc.name)
			} else {
				families = append(families, tc.name)
			}
			used[tc.name] = true
			continue
		}
		full = append(full, tc.name)
	}
	for _, os := range popularCampaignOS {
		if !seenFam[os] {
			t.Fatalf("popular family %q has no case in provisionMatrix", os)
		}
	}
	return campaignManifest{
		Schema:      campaignSchema,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Cases:       len(provisionMatrix),
		Batches: []campaignBatch{
			{ID: "smoke", Cases: smoke},
			{ID: "popular", Cases: popular},
			{ID: "families", Cases: families},
			{ID: "full", Cases: full},
		},
	}
}

// provisionBatchOrder maps selected batches' case names to manifest
// order. nil = batch mode off (QESPEC_PROVISION_BATCH unset), so the
// plain matrix order applies. Unknown batch ids fail loudly — a typo
// must not silently run the whole matrix or nothing.
func provisionBatchOrder(t *testing.T) map[string]int {
	t.Helper()
	sel := os.Getenv("QESPEC_PROVISION_BATCH")
	if sel == "" {
		return nil
	}
	m := loadCampaignManifest(t)
	wanted := map[string]bool{}
	for _, s := range strings.Split(sel, ",") {
		if s = strings.TrimSpace(s); s != "" {
			wanted[s] = true
		}
	}
	known := map[string]bool{}
	order := map[string]int{}
	idx := 0
	for _, b := range m.Batches {
		known[b.ID] = true
		if !wanted["all"] && !wanted[b.ID] {
			continue
		}
		for _, n := range b.Cases {
			if _, dup := order[n]; !dup {
				order[n] = idx
				idx++
			}
		}
	}
	for w := range wanted {
		if w != "all" && !known[w] {
			t.Fatalf("QESPEC_PROVISION_BATCH: unknown batch %q (have: %v)",
				w, m.Batches)
		}
	}
	return order
}

// TestProvisionManifestConsistent is the file↔matrix contract: the
// manifest must hold every case exactly once, every name must
// resolve, and batch ids must be unique. A regenerated matrix that
// forgets to regenerate the manifest fails here, never silently
// under/over-covers.
func TestProvisionManifestConsistent(t *testing.T) {
	m := loadCampaignManifest(t)
	inMatrix := map[string]bool{}
	for _, tc := range provisionMatrix {
		inMatrix[tc.name] = true
	}
	seen := map[string]bool{}
	ids := map[string]bool{}
	total := 0
	for _, b := range m.Batches {
		if ids[b.ID] {
			t.Errorf("duplicate batch id %q", b.ID)
		}
		ids[b.ID] = true
		if len(b.Cases) == 0 {
			t.Errorf("batch %q is empty", b.ID)
		}
		for _, n := range b.Cases {
			total++
			if !inMatrix[n] {
				t.Errorf("batch %q: case %q not in provisionMatrix — regenerate (QESPEC_WRITE_MANIFEST=1)", b.ID, n)
			}
			if seen[n] {
				t.Errorf("case %q appears in more than one batch", n)
			}
			seen[n] = true
		}
	}
	for name := range inMatrix {
		if !seen[name] {
			t.Errorf("case %q missing from manifest — regenerate (QESPEC_WRITE_MANIFEST=1)", name)
		}
	}
	t.Logf("manifest: %d cases in %d batches (matrix=%d)",
		total, len(m.Batches), len(inMatrix))
}

// TestProvisionManifestWrite regenerates testdata/provision-campaign.json
// — opt-in via QESPEC_WRITE_MANIFEST=1, same pattern as QE_WRITE_GRAPH.
func TestProvisionManifestWrite(t *testing.T) {
	if os.Getenv("QESPEC_WRITE_MANIFEST") != "1" {
		t.Skip("set QESPEC_WRITE_MANIFEST=1 to regenerate the campaign manifest")
	}
	m := buildCampaignManifest(t)
	b, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(campaignManifestPath(), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s (%d cases, %d batches)",
		campaignManifestPath(), m.Cases, len(m.Batches))
}
