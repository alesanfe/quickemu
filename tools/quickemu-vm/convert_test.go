// convert_test.go — QE-09 standalone disk conversion: validation
// ladder, LUKS/collision refusals, dry-run no-write invariant and a
// real qcow2→raw conversion through qemu-img with the conf repoint.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// errCode extracts the first envelope error code — validation
// assertions target the machine-stable contract, not the prose.
func convertErrCode(t *testing.T, out string) string {
	t.Helper()
	env := decodeDryEnvelope(t, out)
	if env["success"] != false {
		t.Fatalf("expected failure envelope: %v", env)
	}
	errs, _ := env["errors"].([]any)
	if len(errs) == 0 {
		t.Fatalf("no errors in envelope: %v", env)
	}
	code, _ := errs[0].(map[string]any)["code"].(string)
	return code
}

func TestConvertRejectsBadFormat(t *testing.T) {
	parent, dir := mkVM(t, "cvbad")
	out, rc := runTool(t, dryRunEnv(parent, "cvbad"), "convert", dir, "qed2")
	if rc == 0 {
		t.Fatalf("bad format succeeded: %s", out)
	}
	if code := convertErrCode(t, out); code != "INVALID_ARGS" {
		t.Fatalf("code = %q out=%s", code, out)
	}
}

func TestConvertRejectsSameFormat(t *testing.T) {
	parent, dir := mkVM(t, "cvsame")
	out, rc := runTool(t, dryRunEnv(parent, "cvsame"), "convert", dir, "qcow2")
	if rc == 0 {
		t.Fatalf("same-format succeeded: %s", out)
	}
	if code := convertErrCode(t, out); code != "INVALID_ARGS" {
		t.Fatalf("code = %q out=%s", code, out)
	}
	if !strings.Contains(out, "disk-compact") {
		t.Fatalf("the refusal must point at compact: %s", out)
	}
}

func TestConvertRejectsLuks(t *testing.T) {
	parent, dir := mkVM(t, "cvluks")
	disk := filepath.Join(dir, "disk.qcow2")
	if err := os.WriteFile(disk+".key", []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, dryRunEnv(parent, "cvluks"), "convert", dir, "raw")
	if rc == 0 {
		t.Fatalf("LUKS conversion succeeded: %s", out)
	}
	if code := convertErrCode(t, out); code != "CONVERT_LUKS" {
		t.Fatalf("code = %q out=%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "disk.raw")); !os.IsNotExist(err) {
		t.Fatal("LUKS refusal still wrote a target")
	}
}

func TestConvertRejectsExistingTarget(t *testing.T) {
	parent, dir := mkVM(t, "cvexist")
	target := filepath.Join(dir, "disk.raw")
	if err := os.WriteFile(target, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, dryRunEnv(parent, "cvexist"), "convert", dir, "raw")
	if rc == 0 {
		t.Fatalf("collision succeeded: %s", out)
	}
	if code := convertErrCode(t, out); code != "CONVERT_EXISTS" {
		t.Fatalf("code = %q out=%s", code, out)
	}
	// The pre-existing file is never clobbered.
	if b, _ := os.ReadFile(target); string(b) != "occupied" {
		t.Fatal("existing target was clobbered")
	}
}

func TestConvertDryRunDoesNotConvert(t *testing.T) {
	parent, dir := mkVM(t, "cvdry")
	disk := filepath.Join(dir, "disk.qcow2")
	before, err := os.ReadFile(disk)
	if err != nil {
		t.Fatal(err)
	}
	confPath := filepath.Join(parent, "cvdry.conf")
	confBefore, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, dryRunEnv(parent, "cvdry"), "convert", dir, "--dry-run")
	if rc == 0 {
		t.Fatalf("missing target format must fail rc=0 out=%s", out)
	}
	out, rc = runTool(t, dryRunEnv(parent, "cvdry"), "convert", dir, "raw", "--dry-run")
	if rc != 0 {
		t.Fatalf("convert dry rc=%d out=%s", rc, out)
	}
	env := decodeDryEnvelope(t, out)
	data := env["data"].(map[string]any)
	if data["dry"] != true || data["targetFormat"] != "raw" || data["sourceFormat"] != "qcow2" {
		t.Fatalf("plan data: %v", data)
	}
	if data["target"] != filepath.Join(dir, "disk.raw") {
		t.Fatalf("target path: %v", data["target"])
	}
	if data["backingFlattened"] != false {
		t.Fatalf("standalone disk must not report flattening: %v", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "disk.raw")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote the target image")
	}
	after, _ := os.ReadFile(disk)
	if string(before) != string(after) {
		t.Fatal("dry-run modified the disk")
	}
	confAfter, _ := os.ReadFile(confPath)
	if string(confBefore) != string(confAfter) {
		t.Fatal("dry-run rewrote the conf")
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.events.jsonl")); len(matches) != 0 {
		t.Fatalf("dry-run wrote event log: %v", matches)
	}
}

func TestConvertRealQcow2ToRaw(t *testing.T) {
	parent, dir := mkVM(t, "cvreal")
	disk := filepath.Join(dir, "disk.qcow2")
	target := filepath.Join(dir, "disk.raw")
	// QE_VMCONF mirrors production: the CLI always passes it because
	// the sibling-layout conf (name.conf beside name/) cannot be
	// globbed from inside the VM dir.
	env := []string{"QE_VMCONF=" + filepath.Join(parent, "cvreal.conf")}
	out, rc := runTool(t, env, "convert", dir, "raw")
	if rc != 0 {
		t.Fatalf("convert rc=%d out=%s", rc, out)
	}
	// Target exists as a genuine raw image (qemu-img probes raw).
	probe := qemuImgOut(t, "info", "--output=json", target)
	var qi struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal([]byte(probe), &qi); err != nil || qi.Format != "raw" {
		t.Fatalf("target is not raw: %v %s", err, probe)
	}
	// The original survives untouched — the user's rollback.
	if _, err := os.Stat(disk); err != nil {
		t.Fatal("source disk removed")
	}
	// Conf repoint: explicit disk_img keeps its relative spelling with
	// the extension swapped; disk_format was implicit and is appended.
	confPath := filepath.Join(parent, "cvreal.conf")
	b, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `disk_img="cvreal/disk.raw"`) {
		t.Fatalf("conf disk_img not repointed:\n%s", b)
	}
	if !strings.Contains(string(b), `disk_format="raw"`) {
		t.Fatalf("conf disk_format missing:\n%s", b)
	}
	// The event journal records the conversion.
	ev, err := filepath.Glob(filepath.Join(dir, "*.events.jsonl"))
	if err != nil || len(ev) == 0 {
		t.Fatal("no event journal written")
	}
	eb, _ := os.ReadFile(ev[0])
	if !strings.Contains(string(eb), "vm.disk-converted") {
		t.Fatalf("event missing: %s", eb)
	}
}

func TestConvertReportsBackingFlattening(t *testing.T) {
	parent, dir := mkVM(t, "cvchain")
	// Rebuild the disk as a backing-chained overlay.
	disk := filepath.Join(dir, "disk.qcow2")
	os.Remove(disk)
	base := filepath.Join(dir, "base.qcow2")
	mkQcow2(t, base, "")
	mkQcow2(t, disk, base)
	out, rc := runTool(t, dryRunEnv(parent, "cvchain"), "convert", dir, "raw", "--dry-run")
	if rc != 0 {
		t.Fatalf("dry rc=%d out=%s", rc, out)
	}
	data := decodeDryEnvelope(t, out)["data"].(map[string]any)
	if data["backingFlattened"] != true {
		t.Fatalf("chained source must report flattening: %v", data)
	}
}
