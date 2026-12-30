// dryrun_test.go: QE-021 no-write validation plans for destructive VM ops.
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// qemuImgPresenceStub supplies the executable the dry-run planner
// probes for. The probe is presence-only in these paths; real image
// transformations remain covered by tests that require qemu-img.
func qemuImgPresenceStub(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("qemu-img"); err == nil {
		return
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "qemu-img")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func dryRunEnv(parent, name string) []string {
	return []string{
		"OUTPUT_FORMAT=json",
		"QE_VMCONF=" + filepath.Join(parent, name+".conf"),
	}
}

func decodeDryEnvelope(t *testing.T, out string) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal(bytes.TrimSpace([]byte(out)), &env); err != nil {
		t.Fatalf("bad envelope %v: %q", err, out)
	}
	return env
}

func dryData(t *testing.T, out string) map[string]any {
	t.Helper()
	env := decodeDryEnvelope(t, out)
	if env["success"] != true {
		t.Fatalf("dry-run failed: %v", env)
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("missing data: %v", env)
	}
	if data["dry"] != true {
		t.Fatalf("missing dry marker: %v", data)
	}
	return data
}

func TestDeleteDryRunDoesNotDelete(t *testing.T) {
	parent, dir := mkVM(t, "drydel")
	conf := filepath.Join(parent, "drydel.conf")
	out, rc := runTool(t, dryRunEnv(parent, "drydel"), "delete", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("delete dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["vm"] != "drydel" || data["planId"] == "" {
		t.Fatalf("delete plan data: %v", data)
	}
	if len(data["delete"].([]any)) == 0 {
		t.Fatalf("delete plan must enumerate entries: %v", data)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("dry-run removed the VM dir")
	}
	if _, err := os.Stat(conf); err != nil {
		t.Fatal("dry-run removed the VM conf")
	}
}

func TestDeleteDryRunMissingDirReportsEmptyPlanID(t *testing.T) {
	parent := t.TempDir()
	missing := filepath.Join(parent, "missingvm")
	out, rc := runTool(t, dryRunEnv(parent, "missingvm"), "delete", missing, "--dry-run")
	if rc != 0 {
		t.Fatalf("missing-dir delete dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	planID, _ := data["planId"].(string)
	if data["noop"] != true || !strings.HasPrefix(planID, "sha256:") {
		t.Fatalf("missing-dir delete plan data: %v", data)
	}
	if got := data["delete"].([]any); len(got) != 0 {
		t.Fatalf("missing-dir delete list: %v", got)
	}
}

func TestDeleteDiskDryRunDoesNotDelete(t *testing.T) {
	parent, dir := mkVM(t, "drydisk")
	disk := filepath.Join(dir, "disk.qcow2")
	out, rc := runTool(t, dryRunEnv(parent, "drydisk"),
		"delete-disk", dir, filepath.Join(dir, "missing.pid"), "--dry-run")
	if rc != 0 {
		t.Fatalf("delete-disk dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if len(data["delete"].([]any)) == 0 {
		t.Fatalf("delete-disk plan must enumerate targets: %v", data)
	}
	if _, err := os.Stat(disk); err != nil {
		t.Fatal("dry-run removed the disk")
	}
}

func TestResizeDryRunDoesNotResize(t *testing.T) {
	parent, dir := mkVM(t, "dryresize")
	disk := filepath.Join(dir, "disk.qcow2")
	out, rc := runTool(t, dryRunEnv(parent, "dryresize"), "resize", dir, "2M", "--dry-run")
	if rc != 0 {
		t.Fatalf("resize dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["disk"] != disk || data["size"] != "2M" {
		t.Fatalf("resize plan data: %v", data)
	}
	var info struct {
		VirtualSize int64 `json:"virtual-size"`
	}
	if err := json.Unmarshal([]byte(qemuImgOut(t, "info", "--output=json", disk)), &info); err != nil {
		t.Fatal(err)
	}
	if info.VirtualSize != 1048576 {
		t.Fatalf("dry-run changed virtual size to %d", info.VirtualSize)
	}
}

func TestExportDryRunDoesNotWriteArchiveOrJournal(t *testing.T) {
	parent, dir := mkVM(t, "dryexport")
	outPath := filepath.Join(t.TempDir(), "dryexport.quickvm.tar.gz")
	out, rc := runTool(t, dryRunEnv(parent, "dryexport"), "export", dir, outPath, "--dry-run")
	if rc != 0 {
		t.Fatalf("export dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["export"] != outPath || data["memberCount"].(float64) == 0 {
		t.Fatalf("export plan data: %v", data)
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote archive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ops")); !os.IsNotExist(err) {
		t.Fatalf("dry-run created op journal: %v", err)
	}
}

func TestSnapshotPolicyDryRunEnvelopeIsCleanJSON(t *testing.T) {
	parent, dir := mkVM(t, "drypol")
	conf := filepath.Join(parent, "drypol.conf")
	b, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, append(b, []byte("snapshot_auto=\"hourly:2\"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, dryRunEnv(parent, "drypol"), "snapshot-policy", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("snapshot-policy dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["create"] == nil || data["delete"] == nil {
		t.Fatalf("snapshot-policy plan data: %v", data)
	}
}

func TestSnapshotPolicyDryRunOffStillReportsDryPlan(t *testing.T) {
	parent, dir := mkVM(t, "drypoloff")
	out, rc := runTool(t, dryRunEnv(parent, "drypoloff"), "snapshot-policy", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("snapshot-policy off dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["policy"] != "off" || data["create"] == nil || data["delete"] == nil {
		t.Fatalf("off-policy dry data: %v", data)
	}
}

func TestExportDryRunRejectsDirectoryDestination(t *testing.T) {
	parent, dir := mkVM(t, "dryexportdir")
	outDir := t.TempDir()
	out, rc := runTool(t, dryRunEnv(parent, "dryexportdir"), "export", dir, outDir, "--dry-run")
	if rc == 0 {
		t.Fatalf("directory destination dry-run succeeded: %s", out)
	}
	env := decodeDryEnvelope(t, out)
	errs := env["errors"].([]any)
	if len(errs) == 0 || errs[0].(map[string]any)["code"] != "EXPORT_FAILED" {
		t.Fatalf("expected EXPORT_FAILED: %v", env)
	}
}

func TestCloneDryRunDoesNotCreateDestination(t *testing.T) {
	parent, dir := mkVM(t, "dryclone")
	cloneDir := filepath.Join(parent, "dryclone-copy")
	cloneConf := filepath.Join(parent, "dryclone-copy.conf")
	out, rc := runTool(t, dryRunEnv(parent, "dryclone"), "clone", dir, "dryclone-copy", "--dry-run")
	if rc != 0 {
		t.Fatalf("clone dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["clone"] != cloneDir || data["mode"] != "linked" {
		t.Fatalf("clone plan data: %v", data)
	}
	if _, err := os.Stat(cloneDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run created clone dir: %v", err)
	}
	if _, err := os.Stat(cloneConf); !os.IsNotExist(err) {
		t.Fatalf("dry-run created clone conf: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.events.jsonl")); len(matches) != 0 {
		t.Fatalf("dry-run wrote event log: %v", matches)
	}
}

func TestResizeDryRunRejectsInvalidOrShrinkingSize(t *testing.T) {
	for _, tc := range []struct {
		name string
		size string
	}{
		{"shrink", "512K"},
		{"qcow2-granularity", "1048577"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, dir := mkVM(t, "drybadresize"+tc.name)
			out, rc := runTool(t, dryRunEnv(parent, "drybadresize"+tc.name), "resize", dir, tc.size, "--dry-run")
			if rc == 0 {
				t.Fatalf("invalid resize dry-run succeeded: %s", out)
			}
			env := decodeDryEnvelope(t, out)
			errs := env["errors"].([]any)
			if len(errs) == 0 || errs[0].(map[string]any)["code"] != "INVALID_ARGS" {
				t.Fatalf("expected INVALID_ARGS: %v", env)
			}
		})
	}
}

func TestResizeDryRunAcceptsQcow2SectorGranularity(t *testing.T) {
	parent, dir := mkVM(t, "drysectorresize")
	out, rc := runTool(t, dryRunEnv(parent, "drysectorresize"), "resize", dir, "1049088", "--dry-run")
	if rc != 0 {
		t.Fatalf("512-multiple resize dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["targetBytes"].(float64) != 1049088 {
		t.Fatalf("targetBytes: %v", data)
	}
}

func TestParseQemuResizeSize(t *testing.T) {
	const mib = int64(1048576)
	for _, tc := range []struct {
		spec    string
		want    int64
		wantErr bool
	}{
		{"2M", 2 * mib, false},
		{"1.5M", 1536 * 1024, false},
		{"+512K", mib + 512*1024, false},
		{"1g", 1 << 30, false},
		{"0.5G", 1 << 29, false},
		{"0x2M", 2 * mib, false},
		{"0x2e", 0, true},               // hexadecimal digit e, not an exabyte suffix; also a shrink here
		{"0x100000B", 0x100000b, false}, // hexadecimal digit b, not a byte suffix
		{"1048576.", mib, false},
		{"1048576.0", mib, false},
		{"1.M", mib, false},    // qemu-img permits an empty fraction after the dot
		{"1048576.5", 0, true}, // fractional bytes need a binary-scale suffix
		{"9223372036854775808", 0, true},
		{"8E", 0, true},    // 2^63 bytes: first value outside signed int64
		{"512K", 0, true},  // shrink: quickemu does not pass --shrink
		{"-512K", 0, true}, // shrink: quickemu does not pass --shrink
		{"abc", 0, true},   // malformed
		{"1MiB", 0, true},  // qemu-img accepts single-letter suffixes
		{"2MB", 0, true},   // B is a byte suffix in its own right, not a suffix terminator
		{"2M ", 0, true},   // qemu-img skips leading but not trailing whitespace
		{".5G", 0, true},   // qemu-img requires a digit before the decimal point
		{"1e6", 0, true},   // qemu-img sizes do not use exponent notation
		{"", 0, true},      // empty
	} {
		got, err := parseQemuResizeSize(tc.spec, mib)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s: err=%v wantErr=%v", tc.spec, err, tc.wantErr)
		}
		if err == nil && got != tc.want {
			t.Fatalf("%s: got %d want %d", tc.spec, got, tc.want)
		}
	}
	for _, spec := range []string{"2B", " 2B"} {
		got, err := parseQemuResizeSize(spec, 1)
		if err != nil || got != 2 {
			t.Fatalf("%s: got %d err=%v, want byte-suffix size 2", spec, got, err)
		}
	}
	got, err := parseQemuResizeSize("0x2e", 1)
	if err != nil || got != 46 {
		t.Fatalf("0x2e: got %d err=%v, want hexadecimal 46 bytes", got, err)
	}
	for _, spec := range []string{"1.5", "1.5B", "1.0000001", "1.0000001B"} {
		if got, err := parseQemuResizeSize(spec, 1); err == nil {
			t.Fatalf("%s: got %d, want fractional-byte rejection", spec, got)
		}
	}
	for _, tc := range []struct {
		spec string
		want int64
	}{
		{"1.00048828125K", 1025}, // exactly 1024.5 bytes: rounds half up
		{"1.00146484375K", 1026}, // exactly 1025.5 bytes: rounds half up
		{"1.0000004M", 1048576},  // fractional MiB rounds to nearest byte
		{"1.0000005M", 1048577},  // fractional MiB rounds to nearest byte
		{"++512K", 1 + 512*1024}, // resize strips one sign; strtoull accepts the next plus
		{"+ 512K", 1 + 512*1024}, // the sign may be separated from the number by whitespace
		{" +2K", 2048},           // whitespace first: plus is absolute syntax, not relative mode
		{"+ +1K", 1 + 1024},      // same rule after the stripped relative sign
	} {
		if got, err := parseQemuResizeSize(tc.spec, 1); err != nil || got != tc.want {
			t.Fatalf("%s: got %d err=%v, want %d", tc.spec, got, err, tc.want)
		}
	}
	if got, err := parseQemuResizeSize(" -2K", 1); err == nil {
		t.Fatalf("whitespace-prefixed negative size parsed as %d, want rejection", got)
	}
	const maxInt64 = int64(9223372036854775807)
	for _, spec := range []string{"9223372036854775807", "0x7fffffffffffffff"} {
		if got, err := parseQemuResizeSize(spec, maxInt64); err != nil || got != maxInt64 {
			t.Fatalf("%s: got %d err=%v, want exact int64 maximum", spec, got, err)
		}
	}
	for _, spec := range []string{"0x8000000000000000", "0xffffffffffffffff"} {
		if got, err := parseQemuResizeSize(spec, maxInt64); err == nil {
			t.Fatalf("%s: got %d, want int64 overflow rejection", spec, got)
		}
	}
	for _, spec := range []string{"1.0", "1.0000000", "1.0B"} {
		if got, err := parseQemuResizeSize(spec, 1); err != nil || got != 1 {
			t.Fatalf("%s: got %d err=%v, want integral byte size 1", spec, got, err)
		}
	}
}

func TestParseQemuResizeSizeVersionedSyntax(t *testing.T) {
	for _, tc := range []struct {
		major, minor int
		want         qemuSizeSyntax
	}{
		{6, 2, qemuSizeSyntaxLegacy},
		{7, 4, qemuSizeSyntaxLegacy},
		{8, 0, qemuSizeSyntax80},
		{8, 1, qemuSizeSyntax81},
		{9, 2, qemuSizeSyntax81},
		{10, 1, qemuSizeSyntax81},
	} {
		if got := qemuSizeSyntaxForVersion(tc.major, tc.minor); got != tc.want {
			t.Fatalf("qemu %d.%d syntax: got %+v want %+v", tc.major, tc.minor, got, tc.want)
		}
	}

	for _, tc := range []struct {
		spec    string
		syn     qemuSizeSyntax
		want    int64
		wantErr bool
	}{
		{".5K", qemuSizeSyntax81, 512, false},
		{" .5K", qemuSizeSyntax81, 512, false},
		{"+.5K", qemuSizeSyntax81, 513, false}, // resize's leading plus is relative mode
		{".5K", qemuSizeSyntax80, 0, true},
		{".5K", qemuSizeSyntaxLegacy, 0, true},
		{".K", qemuSizeSyntax81, 0, true},
		{"0x2M", qemuSizeSyntaxLegacy, 2 * 1024 * 1024, false},
		{"0x2M", qemuSizeSyntax80, 0, true},
		{"0x2M", qemuSizeSyntax81, 0, true},
		{"1." + strings.Repeat("9", 50) + "K", qemuSizeSyntax81, 2048, false},
		{"1." + strings.Repeat("9", 50) + "K", qemuSizeSyntaxLegacy, 0, true},
		{"1." + strings.Repeat("0", 350) + "1B", qemuSizeSyntax81, 0, true},
		{"1." + strings.Repeat("0", 350) + "1K", qemuSizeSyntax81, 1024, false},
		{"1." + strings.Repeat("0", 350) + "1K", qemuSizeSyntaxLegacy, 0, true},
		{"999999999999999999999999.5K", qemuSizeSyntax81, 0, true},
		{"999999999999999999999999.5K", qemuSizeSyntaxLegacy, 0, true},
	} {
		got, err := parseQemuResizeSizeSyntax(tc.spec, 1, tc.syn)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s: err=%v wantErr=%v", tc.spec, err, tc.wantErr)
		}
		if err == nil && got != tc.want {
			t.Fatalf("%s: got %d want %d", tc.spec, got, tc.want)
		}
	}
}

func TestSnapshotVerifyDryRunDoesNotWriteRecoveryArtifacts(t *testing.T) {
	parent, dir := mkVM(t, "drysnapverify")
	if err := os.WriteFile(filepath.Join(dir, "snapshots.json"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, dryRunEnv(parent, "drysnapverify"), "snapshot-verify", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("snapshot-verify dry-run rc=%d out=%s", rc, out)
	}
	env := decodeDryEnvelope(t, out)
	data := env["data"].(map[string]any)
	if data["dry"] != true || data["verified"] != true {
		t.Fatalf("snapshot-verify dry data: %v", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "snapshots.json.corrupt")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote corrupt-metadata preservation copy: %v", err)
	}
}

func TestUnsupportedMutationDryRunFailsClosed(t *testing.T) {
	// The fail-closed policy guards FUTURE mutating ops added without a
	// plan representation — the current surface is fully covered, so a
	// synthetic op exercises the rejection path. The end-to-end binary
	// path is pinned by disk-check --repair below, the one permanently
	// unsupported mutation.
	mutatingVMOps["test-synthetic-mutation"] = true
	defer delete(mutatingVMOps, "test-synthetic-mutation")
	if !dryRunUnsupported("test-synthetic-mutation", []string{"test-synthetic-mutation", "x"}) {
		t.Fatal("synthetic mutating op must be rejected in dry-run")
	}
	if dryRunUnsupported("delete", []string{"delete", "x"}) {
		t.Fatal("capable op must not be rejected in dry-run")
	}
}

func TestDiskRepairDryRunFailsClosed(t *testing.T) {
	parent, dir := mkVM(t, "dryrepair")
	out, rc := runTool(t, dryRunEnv(parent, "dryrepair"), "disk-check", dir, "--repair", "--dry-run")
	if rc == 0 {
		t.Fatalf("repair dry-run succeeded: %s", out)
	}
	if !strings.Contains(out, "DRY_RUN_UNSUPPORTED") {
		t.Fatalf("expected fail-closed error: %s", out)
	}
}

func TestRenameDryRunDoesNotRename(t *testing.T) {
	parent, dir := mkVM(t, "dryrename")
	conf := filepath.Join(parent, "dryrename.conf")
	out, rc := runTool(t, dryRunEnv(parent, "dryrename"), "rename", dir, "dryrename-new", "--dry-run")
	if rc != 0 {
		t.Fatalf("rename dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["vm"] != "dryrename" || data["newName"] != "dryrename-new" {
		t.Fatalf("rename plan data: %v", data)
	}
	if data["targetDir"] != filepath.Join(parent, "dryrename-new") ||
		data["targetConf"] != filepath.Join(parent, "dryrename-new.conf") {
		t.Fatalf("rename plan targets: %v", data)
	}
	if data["confRewrite"] != true {
		t.Fatalf("rename plan must announce the conf rewrite: %v", data)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("dry-run moved the VM dir")
	}
	if _, err := os.Stat(conf); err != nil {
		t.Fatal("dry-run renamed the conf")
	}
	if _, err := os.Stat(filepath.Join(parent, "dryrename-new")); !os.IsNotExist(err) {
		t.Fatal("dry-run created the target dir")
	}
	if _, err := os.Stat(filepath.Join(parent, "dryrename-new.conf")); !os.IsNotExist(err) {
		t.Fatal("dry-run created the target conf")
	}
}

func TestMoveDryRunDoesNotMove(t *testing.T) {
	parent, dir := mkVM(t, "drymove")
	conf := filepath.Join(parent, "drymove.conf")
	dest := t.TempDir()
	out, rc := runTool(t, dryRunEnv(parent, "drymove"), "move", dir, dest, "--dry-run")
	if rc != 0 {
		t.Fatalf("move dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["vm"] != "drymove" || data["dest"] != dest {
		t.Fatalf("move plan data: %v", data)
	}
	if data["targetDir"] != filepath.Join(dest, "drymove") ||
		data["targetConf"] != filepath.Join(dest, "drymove.conf") {
		t.Fatalf("move plan targets: %v", data)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("dry-run moved the VM dir")
	}
	if _, err := os.Stat(conf); err != nil {
		t.Fatal("dry-run moved the conf")
	}
	if ents, err := os.ReadDir(dest); err != nil || len(ents) != 0 {
		t.Fatalf("dry-run populated the destination: %v %v", ents, err)
	}
}

func TestLinkedCloneDryRunDoesNotCreate(t *testing.T) {
	parent, dir := mkVM(t, "drylinked")
	src := filepath.Join(dir, "disk.qcow2")
	dst := filepath.Join(t.TempDir(), "linked.qcow2")
	out, rc := runTool(t, dryRunEnv(parent, "drylinked"), "linked-clone", dir, src, dst, "--dry-run")
	if rc != 0 {
		t.Fatalf("linked-clone dry rc=%d out=%s", rc, out)
	}
	env := decodeDryEnvelope(t, out)
	if env["success"] != true {
		t.Fatalf("linked-clone dry failed: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["source"] != src || data["linkedClone"] != dst || data["overwrite"] != false {
		t.Fatalf("linked-clone plan data: %v", data)
	}
	if data["dry"] != true {
		t.Fatalf("missing dry marker: %v", data)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("dry-run created the linked clone")
	}
}

func TestResizeCommitDryRunDoesNotCommit(t *testing.T) {
	parent, dir := mkVM(t, "drycommit")
	base := filepath.Join(dir, "base.qcow2")
	mkQcow2(t, base, "")
	disk := filepath.Join(dir, "disk.qcow2")
	if err := os.Remove(disk); err != nil {
		t.Fatal(err)
	}
	mkQcow2(t, disk, base)
	before, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, dryRunEnv(parent, "drycommit"), "resize-commit", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("resize-commit dry rc=%d out=%s", rc, out)
	}
	env := decodeDryEnvelope(t, out)
	if env["success"] != true {
		t.Fatalf("resize-commit dry failed: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["disk"] != disk || data["backingFile"] != base || data["dry"] != true {
		t.Fatalf("resize-commit plan data: %v", data)
	}
	after, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("dry-run wrote into the backing file")
	}
}

func TestResizeCommitDryRunRejectsBackinglessDisk(t *testing.T) {
	parent, dir := mkVM(t, "drycommitnone")
	out, rc := runTool(t, dryRunEnv(parent, "drycommitnone"), "resize-commit", dir, "--dry-run")
	if rc == 0 {
		t.Fatalf("backingless resize-commit dry-run succeeded: %s", out)
	}
	env := decodeDryEnvelope(t, out)
	errs := env["errors"].([]any)
	if len(errs) == 0 || errs[0].(map[string]any)["code"] != "NO_BACKING" {
		t.Fatalf("expected NO_BACKING: %v", env)
	}
}

func TestCompactDryRunDoesNotCompact(t *testing.T) {
	parent, dir := mkVM(t, "drycompact")
	disk := filepath.Join(dir, "disk.qcow2")
	before, err := os.ReadFile(disk)
	if err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, dryRunEnv(parent, "drycompact"), "compact", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("compact dry rc=%d out=%s", rc, out)
	}
	env := decodeDryEnvelope(t, out)
	if env["success"] != true {
		t.Fatalf("compact dry failed: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["disk"] != disk || data["dry"] != true || data["tempFile"] != disk+".compact" {
		t.Fatalf("compact plan data: %v", data)
	}
	if _, err := os.Stat(disk + ".compact"); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote the compact temp file")
	}
	after, err := os.ReadFile(disk)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("dry-run modified the disk")
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.events.jsonl")); len(matches) != 0 {
		t.Fatalf("dry-run wrote event log: %v", matches)
	}
}

func TestRekeyDryRunDoesNotRekey(t *testing.T) {
	qemuImgPresenceStub(t)
	root := t.TempDir()
	dir := filepath.Join(root, "vm1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(root, "vm1.conf")
	if err := os.WriteFile(conf,
		[]byte("guest_os=\"linux\"\ndisk_img=\"vm1/disk.qcow2\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(dir, "disk.qcow2")
	key := disk + ".key"
	os.WriteFile(disk, []byte("old-image"), 0o644)
	os.WriteFile(key, []byte("oldpass\n"), 0o600)
	out, rc := runTool(t, []string{"OUTPUT_FORMAT=json", "QE_VMCONF=" + conf},
		"rekey", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("rekey dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["disk"] != disk || data["key"] != key {
		t.Fatalf("rekey plan data: %v", data)
	}
	kb, _ := os.ReadFile(key)
	if string(kb) != "oldpass\n" {
		t.Fatal("dry-run rotated the key")
	}
	db, _ := os.ReadFile(disk)
	if string(db) != "old-image" {
		t.Fatal("dry-run rewrote the image")
	}
	for _, leftover := range []string{
		disk + ".rekey", disk + ".old", key + ".old", key + ".new",
	} {
		if _, err := os.Stat(leftover); err == nil {
			t.Fatalf("dry-run left %s behind", leftover)
		}
	}
}

func TestBackupDryRunDoesNotWriteBackup(t *testing.T) {
	parent, dir := mkVM(t, "drybackup")
	out, rc := runTool(t, dryRunEnv(parent, "drybackup"), "backup", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("backup dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	exportPath, _ := data["export"].(string)
	if !strings.HasPrefix(exportPath, filepath.Join(dir, "backups")) {
		t.Fatalf("backup target outside the backups dir: %v", data)
	}
	if data["memberCount"].(float64) == 0 {
		t.Fatalf("backup plan must enumerate members: %v", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups")); !os.IsNotExist(err) {
		t.Fatal("dry-run created the backups dir")
	}
	if _, err := os.Stat(filepath.Join(dir, "ops")); !os.IsNotExist(err) {
		t.Fatal("dry-run created the op journal")
	}
}

func TestBackupPruneDryRunDoesNotPrune(t *testing.T) {
	parent, dir := mkVM(t, "dryprune")
	bdir := backupDir(dir)
	if err := os.MkdirAll(bdir, 0o755); err != nil {
		t.Fatal(err)
	}
	var files []string
	for i, tag := range []string{"20250101T000000Z", "20250102T000000Z", "20250103T000000Z"} {
		f := filepath.Join(bdir, tag+"-dryprune.quickvm.tar.gz")
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := time.Date(2025, 1, 1+i, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(f, mt, mt); err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	out, rc := runTool(t, dryRunEnv(parent, "dryprune"), "backup-prune", dir, "1", "--dry-run")
	if rc != 0 {
		t.Fatalf("backup-prune dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	pruned := data["wouldPrune"].([]any)
	kept := data["wouldKeep"].([]any)
	if len(pruned) != 2 || len(kept) != 1 {
		t.Fatalf("prune plan split: %v", data)
	}
	if kept[0] != files[2] {
		t.Fatalf("newest backup must be kept: %v", data)
	}
	for _, f := range files {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("dry-run pruned %s", f)
		}
	}
}

func exportFixture(t *testing.T, parent, dir, name string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), name+".quickvm.tar.gz")
	o, rc := runTool(t, nil, "export", dir, out)
	if rc != 0 {
		t.Fatalf("export fixture rc=%d %s", rc, o)
	}
	return out
}

func TestImportDryRunDoesNotExtract(t *testing.T) {
	parent, dir := mkVM(t, "dryimportsrc")
	archive := exportFixture(t, parent, dir, "dryimportsrc")
	dest := t.TempDir()
	out, rc := runToolIn(t, []string{"OUTPUT_FORMAT=json"}, dest,
		"import", dir, archive, "--dry-run")
	if rc != 0 {
		t.Fatalf("import dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["import"] != "dryimportsrc" || data["memberCount"].(float64) == 0 {
		t.Fatalf("import plan data: %v", data)
	}
	if data["wouldVerify"] != true {
		t.Fatalf("import plan must announce verification: %v", data)
	}
	if ents, err := os.ReadDir(dest); err != nil || len(ents) != 0 {
		t.Fatalf("dry-run populated the import destination: %v %v", ents, err)
	}
}

func TestBackupRestoreDryRunDoesNotExtract(t *testing.T) {
	parent, dir := mkVM(t, "dryrestoresrc")
	archive := exportFixture(t, parent, dir, "dryrestoresrc")
	dest := t.TempDir()
	out, rc := runToolIn(t, []string{"OUTPUT_FORMAT=json"}, dest,
		"backup-restore", dir, archive, dest, "--dry-run")
	if rc != 0 {
		t.Fatalf("backup-restore dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["import"] != "dryrestoresrc" {
		t.Fatalf("backup-restore plan data: %v", data)
	}
	if ents, err := os.ReadDir(dest); err != nil || len(ents) != 0 {
		t.Fatalf("dry-run populated the restore destination: %v %v", ents, err)
	}
}

func TestBackupRestoreDryRunRejectsCorruptArchive(t *testing.T) {
	_, dir := mkVM(t, "dryrestcorrupt")
	bad := filepath.Join(t.TempDir(), "bad.quickvm.tar.gz")
	if err := os.WriteFile(bad, []byte("not a gzip"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, []string{"OUTPUT_FORMAT=json"},
		"backup-restore", dir, bad, t.TempDir(), "--dry-run")
	if rc == 0 {
		t.Fatalf("corrupt backup restore dry-run succeeded: %s", out)
	}
}

func TestOvaExportDryRunDoesNotWrite(t *testing.T) {
	parent, dir := mkVM(t, "dryovaexp")
	outPath := filepath.Join(t.TempDir(), "dryovaexp.ova")
	out, rc := runTool(t, dryRunEnv(parent, "dryovaexp"), "ova-export", dir, outPath, "--dry-run")
	if rc != 0 {
		t.Fatalf("ova-export dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["export"] != outPath || data["vm"] != "dryovaexp" {
		t.Fatalf("ova-export plan data: %v", data)
	}
	if data["sourceDisk"] == "" || data["capacity"] == nil {
		t.Fatalf("ova-export plan must report the disk: %v", data)
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote the OVA")
	}
	if _, err := os.Stat(filepath.Join(dir, "ops")); !os.IsNotExist(err) {
		t.Fatal("dry-run created the op journal")
	}
}

func TestOvaImportDryRunDoesNotExtract(t *testing.T) {
	_, dir := mkVM(t, "dryovaimpctx")
	ova := filepath.Join(t.TempDir(), "ovm.ova")
	writeOvaTar(t, ova, []ovaMember{
		{name: "ovm.ovf", body: testOvf},
		{name: "ovm.mf", body: "SHA256(ovm.ovf)= x\n"},
		{name: "ovm-disk1.vmdk", body: "fakevmdk"},
	})
	dest := t.TempDir()
	out, rc := runTool(t, []string{"OUTPUT_FORMAT=json"},
		"ova-import", dir, ova, dest, "--dry-run")
	if rc != 0 {
		t.Fatalf("ova-import dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["import"] != "ovm" || data["disk"] != "ovm-disk1.vmdk" {
		t.Fatalf("ova-import plan data: %v", data)
	}
	conf, _ := data["conf"].([]any)
	if len(conf) == 0 {
		t.Fatalf("ova-import plan must preview the conf: %v", data)
	}
	if data["wouldVerifyManifest"] != true {
		t.Fatalf("ova-import plan must announce the manifest check: %v", data)
	}
	if ents, err := os.ReadDir(dest); err != nil || len(ents) != 0 {
		t.Fatalf("dry-run populated the import destination: %v %v", ents, err)
	}
}

func TestAutostartDryRunDoesNotWriteUnit(t *testing.T) {
	parent, dir := mkVM(t, "dryauto")
	home := t.TempDir()
	env := append(dryRunEnv(parent, "dryauto"),
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"))
	out, rc := runTool(t, env, "autostart", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("autostart dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	unit, _ := data["unit"].(string)
	if !strings.HasSuffix(unit, "quickemu-dryauto.service") {
		t.Fatalf("autostart plan data: %v", data)
	}
	if _, err := os.Stat(unit); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote the systemd unit")
	}
	if _, err := os.Stat(filepath.Dir(unit)); !os.IsNotExist(err) {
		t.Fatal("dry-run created the systemd user dir")
	}
}

func TestShortcutDryRunDoesNotWrite(t *testing.T) {
	parent, dir := mkVM(t, "dryshortcut")
	home := t.TempDir()
	env := append(dryRunEnv(parent, "dryshortcut"),
		"HOME="+home,
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"))
	out, rc := runTool(t, env, "shortcut", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("shortcut dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	file, _ := data["shortcut"].(string)
	if !strings.HasSuffix(file, "dryshortcut.desktop") {
		t.Fatalf("shortcut plan data: %v", data)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote the desktop shortcut")
	}
}

func TestShortcutDeleteDryRunDoesNotDelete(t *testing.T) {
	parent, dir := mkVM(t, "dryshortcutdel")
	home := t.TempDir()
	appdir := filepath.Join(home, ".local", "share", "applications")
	if err := os.MkdirAll(appdir, 0o755); err != nil {
		t.Fatal(err)
	}
	desk := filepath.Join(appdir, "dryshortcutdel.desktop")
	if err := os.WriteFile(desk, []byte("[Desktop Entry]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(dryRunEnv(parent, "dryshortcutdel"),
		"HOME="+home,
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"))
	out, rc := runTool(t, env, "shortcut-delete", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("shortcut-delete dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["exists"] != true {
		t.Fatalf("shortcut-delete must report the existing file: %v", data)
	}
	if _, err := os.Stat(desk); err != nil {
		t.Fatal("dry-run removed the desktop shortcut")
	}
}

func TestTrashEmptyDryRunDoesNotEmpty(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".local", "share", "quickemu", "trash")
	slot := filepath.Join(root, "20250101T000000Z-oldvm")
	if err := os.MkdirAll(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"OUTPUT_FORMAT=json",
		"HOME=" + home,
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share")}
	out, rc := runTool(t, env, "trash-empty", t.TempDir(), "--dry-run")
	if rc != 0 {
		t.Fatalf("trash-empty dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["slotCount"].(float64) != 1 {
		t.Fatalf("trash-empty plan data: %v", data)
	}
	if _, err := os.Stat(slot); err != nil {
		t.Fatal("dry-run emptied the trash")
	}
}

func TestTrashRestoreDryRunDoesNotRestore(t *testing.T) {
	home := t.TempDir()
	dest := t.TempDir()
	root := filepath.Join(home, ".local", "share", "quickemu", "trash")
	slot := filepath.Join(root, "20250101T000000Z-oldvm")
	vmSub := filepath.Join(slot, "vm")
	if err := os.MkdirAll(filepath.Join(vmSub, "oldvm"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmSub, "oldvm.conf"), []byte("guest_os=\"linux\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	meta := `{"vm":"oldvm","originConfDir":"` + strings.ReplaceAll(dest, "\\", "/") + `"}`
	if err := os.WriteFile(filepath.Join(slot, "trash-meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"OUTPUT_FORMAT=json",
		"HOME=" + home,
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share")}
	out, rc := runToolIn(t, env, dest, "trash-restore", t.TempDir(), "oldvm", "--dry-run")
	if rc != 0 {
		t.Fatalf("trash-restore dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["vm"] != "oldvm" || data["slot"] == "" {
		t.Fatalf("trash-restore plan data: %v", data)
	}
	if _, err := os.Stat(filepath.Join(vmSub, "oldvm.conf")); err != nil {
		t.Fatal("dry-run moved the trashed conf")
	}
	if ents, err := os.ReadDir(dest); err != nil || len(ents) != 0 {
		t.Fatalf("dry-run restored into the destination: %v %v", ents, err)
	}
}

func TestWolDryRunDoesNotSend(t *testing.T) {
	parent, dir := mkVM(t, "drywol")
	conf := filepath.Join(parent, "drywol.conf")
	b, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, append(b,
		[]byte("network=\"bridge\"\nmacaddr=\"52:54:00:11:22:33\"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, dryRunEnv(parent, "drywol"), "wol", dir, "--dry-run")
	if rc != 0 {
		t.Fatalf("wol dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["mac"] != "52:54:00:11:22:33" || data["broadcast"] == "" {
		t.Fatalf("wol plan data: %v", data)
	}
}

func TestSnapshotCreateInternalDryRunDoesNotWrite(t *testing.T) {
	parent, dir := mkVM(t, "drysnapi")
	disk := filepath.Join(dir, "disk.qcow2")
	out, rc := runTool(t, dryRunEnv(parent, "drysnapi"),
		"snapshot-create", dir, "s1", "--dry-run")
	if rc != 0 {
		t.Fatalf("snapshot-create dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["tag"] != "s1" || data["internal"] != true {
		t.Fatalf("create plan data: %v", data)
	}
	if snapTagExists(disk, "s1") {
		t.Fatal("dry-run wrote an internal snapshot into the qcow2 table")
	}
}

func TestSnapshotCreateExternalDryRunDoesNotWrite(t *testing.T) {
	parent, dir := mkVM(t, "drysnape")
	conf := filepath.Join(parent, "drysnape.conf")
	confBefore, _ := os.ReadFile(conf)
	out, rc := runTool(t, dryRunEnv(parent, "drysnape"),
		"snapshot-create", dir, "s1", "--external", "first", "--dry-run")
	if rc != 0 {
		t.Fatalf("external create dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["snapshot"] != "s1" || data["type"] != "external" {
		t.Fatalf("external create plan data: %v", data)
	}
	overlay := filepath.Join(dir, "drysnape-s1.qcow2")
	if _, err := os.Stat(overlay); err == nil {
		t.Fatal("dry-run created the overlay file")
	}
	if len(snapMetaRead(dir)) != 0 {
		t.Fatal("dry-run wrote the snapshot registry")
	}
	confAfter, _ := os.ReadFile(conf)
	if string(confBefore) != string(confAfter) {
		t.Fatal("dry-run repointed the conf")
	}
}

func TestSnapshotDeleteInternalDryRunKeepsSnapshot(t *testing.T) {
	parent, dir := mkVM(t, "drysnapd")
	disk := filepath.Join(dir, "disk.qcow2")
	mkInternalSnap(t, disk, "s1")
	out, rc := runTool(t, dryRunEnv(parent, "drysnapd"),
		"snapshot-delete", dir, "s1", "--dry-run")
	if rc != 0 {
		t.Fatalf("snapshot-delete dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["tag"] != "s1" {
		t.Fatalf("delete plan data: %v", data)
	}
	if !snapTagExists(disk, "s1") {
		t.Fatal("dry-run deleted the internal snapshot")
	}
}

func TestSnapshotApplyInternalDryRunDoesNotRoll(t *testing.T) {
	parent, dir := mkVM(t, "drysnapa")
	disk := filepath.Join(dir, "disk.qcow2")
	mkInternalSnap(t, disk, "s1")
	out, rc := runTool(t, dryRunEnv(parent, "drysnapa"),
		"snapshot-apply", dir, "s1", "--dry-run")
	if rc != 0 {
		t.Fatalf("snapshot-apply dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["tag"] != "s1" || data["op"] != "snapshot-apply" {
		t.Fatalf("apply plan data: %v", data)
	}
	if !snapTagExists(disk, "s1") {
		t.Fatal("apply dry-run disturbed the snapshot table")
	}
}

func TestSnapshotRenameExternalDryRunDoesNotMove(t *testing.T) {
	parent, dir := mkVM(t, "drysnapr")
	conf := filepath.Join(parent, "drysnapr.conf")
	if out, rc := runTool(t, dryRunEnv(parent, "drysnapr"),
		"snapshot-create", dir, "s1", "--external"); rc != 0 {
		t.Fatalf("setup create rc=%d out=%s", rc, out)
	}
	confBefore, _ := os.ReadFile(conf)
	out, rc := runTool(t, dryRunEnv(parent, "drysnapr"),
		"snapshot-rename", dir, "s1", "s2", "--dry-run")
	if rc != 0 {
		t.Fatalf("rename dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["renamed"] != "s1" || data["to"] != "s2" {
		t.Fatalf("rename plan data: %v", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "drysnapr-s1.qcow2")); err != nil {
		t.Fatal("dry-run moved the overlay away")
	}
	if _, err := os.Stat(filepath.Join(dir, "drysnapr-s2.qcow2")); err == nil {
		t.Fatal("dry-run created the renamed overlay")
	}
	if snapMetaFind(dir, "s2") != nil {
		t.Fatal("dry-run rewrote the registry")
	}
	confAfter, _ := os.ReadFile(conf)
	if string(confBefore) != string(confAfter) {
		t.Fatal("dry-run repointed the conf")
	}
}

func TestSnapshotExportDryRunDoesNotWrite(t *testing.T) {
	parent, dir := mkVM(t, "drysnapx")
	mkInternalSnap(t, filepath.Join(dir, "disk.qcow2"), "s1")
	dest := filepath.Join(t.TempDir(), "exported")
	out, rc := runTool(t, dryRunEnv(parent, "drysnapx"),
		"snapshot-export", dir, "s1", dest, "--dry-run")
	if rc != 0 {
		t.Fatalf("export dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["exported"] != "s1" || data["linked"] != false {
		t.Fatalf("export plan data: %v", data)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("dry-run created the export target")
	}
}

func TestSnapshotForkDryRunDoesNotCreate(t *testing.T) {
	parent, dir := mkVM(t, "drysnapf")
	conf := filepath.Join(parent, "drysnapf.conf")
	if out, rc := runTool(t, dryRunEnv(parent, "drysnapf"),
		"snapshot-create", dir, "base", "--external"); rc != 0 {
		t.Fatalf("setup create rc=%d out=%s", rc, out)
	}
	confBefore, _ := os.ReadFile(conf)
	out, rc := runTool(t, dryRunEnv(parent, "drysnapf"),
		"snapshot-fork", dir, "base", "branch1", "--dry-run")
	if rc != 0 {
		t.Fatalf("fork dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["snapshot"] != "branch1" || data["parent"] != "base" {
		t.Fatalf("fork plan data: %v", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "drysnapf-branch1.qcow2")); err == nil {
		t.Fatal("dry-run created the fork overlay")
	}
	if snapMetaFind(dir, "branch1") != nil {
		t.Fatal("dry-run registered the fork")
	}
	confAfter, _ := os.ReadFile(conf)
	if string(confBefore) != string(confAfter) {
		t.Fatal("dry-run repointed the conf")
	}
}

func TestSnapshotConsolidateDryRunKeepsOverlay(t *testing.T) {
	parent, dir := mkVM(t, "drysnapc")
	if out, rc := runTool(t, dryRunEnv(parent, "drysnapc"),
		"snapshot-create", dir, "base", "--external"); rc != 0 {
		t.Fatalf("setup create base rc=%d out=%s", rc, out)
	}
	if out, rc := runTool(t, dryRunEnv(parent, "drysnapc"),
		"snapshot-create", dir, "leaf", "--external"); rc != 0 {
		t.Fatalf("setup create leaf rc=%d out=%s", rc, out)
	}
	out, rc := runTool(t, dryRunEnv(parent, "drysnapc"),
		"snapshot-consolidate", dir, "leaf", "--dry-run")
	if rc != 0 {
		t.Fatalf("consolidate dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["consolidated"] != "leaf" {
		t.Fatalf("consolidate plan data: %v", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "drysnapc-leaf.qcow2")); err != nil {
		t.Fatal("dry-run removed the leaf overlay")
	}
	if snapMetaFind(dir, "leaf") == nil {
		t.Fatal("dry-run dropped the registry entry")
	}
}

func TestSnapshotDescDryRunDoesNotWrite(t *testing.T) {
	parent, dir := mkVM(t, "drysnapds")
	if out, rc := runTool(t, dryRunEnv(parent, "drysnapds"),
		"snapshot-create", dir, "s1", "--external"); rc != 0 {
		t.Fatalf("setup create rc=%d out=%s", rc, out)
	}
	out, rc := runTool(t, dryRunEnv(parent, "drysnapds"),
		"snapshot-desc", dir, "s1", "new description", "--dry-run")
	if rc != 0 {
		t.Fatalf("desc dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["snapshot"] != "s1" || data["desc"] != "new description" {
		t.Fatalf("desc plan data: %v", data)
	}
	if node := snapMetaFind(dir, "s1"); node == nil || node.Desc != "" {
		t.Fatalf("dry-run wrote the description: %+v", node)
	}
}

func TestSnapshotRegisterUnregisterDryRun(t *testing.T) {
	parent, dir := mkVM(t, "drysnapreg")
	out, rc := runTool(t, dryRunEnv(parent, "drysnapreg"),
		"snapshot-register", dir, "ext1", "vmstate", "--dry-run")
	if rc != 0 {
		t.Fatalf("register dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["registered"] != "ext1" {
		t.Fatalf("register plan data: %v", data)
	}
	if len(snapMetaRead(dir)) != 0 {
		t.Fatal("dry-run wrote the registry")
	}
	out, rc = runTool(t, dryRunEnv(parent, "drysnapreg"),
		"snapshot-unregister", dir, "ext1", "--dry-run")
	if rc != 0 {
		t.Fatalf("unregister dry rc=%d out=%s", rc, out)
	}
	data = dryData(t, out)
	if data["unregistered"] != "ext1" || data["noop"] != true {
		t.Fatalf("unregister plan data: %v", data)
	}
}

func TestSnapshotConsolidateRefusesMidChainNode(t *testing.T) {
	parent, dir := mkVM(t, "drysnapmc")
	for _, tag := range []string{"base", "leaf"} {
		if out, rc := runTool(t, dryRunEnv(parent, "drysnapmc"),
			"snapshot-create", dir, tag, "--external"); rc != 0 {
			t.Fatalf("setup create %s rc=%d out=%s", tag, rc, out)
		}
	}
	// 'base' has a child ('leaf' is backed by base's overlay file):
	// consolidating it would orphan the child's backing reference.
	// The registry records backing FILES in Parent — this regression
	// pins that the leaf check compares files, not tags.
	for _, extra := range []string{"", "--dry-run"} {
		args := []string{"snapshot-consolidate", dir, "base"}
		if extra != "" {
			args = append(args, extra)
		}
		out, rc := runTool(t, dryRunEnv(parent, "drysnapmc"), args...)
		if rc == 0 {
			t.Fatalf("consolidate base (mid-chain) succeeded%s: %s", extra, out)
		}
		if !strings.Contains(out, "children") {
			t.Fatalf("expected children refusal%s: %s", extra, out)
		}
	}
	// The leaf itself consolidates cleanly in dry-run (no children).
	out, rc := runTool(t, dryRunEnv(parent, "drysnapmc"),
		"snapshot-consolidate", dir, "leaf", "--dry-run")
	if rc != 0 {
		t.Fatalf("consolidate leaf dry rc=%d out=%s", rc, out)
	}
	dryData(t, out)
}

func TestSnapshotDescLegacySidecarDryRunDoesNotWrite(t *testing.T) {
	parent, dir := mkVM(t, "drysnaplg")
	// Pre-registry layout: .snapshots/<tag>.json carries its own desc.
	sdir := filepath.Join(dir, ".snapshots")
	if err := os.MkdirAll(sdir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(sdir, "s1.json")
	before := []byte("{\"tag\":\"s1\",\"desc\":\"old\"}\n")
	if err := os.WriteFile(legacy, before, 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc := runTool(t, dryRunEnv(parent, "drysnaplg"),
		"snapshot-desc", dir, "s1", "new description", "--dry-run")
	if rc != 0 {
		t.Fatalf("legacy desc dry rc=%d out=%s", rc, out)
	}
	data := dryData(t, out)
	if data["snapshot"] != "s1" || data["legacy"] != true {
		t.Fatalf("legacy desc plan data: %v", data)
	}
	after, _ := os.ReadFile(legacy)
	if string(after) != string(before) {
		t.Fatalf("dry-run rewrote the legacy sidecar: %s", after)
	}
}
