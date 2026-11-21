package main

// purposes_golden_test.go — deterministic snapshot of the whole
// purpose catalogue. The map literal in buildPurposes is ~1500 lines
// of command/check/package data; unit tests assert structure (names
// non-empty, severities valid) but cannot see a mutated literal —
// "docker" → "dockee" keeps every structural check green. The golden
// pins every byte of the contract: packages, services, command run
// strings, check types/expects/repairs, env names, platforms and
// resource floors. Regenerate with UPDATE_QP_GOLDEN=1 after an
// intentional catalogue change.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type purposeGoldenEntry struct {
	Desc      string        `json:"desc"`
	Packages  []string      `json:"packages"`
	Services  []string      `json:"services"`
	Commands  []ProvCommand `json:"commands"`
	Checks    []VerifyCheck `json:"checks"`
	NeedsEnv  []string      `json:"needsEnv"`
	Platforms []string      `json:"platforms"`
	MinCPUs   int           `json:"minCpus"`
	MinGiB    int           `json:"minGiB"`
}

func TestPurposesGolden(t *testing.T) {
	golden := map[string]purposeGoldenEntry{}
	for name, pu := range purposes {
		golden[name] = purposeGoldenEntry{
			Desc:      pu.desc,
			Packages:  pu.packages,
			Services:  pu.services,
			Commands:  pu.commands,
			Checks:    pu.checks,
			NeedsEnv:  pu.needsEnv,
			Platforms: pu.platforms,
			MinCPUs:   pu.minCPUs,
			MinGiB:    pu.minGiB,
		}
	}
	// encoding/json sorts map keys — output is deterministic.
	out, err := json.MarshalIndent(golden, "", "  ")
	if err != nil {
		t.Fatalf("marshal purposes: %v", err)
	}
	out = append(out, '\n')
	path := filepath.Join("testdata", "purposes.golden.json")
	if os.Getenv("UPDATE_QP_GOLDEN") == "1" {
		if err := os.WriteFile(path, out, 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		t.Log("golden updated")
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with UPDATE_QP_GOLDEN=1 to create): %v", err)
	}
	if string(out) != string(want) {
		t.Fatalf("purposes catalogue drifted from %s — if intentional, regenerate with UPDATE_QP_GOLDEN=1", path)
	}
}
