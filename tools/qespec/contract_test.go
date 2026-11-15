package qespec

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ---- contract/download_adapters_spec.sh ----
// Source audits: the download path must carry web_get hardening.

func TestContractDownloadAdapters(t *testing.T) {
	src := SourceTree(t, "tools/quickget-vm")
	http := SourceTree(t, "tools/qelib")

	for _, tc := range []struct {
		name string
		src  string
		pats []string
	}{
		{"resume+retry", src, []string{"Range", "bytes=%d-"}},
		{"bounded timeouts", http, []string{"ResponseHeaderTimeout", "DialContext"}},
		{"zsync adapter", src, []string{"zsync"}},
		{"bounded redirects", http, []string{"too many redirects"}},
		{"atomic staging", src, []string{".part", "os.Rename"}},
	} {
		for _, p := range tc.pats {
			if !strings.Contains(tc.src, p) {
				t.Errorf("%s: pattern %q absent", tc.name, p)
			}
		}
	}
	if !strings.Contains(src, "attempt <= 3") && !strings.Contains(src, "attempt <=3") {
		t.Error("download retry bound absent")
	}
	if !strings.Contains(SourceFile(t, "tools/quickget-vm/ubuntu.go"), "zsyncGet") {
		t.Error("zsyncGet missing")
	}
	if !strings.Contains(src, "qelib.DLClient") {
		t.Error("DLClient not used by quickget-vm")
	}
}

// ---- contract/platform_matrix_spec.sh ----

func TestPlatformMatrix(t *testing.T) {
	switch runtime.GOARCH {
	case "amd64", "arm64":
	default:
		t.Fatalf("unsupported host arch %s", runtime.GOARCH)
	}
	for _, f := range []string{"catalog/data/catalog.json", "catalog/data/info.json"} {
		if _, err := os.Stat(filepath.Join(Root(), f)); err != nil {
			t.Fatalf("missing %s", f)
		}
	}
	// Editions output must be single-line, CR-free (jq.exe regression).
	out := Run(t, "quickget-catalog", nil, "editions", "alma")
	if !out.OK() {
		t.Fatalf("editions alma rc=%d", out.Code)
	}
	if strings.ContainsAny(out.Stdout, "\r") {
		t.Error("CR in editions output")
	}
	out.Contains(t, "boot minimal dvd")
}

// ---- contract/property_invariants_spec.sh ----

func TestPropertyInvariants(t *testing.T) {
	// Allocator invariants against the REAL implementation: `find`
	// must only return ports inside the requested range and must
	// never hand out a port already reserved in the registry. (The
	// previous version asserted these properties over generated
	// random numbers — a tautology that could never fail.)
	reg := t.TempDir()
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		r := Run(t, "quickemu-ports", nil, "find",
			"--registry", reg, "--lo", "49152", "--hi", "49192")
		if !r.OK() {
			t.Fatalf("find failed rc=%d: %s", r.Code, r.Combined())
		}
		p := strings.TrimSpace(r.Stdout)
		n, err := strconv.Atoi(p)
		if err != nil || n < 49152 || n > 49192 {
			t.Fatalf("find returned out-of-range port %q", p)
		}
		if seen[p] {
			t.Fatalf("find handed out reserved port %s", p)
		}
		seen[p] = true
		// Reserve through the tool: the next find must skip it.
		rsv := Run(t, "quickemu-ports", nil, "reserve",
			"--registry", reg, "--port", p,
			"--pid", strconv.Itoa(os.Getpid()))
		if !rsv.OK() {
			t.Fatalf("reserve %s failed rc=%d: %s", p, rsv.Code, rsv.Combined())
		}
	}
	// A fully-reserved range must fail loudly — PORT_RANGE_EXHAUSTED,
	// not a silent wrap or an invented port.
	full := t.TempDir()
	for p := 49152; p <= 49156; p++ {
		rsv := Run(t, "quickemu-ports", nil, "reserve",
			"--registry", full, "--port", strconv.Itoa(p),
			"--pid", strconv.Itoa(os.Getpid()))
		if !rsv.OK() {
			t.Fatalf("reserve %d failed: %s", p, rsv.Combined())
		}
	}
	r := Run(t, "quickemu-ports", nil, "find",
		"--registry", full, "--lo", "49152", "--hi", "49156")
	if r.OK() || !strings.Contains(r.Combined(), "PORT_RANGE_EXHAUSTED") {
		t.Fatalf("exhausted range rc=%d out=%q", r.Code, r.Combined())
	}
	// Realpath confinement must exist in the delete/import plan.
	src := SourceTree(t, "tools/quickemu-vm")
	if !strings.Contains(src, "EvalSymlinks") || !strings.Contains(src, "filepath.Rel") {
		t.Error("path confinement guards absent")
	}
}

// ---- contract/property_spec.sh ----
// Any generated conf either parses or fails cleanly — never hangs.

