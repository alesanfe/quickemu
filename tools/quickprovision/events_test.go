package main

// events_test.go — offline tests of events.go/runner surfaces:
// the JSONL emitter, secret redaction, visual fallback, source
// fingerprinting, op cancellation and run-id generation.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- events.go ------------------------------------------------------------------

func TestEmitter(t *testing.T) {
	dir := t.TempDir()
	art := filepath.Join(dir, "art")
	os.MkdirAll(art, 0o755)
	e := newEmitter("run-1", "vm1", dir, art, true)
	e.emit("run.started", map[string]any{"k": 1})
	e.progress("s", "msg")
	if err := e.step("s1", 1, 2, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := e.step("s2", 2, 2, func() error { return fmt.Errorf("boom") }); err == nil {
		t.Fatal("failed step must return error")
	}
	e.close()
	b, err := os.ReadFile(filepath.Join(art, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	// AUT-CON-001: seq 0 is the protocol handshake, run events start at 1.
	if len(lines) != 7 {
		t.Fatalf("events %v", lines)
	}
	var proto, first, last map[string]any
	json.Unmarshal([]byte(lines[0]), &proto)
	json.Unmarshal([]byte(lines[1]), &first)
	json.Unmarshal([]byte(lines[6]), &last)
	if proto["event"] != "protocol" || proto["seq"].(float64) != 0 {
		t.Fatalf("protocol rec %v", proto)
	}
	pd, _ := proto["data"].(map[string]any)
	if pd["name"] != "quickprovision-jsonl" || pd["version"].(float64) != 1 {
		t.Fatalf("protocol data %v", pd)
	}
	if first["seq"].(float64) != 1 || first["event"] != "run.started" || first["run"] != "run-1" {
		t.Fatalf("rec %v", first)
	}
	if last["event"] != "step.failed" || last["seq"].(float64) != 6 {
		t.Fatalf("last %v", last)
	}
	// mirrored into the VM event log too.
	if b, _ := os.ReadFile(filepath.Join(dir, "vm1.events.jsonl")); !strings.Contains(string(b), "run.started") {
		t.Fatal("vm event log not mirrored")
	}
	// quiet emitter drops stdout, keeps artifact.
	e2 := newEmitter("r2", "vm2", dir, art, true)
	e2.emit("x", nil)
	e2.close()
}

// AUT-CMD-005/AUT-SEC: the resolved profile secret must never cross
// into the event stream — outputs that echo it get masked; short or
// absent secrets leave text untouched.
func TestRunCtxRedact(t *testing.T) {
	r := &runCtx{p: &Profile{}}
	r.p.Identity.Password = "s3cr3t-passw0rd"
	in := "user s3cr3t-passw0rd logged in\nok"
	got := r.redact(in)
	if strings.Contains(got, "s3cr3t-passw0rd") || !strings.Contains(got, "«redacted»") {
		t.Fatalf("secret leaked: %q", got)
	}
	// No password / too short → passthrough (masking 'a' would shred output).
	r.p.Identity.Password = ""
	if r.redact(in) != in {
		t.Fatal("empty password must not alter output")
	}
	r.p.Identity.Password = "abc"
	if r.redact("abc abc") != "abc abc" {
		t.Fatal("short password must not be masked")
	}
}

// AUT-FRM-002: allow_visual_install swaps a failed unattended
// install for prepare+launch on the visual provider; every other
// case keeps the normal failure path.
func TestTryVisualFallback(t *testing.T) {
	newCtx := func(allow bool, prov provider, conf string) *runCtx {
		p := &Profile{}
		p.Automation.AllowVisualInstall = allow
		r := &runCtx{
			p:        p,
			prov:     prov,
			confPath: conf,
			vmDir:    t.TempDir(),
			vmName:   "vm",
			kp:       &keypair{},
			e:        newEmitter("r", "vm", t.TempDir(), t.TempDir(), true),
		}
		return r
	}
	confWith := func(t *testing.T, body string) string {
		f := filepath.Join(t.TempDir(), "vm.conf")
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return f
	}
	err := errors.New("installer died")

	// Happy path: unattended provider + flag on + install step →
	// visual provider, stale boot keys dropped, tail = prepare+launch.
	conf := confWith(t, "iso=\"x.iso\"\nkernel=\"vmlinuz\"\nboot_args=\"ks.cfg\"\nram=\"1G\"\n")
	r := newCtx(true, providerCtors["debian-preseed"](), conf)
	tail, ok := r.tryVisualFallback("launch-install", err)
	if !ok || len(tail) != 2 || tail[0] != "prepare" || tail[1] != "launch" {
		t.Fatalf("fallback tail = %v ok=%v", tail, ok)
	}
	if !r.prov.interactive() {
		t.Fatal("provider not swapped to visual")
	}
	got, _ := os.ReadFile(conf)
	if strings.Contains(string(got), "kernel=") || strings.Contains(string(got), "boot_args=") {
		t.Fatalf("stale installer keys survived:\n%s", got)
	}
	if !strings.Contains(string(got), "iso=") || !strings.Contains(string(got), "ram=") {
		t.Fatalf("unrelated keys lost:\n%s", got)
	}
	// dropConfKeys also carries iso/fixed_iso (post-install media
	// detach) — iso= above proves it survives: the visual install
	// boots FROM the attached ISO.

	// Flag off → no fallback.
	if _, ok := newCtx(false, providerCtors["debian-preseed"](), conf).tryVisualFallback("launch-install", err); ok {
		t.Fatal("fallback without allow_visual_install")
	}
	// Already-visual provider → no fallback (would loop forever).
	if _, ok := newCtx(true, &visualProvider{}, conf).tryVisualFallback("launch-install", err); ok {
		t.Fatal("fallback on interactive provider")
	}
	// Outside the install phase → no fallback (resolve/prepare/
	// wait-ssh/seal failures keep the normal path).
	for _, step := range []string{"resolve", "prepare", "launch", "await-install-x", "wait-ssh", "seal"} {
		if _, ok := newCtx(true, providerCtors["debian-preseed"](), conf).tryVisualFallback(step, err); ok {
			t.Fatalf("fallback on step %q", step)
		}
	}
	// await-install is in scope too.
	if _, ok := newCtx(true, providerCtors["debian-preseed"](), conf).tryVisualFallback("await-install", err); !ok {
		t.Fatal("await-install should fall back")
	}
}

// AUT-FILE-004: provision file sources are fingerprinted at run
// start; a source swapped before transfer emits SOURCE_CHANGED.
func TestProvisionSourceFingerprint(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(src, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	art := t.TempDir()
	r := &runCtx{
		p:          &Profile{},
		profileDir: dir,
		artDir:     art,
		e:          newEmitter("r", "vm", t.TempDir(), art, true),
	}
	r.p.Provision.Files = append(r.p.Provision.Files, struct {
		Source      string `toml:"source"`
		Destination string `toml:"destination"`
		Mode        string `toml:"mode"`
		Owner       string `toml:"owner"`
	}{Source: "hello.txt", Destination: "/etc/hello.txt"})
	r.snapshotProvisionSources()
	if _, ok := r.srcHash["/etc/hello.txt"]; !ok {
		t.Fatal("snapshot missed the source")
	}
	// Unchanged content → no warning.
	r.warnSourceChanged("/etc/hello.txt", []byte("v1"))
	// Swapped content → SOURCE_CHANGED warning lands in events.jsonl.
	r.warnSourceChanged("/etc/hello.txt", []byte("v2-longer"))
	b, err := os.ReadFile(filepath.Join(art, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "SOURCE_CHANGED") {
		t.Fatalf("no SOURCE_CHANGED in events:\n%s", b)
	}
	if strings.Count(string(b), "SOURCE_CHANGED") != 1 {
		t.Fatal("warning fired for unchanged content too")
	}
}

func TestOpCancelled(t *testing.T) {
	dir := t.TempDir()
	if opCancelled(dir, "nope") {
		t.Fatal("missing entry must not cancel")
	}
	ops := filepath.Join(dir, "ops")
	os.MkdirAll(ops, 0o755)
	os.WriteFile(filepath.Join(ops, "o1.json"), []byte(`{"state":"running"}`), 0o600)
	if opCancelled(dir, "o1") {
		t.Fatal("running must not cancel")
	}
	for _, st := range []string{"cancelRequested", "cancelled"} {
		os.WriteFile(filepath.Join(ops, "o2.json"), []byte(`{"state":"`+st+`"}`), 0o600)
		if !opCancelled(dir, "o2") {
			t.Fatalf("%s must cancel", st)
		}
	}
	os.WriteFile(filepath.Join(ops, "o3.json"), []byte("not json"), 0o600)
	if opCancelled(dir, "o3") {
		t.Fatal("bad json must not cancel")
	}
}

func TestNewRunID(t *testing.T) {
	id := newRunID()
	if len(id) != 15+1+8 {
		t.Fatalf("run id %q", id)
	}
}
