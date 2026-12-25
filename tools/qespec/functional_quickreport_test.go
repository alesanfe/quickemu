package qespec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// ---- spec/functional/quickreport_entry_spec.sh ----

func TestQuickreportComposition(t *testing.T) {
	WithFakeBin(t) // fake qemu-system-x86_64 + quickemu on PATH
	r := Run(t, "quickreport", nil)
	if r.Failed() {
		t.Fatalf("quickreport rc=%d\n%s", r.Code, r.Combined())
	}
	r.Contains(t, "Quickemu", "Memory", "QEMU", "CPU", "Quickemu "+qelib.QEVersion)
}

func TestQuickreportMissingQuickemu(t *testing.T) {
	// Copy the real binary into an isolated dir: sibling lookups then
	// miss, and PATH holds only the qemu stub — no system quickemu can
	// leak in from hosts that actually ship one (e.g. /usr/bin/quickemu).
	iso := t.TempDir()
	nb := t.TempDir()
	src, err := os.ReadFile(Bin(t, "quickreport"))
	if err != nil {
		t.Fatal(err)
	}
	isoBin := filepath.Join(iso, "quickreport")
	os.WriteFile(isoBin, src, 0o755)

	qemuStub := filepath.Join(nb, "qemu-system-x86_64")
	os.WriteFile(qemuStub,
		[]byte("#!/bin/sh\necho 'QEMU emulator version 8.2.2'\n"), 0o755)

	r := RunArgv(t, isoBin,
		[]RunOpt{Env("PATH=" + nb)})
	if r.OK() {
		t.Error("quickreport succeeded without quickemu")
	}
	r.Contains(t, "Quickemu missing")
}

