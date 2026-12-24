package qespec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// QE-020 batch operations — end-to-end through the real binary: the
// driver must re-enter itself once per VM and aggregate the v1
// envelopes back into a single batch envelope.

type batchEnvelope struct {
	Success bool `json:"success"`
	Data    struct {
		Operation string `json:"operation"`
		Total     int    `json:"total"`
		Succeeded int    `json:"succeeded"`
		Failed    int    `json:"failed"`
		Results   []struct {
			VM      string `json:"vm"`
			Success bool   `json:"success"`
			Code    string `json:"code"`
			Error   string `json:"error"`
		} `json:"results"`
	} `json:"data"`
}

func parseBatchEnv(t *testing.T, out string) batchEnvelope {
	t.Helper()
	var env batchEnvelope
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var probe batchEnvelope
		if json.Unmarshal([]byte(l), &probe) == nil && probe.Data.Operation != "" {
			env = probe
		}
	}
	if env.Data.Operation == "" {
		t.Fatalf("no batch envelope in output:\n%s", out)
	}
	return env
}

// batchVMFixture writes the minimal stopped-VM layout: a legacy-boot
// conf plus its disk stand-in, so no qemu binary is needed for
// status/dry-run coverage.
func batchVMFixture(t *testing.T, root, name string) string {
	t.Helper()
	vm := filepath.Join(root, name)
	if err := os.MkdirAll(vm, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(root, name+".conf")
	Write(t, root, name+".conf",
		"guest_os=\"linux\"\ndisk_img=\""+name+"/disk.qcow2\"\niso=\""+name+"/stub.iso\"\nram=\"256M\"\ndisplay=\"none\"\nboot=\"legacy\"\n")
	Write(t, vm, "disk.qcow2", "x")
	Write(t, vm, "stub.iso", "x")
	return conf
}

func TestBatchStatusAggregates(t *testing.T) {
	root := t.TempDir()
	c1 := batchVMFixture(t, root, "vm-one")
	c2 := batchVMFixture(t, root, "vm-two")

	r := Run(t, "quickemu", dryRunIsolatedOpts(t, root),
		"--batch", "status", "--format", "json", c1, c2)
	if r.Failed() {
		t.Fatalf("rc=%d out:\n%s", r.Code, r.Combined())
	}
	env := parseBatchEnv(t, r.Out())
	if env.Data.Operation != "status" || env.Data.Total != 2 {
		t.Fatalf("envelope = %+v", env.Data)
	}
	if env.Data.Succeeded != 2 || env.Data.Failed != 0 {
		t.Fatalf("counts = %+v", env.Data)
	}
	if env.Data.Results[0].VM != c1 || env.Data.Results[1].VM != c2 {
		t.Fatalf("rows = %+v", env.Data.Results)
	}
}

func TestBatchContinueOnError(t *testing.T) {
	root := t.TempDir()
	good := batchVMFixture(t, root, "vm-ok")
	missing := filepath.Join(root, "vm-ghost.conf")

	r := Run(t, "quickemu", dryRunIsolatedOpts(t, root),
		"--batch", "status", "--format", "json", missing, good)
	// rc 1 with the failure enumerated — never a silent skip, never
	// an abort that drops the remaining VMs.
	if r.Code != 1 {
		t.Fatalf("rc=%d want 1\n%s", r.Code, r.Combined())
	}
	env := parseBatchEnv(t, r.Out())
	if env.Data.Total != 2 || env.Data.Succeeded != 1 || env.Data.Failed != 1 {
		t.Fatalf("counts = %+v", env.Data)
	}
	if env.Data.Results[0].Success {
		t.Fatal("the ghost VM must fail")
	}
	if env.Data.Results[0].Code != "config_not_found" {
		t.Fatalf("ghost row code = %q", env.Data.Results[0].Code)
	}
	if !env.Data.Results[1].Success {
		t.Fatal("the good VM must still run — continue-on-error")
	}
}

func TestBatchValidation(t *testing.T) {
	root := t.TempDir()
	c1 := batchVMFixture(t, root, "vmv")
	opts := dryRunIsolatedOpts(t, root)
	// Unknown operation and missing confs are usage errors (rc 2),
	// and neither may produce a successful batch envelope.
	r := Run(t, "quickemu", opts, "--batch", "defenestrate", "--format", "json", c1)
	if r.Code != 2 {
		t.Fatalf("bad op rc=%d\n%s", r.Code, r.Combined())
	}
	r = Run(t, "quickemu", opts, "--batch", "status", "--format", "json")
	if r.Code != 2 {
		t.Fatalf("no confs rc=%d\n%s", r.Code, r.Combined())
	}
}

func TestBatchHumanOutput(t *testing.T) {
	root := t.TempDir()
	c1 := batchVMFixture(t, root, "vmh")
	r := Run(t, "quickemu", dryRunIsolatedOpts(t, root),
		"--batch", "status", c1)
	if r.Failed() {
		t.Fatalf("rc=%d\n%s", r.Code, r.Combined())
	}
	if !strings.Contains(r.Out(), "Batch status: 1/1 succeeded") {
		t.Fatalf("human summary missing:\n%s", r.Out())
	}
}

func TestBatchDryRunPassthrough(t *testing.T) {
	root := t.TempDir()
	c1 := batchVMFixture(t, root, "vmd")
	reg := filepath.Join(t.TempDir(), "ports")
	opts := append(dryRunIsolatedOpts(t, root), Env("QE_PORT_REGISTRY="+reg))
	r := Run(t, "quickemu", opts,
		"--batch", "start", "--dry-run", "--format", "json", c1)
	if r.Failed() {
		t.Fatalf("dry batch rc=%d\n%s", r.Code, r.Combined())
	}
	env := parseBatchEnv(t, r.Out())
	if !env.Data.Results[0].Success {
		t.Fatalf("dry start row failed: %+v", env.Data.Results[0])
	}
	// The no-write invariant is the whole point of the passthrough:
	// no pidfile, lock or state artifact may appear next to the VM.
	vmdir := filepath.Join(root, "vmd")
	for _, pat := range []string{"*.pid", "*.lock", "*.state.json", "*.ports"} {
		if m, _ := filepath.Glob(filepath.Join(vmdir, pat)); len(m) > 0 {
			t.Fatalf("dry batch wrote %v", m)
		}
	}
	for _, pat := range []string{"*.pid", "*.lock"} {
		if m, _ := filepath.Glob(filepath.Join(root, pat)); len(m) > 0 {
			t.Fatalf("dry batch wrote %v in conf dir", m)
		}
	}
}