func TestConfParseProperty(t *testing.T) {
	dir := t.TempDir()
	// QE-004: the seed is recorded and env-overridable so a CI failure
	// can be replayed verbatim — QESPEC_SEED=<n> go test -run
	// TestConfParseProperty reproduces the exact input stream.
	seed := int64(1)
	if s := os.Getenv("QESPEC_SEED"); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			seed = n
		} else {
			t.Fatalf("QESPEC_SEED %q: %v", s, err)
		}
	}
	t.Logf("conf-parse property seed: %d (replay: QESPEC_SEED=%d)", seed, seed)
	rng := rand.New(rand.NewSource(seed))
	alpha := "a-z_"
	vals := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 ._/"
	for i := 0; i < 40; i++ {
		var sb strings.Builder
		for n := 0; n < rng.Intn(20)+1; n++ {
			klen := rng.Intn(12) + 1
			k := make([]byte, klen)
			for j := range k {
				k[j] = alpha[rng.Intn(len(alpha))]
			}
			vlen := rng.Intn(30)
			v := make([]byte, vlen)
			for j := range v {
				v[j] = vals[rng.Intn(len(vals))]
			}
			sb.WriteString(string(k) + "=\"" + string(v) + "\"\n")
		}
		conf := filepath.Join(dir, "c.conf")
		os.WriteFile(conf, []byte(sb.String()), 0o644)
		// Every run must produce a verdict within the timeout —
		// Run() fails the test on timeout.
		Run(t, "quickemu-cli",
			[]RunOpt{Timeout(2 * time.Second)},
			"--vm", conf, "--status")
	}
}

// ---- contract/responses/public_contract_spec.sh ----

func TestPublicContract(t *testing.T) {
	Run(t, "quickemu", nil, "--capabilities").
		Contains(t, `"schemaVersion":1`, `"command":"capabilities"`,
			`"success":true`, `"structuredStatus":true`)

	d := t.TempDir()
	Run(t, "quickemu", []RunOpt{InDir(d)}, "--list-vms", "--format", "json").
		Contains(t, `"command":"vm.list"`, `"data":{"vms":[]}`)

	Write(t, d, "vm1.conf", "guest_os=\"linux\"\ndisk_img=\"v/d.qcow2\"\niso=\"v/i.iso\"\n")
	Run(t, "quickemu", []RunOpt{InDir(d)}, "--vm", "vm1.conf", "--status", "--format", "json").
		Contains(t, `"command":"vm.status"`, `"name":"vm1"`, `"state":"stopped"`, `"pid":null`)

	d2 := t.TempDir()
	Write(t, d2, "vm1.conf", "guest_os=\"linux\"\n")
	Run(t, "quickemu", []RunOpt{InDir(d2)}, "--vm", "vm1.conf", "--delete-plan", "--format", "json").
		Contains(t, `"command":"vm.delete-plan"`, `"vm":"vm1"`, `vm1.conf`)
	if _, err := os.Stat(filepath.Join(d2, "vm1.conf")); err != nil {
		t.Error("delete-plan removed the conf")
	}
}

// ---- contract/schema/schema_conformance_spec.sh ----
// Every JSON emitted must satisfy its schemas/v1/*.schema.json:
// required keys present, no undeclared top-level keys, schemaVersion
// equal to the declared const.

func loadSchema(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(Root(), "schemas", "v1", name))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// envelopeViolations applies the conformance rules to an already
// decoded payload: every schema-required key present, no keys outside
// the declared properties (the emitted surface is pinned even though
// the schema itself allows additive evolution), and schemaVersion
// equal to the declared const when present. Returns human-readable
// violations; empty means conformant.
func envelopeViolations(sch map[string]any, payload map[string]any) []string {
	var out []string
	req, _ := sch["required"].([]any)
	for _, k := range req {
		if _, ok := payload[k.(string)]; !ok {
			out = append(out, fmt.Sprintf("missing required key %q", k))
		}
	}
	declared := map[string]bool{}
	if props, _ := sch["properties"].(map[string]any); props != nil {
		for k := range props {
			declared[k] = true
		}
	}
	for k := range payload {
		if !declared[k] {
			out = append(out, fmt.Sprintf("undeclared key %q emitted", k))
		}
	}
	if props, _ := sch["properties"].(map[string]any); props != nil {
		if sv, ok := props["schemaVersion"].(map[string]any); ok {
			if c, ok := sv["const"]; ok && payload["schemaVersion"] != c {
				out = append(out, fmt.Sprintf("schemaVersion %v != const %v",
					payload["schemaVersion"], c))
			}
		}
	}
	return out
}

func conforms(t *testing.T, schema string, dir string, args ...string) {
	t.Helper()
	r := Run(t, "quickemu", []RunOpt{InDir(dir)}, args...)
	payload := r.JSON(t)
	sch := loadSchema(t, schema)
	for _, v := range envelopeViolations(sch, payload) {
		t.Errorf("%s: %s in %.300s", schema, v, r.Stdout)
	}
}

func TestSchemaConformance(t *testing.T) {
	d := t.TempDir()
	conforms(t, "capabilities.schema.json", d, "--capabilities")
	conforms(t, "vm-list.schema.json", d, "--list-vms", "--format", "json")
	Write(t, d, "vm1.conf", "guest_os=\"linux\"\ndisk_img=\"v/d.qcow2\"\niso=\"v/i.iso\"\n")
	conforms(t, "vm-status.schema.json", d, "--vm", "vm1.conf", "--status", "--format", "json")
	conforms(t, "delete-plan.schema.json", d, "--vm", "vm1.conf", "--delete-plan", "--format", "json")

	d2 := t.TempDir()
	os.MkdirAll(filepath.Join(d2, "v"), 0o755)
	Write(t, d2, "v/d.qcow2", "")
	Write(t, d2, "v/i.iso", "")
	Write(t, d2, "vm1.conf", "guest_os=\"linux\"\ndisk_img=\"v/d.qcow2\"\niso=\"v/i.iso\"\n")
	conforms(t, "execution-plan.schema.json", d2, "--vm", "vm1.conf", "--dry-run", "--format", "json")
}
