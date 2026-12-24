// dryrun_test.go: QE-021 no-write validation plans for destructive VM ops.
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	parent, dir := mkVM(t, "dryrename")
	out, rc := runTool(t, dryRunEnv(parent, "dryrename"), "rename", dir, "renamed", "--dry-run")
	if rc == 0 {
		t.Fatalf("unsupported dry-run succeeded: %s", out)
	}
	env := decodeDryEnvelope(t, out)
	errs := env["errors"].([]any)
	if len(errs) == 0 || errs[0].(map[string]any)["code"] != "DRY_RUN_UNSUPPORTED" {
		t.Fatalf("expected DRY_RUN_UNSUPPORTED: %v", env)
	}
	if _, err := os.Stat(filepath.Join(parent, "renamed")); !os.IsNotExist(err) {
		t.Fatalf("unsupported dry-run renamed the VM: %v", err)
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
