package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The first-boot drive is the zero-config dream and the zero-config
// footgun in one: engage when it shouldn't and every boot reinstalls;
// miss the state and a sealed VM never boots. Pin the gate exactly.
func TestDriveFirstBootProvision(t *testing.T) {
	d := stubTools(t)
	// quickprovision is a sibling outside the quickemu-* set stubTools
	// covers — the drive gates on FindTool resolving it.
	os.WriteFile(filepath.Join(d, "quickprovision"),
		[]byte("#!/bin/sh\nexit 0\n"), 0o755)
	vd := withConf(t, "")
	profilePath := filepath.Join(filepath.Dir(cli.vmConf), "vm1.provision.toml")

	// Seam the pipeline invocation — records args, rc controlled per case.
	var ranWith []string
	runRC := 0
	oldRun := provisionRun
	provisionRun = func(qp, pp, dir string) int {
		ranWith = []string{qp, pp, dir}
		return runRC
	}
	t.Cleanup(func() { provisionRun = oldRun })

	// 1. No profile file → ordinary boot, never drives.
	if rc, driven := driveFirstBootProvision(); driven || rc != 0 {
		t.Fatalf("no profile must not drive: rc=%d driven=%v", rc, driven)
	}

	// 2. Profile present, no state → drives with the right args.
	os.WriteFile(profilePath, []byte("[system]\n"), 0o644)
	if rc, driven := driveFirstBootProvision(); !driven || rc != 0 {
		t.Fatalf("profile + no state must drive: rc=%d driven=%v", rc, driven)
	}
	if len(ranWith) != 3 || ranWith[1] != profilePath || ranWith[2] != cli.vmConf {
		t.Fatalf("drive args = %v, want profile+confPath", ranWith)
	}

	// 3. Failure rc propagates — the launch must NOT continue into a
	// normal boot over a half-installed disk.
	ranWith = nil
	runRC = 4
	if rc, driven := driveFirstBootProvision(); !driven || rc != 4 {
		t.Fatalf("failure must propagate rc: rc=%d driven=%v", rc, driven)
	}
	runRC = 0

	// 4. Completed state suppresses the drive — the sealed VM boots.
	os.MkdirAll(filepath.Join(vd, ".quickprovision"), 0o755)
	os.WriteFile(filepath.Join(vd, ".quickprovision", "state.json"),
		[]byte(`{"status":"completed"}`), 0o644)
	ranWith = nil
	if rc, driven := driveFirstBootProvision(); driven || rc != 0 {
		t.Fatalf("completed state must boot normally: rc=%d driven=%v", rc, driven)
	}
	if ranWith != nil {
		t.Fatal("completed state still invoked the pipeline")
	}

	// 5. Non-completed state re-drives — resume picks up the delta.
	os.WriteFile(filepath.Join(vd, ".quickprovision", "state.json"),
		[]byte(`{"status":"failed"}`), 0o644)
	ranWith = nil
	if _, driven := driveFirstBootProvision(); !driven {
		t.Fatal("failed state must re-drive (resume covers the delta)")
	}

	// 6. QE_PROVISION=off is the interactive-boot escape hatch.
	t.Setenv("QE_PROVISION", "off")
	ranWith = nil
	if _, driven := driveFirstBootProvision(); driven {
		t.Fatal("QE_PROVISION=off must suppress the drive")
	}
}

// The state reader trusts only an explicit completed verdict —
// missing and corrupt files both mean "never finished".
func TestProvisionCompleted(t *testing.T) {
	dir := t.TempDir()
	if provisionCompleted(dir) {
		t.Fatal("missing state must not read completed")
	}
	os.MkdirAll(filepath.Join(dir, ".quickprovision"), 0o755)
	sf := filepath.Join(dir, ".quickprovision", "state.json")
	os.WriteFile(sf, []byte("not json"), 0o644)
	if provisionCompleted(dir) {
		t.Fatal("corrupt state must not read completed")
	}
	os.WriteFile(sf, []byte(`{"status":"running"}`), 0o644)
	if provisionCompleted(dir) {
		t.Fatal("in-flight state must not read completed")
	}
	os.WriteFile(sf, []byte(`{"status":"completed"}`), 0o644)
	if !provisionCompleted(dir) {
		t.Fatal("completed state must read completed")
	}
}