// qrIsolated copies the real quickreport into a private dir and
// returns (binary, stubDir) — sibling lookups miss, PATH holds only
// the caller's stubs, so host tools cannot leak in.
func qrIsolated(t *testing.T, stubs map[string]string) (string, string) {
	t.Helper()
	iso := t.TempDir()
	nb := t.TempDir()
	src, err := os.ReadFile(Bin(t, "quickreport"))
	if err != nil {
		t.Fatal(err)
	}
	isoBin := filepath.Join(iso, "quickreport")
	if err := os.WriteFile(isoBin, src, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range stubs {
		p := filepath.Join(nb, name)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return isoBin, nb
}

const qrQuickemuStub = "#!/bin/sh\n" +
	"if [ \"$1\" = \"--version\" ]; then echo '9.9.9-test'; fi\n"

// TestQuickreportSections pins the human report's section contract —
// a refactor that drops a probe must fail here, not silently ship a
// thinner report.
func TestQuickreportSections(t *testing.T) {
	WithFakeBin(t)
	r := Run(t, "quickreport", nil)
	if r.Failed() {
		t.Fatalf("quickreport rc=%d", r.Code)
	}
	for _, section := range []string{
		"Distro:", "Kernel:", "Memory:", "GPU",
		"Companion tools", "curl", "QEMU", "CPU",
	} {
		if !strings.Contains(r.Stdout, section) {
			t.Errorf("report missing section %q", section)
		}
	}
}

// TestQuickreportJSON pins the --format json envelope: v1 schema,
// host.report command, the documented data keys and the redacted
// meta flag.
func TestQuickreportJSON(t *testing.T) {
	WithFakeBin(t)
	dir := t.TempDir()
	r := Run(t, "quickreport", []RunOpt{InDir(dir)}, "--format", "json")
	if r.Failed() {
		t.Fatalf("quickreport --format json rc=%d\n%s", r.Code, r.Combined())
	}
	m := r.Envelope(t)
	if m["command"] != "host.report" {
		t.Fatalf("command %v, want host.report", m["command"])
	}
	data, ok := m["data"].(map[string]any)
	if !ok {
		t.Fatalf("data is not an object: %.300s", r.Stdout)
	}
	for _, k := range []string{"os", "kernel", "arch", "quickemu", "qemu", "curl", "tools"} {
		if _, ok := data[k]; !ok {
			t.Errorf("data missing key %q", k)
		}
	}
	meta, _ := m["meta"].(map[string]any)
	if meta["redacted"] != true {
		t.Error("meta.redacted is not true")
	}
	// captureStdout tees the report next to the cwd.
	if _, err := os.Stat(filepath.Join(dir, "quickreport.json")); err != nil {
		t.Error("quickreport.json tee missing")
	}
}

// TestQuickreportRedaction is the security probe: a hostile qemu
// emitting IPs, MACs and credentialed URLs in its -cpu help output
// must be scrubbed before the report reaches stdout or the tee.
func TestQuickreportRedaction(t *testing.T) {
	const hostile = `10.23.42.7 aa:bb:cc:dd:ee:ff https://user:s3cret@internal.example/path`
	qemuStub := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"  --version) echo 'QEMU emulator version 9.9.9';;\n" +
		"  -cpu) printf '" + hostile + "\\nmore cpu\\n';;\n" +
		"esac\n"
	// Both host-arch spellings are stubbed: quickreport probes
	// qemu-system-<host arch> — x86_64 on amd64, aarch64 on arm64 —
	// and a stub covering only one leaves the other host without the
	// hostile input entirely (no redaction markers, spurious failure).
	isoBin, nb := qrIsolated(t, map[string]string{
		"quickemu":            qrQuickemuStub,
		"qemu-system-x86_64":  qemuStub,
		"qemu-system-aarch64": qemuStub,
	})
	dir := t.TempDir()
	r := RunArgv(t, isoBin,
		[]RunOpt{InDir(dir), Env("PATH=" + nb)})
	if r.Failed() {
		t.Fatalf("quickreport rc=%d\n%s", r.Code, r.Combined())
	}
	for _, leak := range []string{"10.23.42.7", "aa:bb:cc:dd:ee:ff", "s3cret"} {
		if strings.Contains(r.Stdout, leak) {
			t.Errorf("stdout leaks %q:\n%.400s", leak, r.Stdout)
		}
	}
	for _, want := range []string{"<ip>", "<mac>", "<creds>@"} {
		if !strings.Contains(r.Stdout, want) {
			t.Errorf("redaction marker %q missing:\n%.400s", want, r.Stdout)
		}
	}
	// The tee'd file must be scrubbed too.
	if b, err := os.ReadFile(filepath.Join(dir, "quickreport.txt")); err == nil {
		if strings.Contains(string(b), "10.23.42.7") || strings.Contains(string(b), "s3cret") {
			t.Error("tee'd quickreport.txt leaks unredacted data")
		}
	}
}

// TestQuickreportJSONRedaction: the JSON path runs the same scrubber —
// a hostile probe must not smuggle an IP into the machine-readable
// report either.
func TestQuickreportJSONRedaction(t *testing.T) {
	qemuStub := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"  --version) echo 'QEMU emulator version 1.2.3.4.5.6.7.8.9 built 10.9.8.7.6';;\n" +
		"esac\n"
	isoBin, nb := qrIsolated(t, map[string]string{
		"quickemu":            qrQuickemuStub,
		"qemu-system-x86_64":  qemuStub,
		"qemu-system-aarch64": qemuStub,
	})
	dir := t.TempDir()
	r := RunArgv(t, isoBin,
		[]RunOpt{InDir(dir), Env("PATH=" + nb)}, "--format", "json")
	if r.Failed() {
		t.Fatalf("quickreport --format json rc=%d", r.Code)
	}
	if strings.Contains(r.Stdout, "10.9.8.7.6") {
		t.Errorf("JSON report leaks IP:\n%.300s", r.Stdout)
	}
	if !strings.Contains(r.Stdout, "<ip>") {
		t.Errorf("JSON report missing <ip> marker:\n%.300s", r.Stdout)
	}
}
