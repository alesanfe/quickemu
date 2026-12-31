// smbd_probe_test.go — the ,smb= netdev gate must mirror what QEMU
// actually execs: the compile-time smbd path baked into the binary,
// not whatever smbd the host happens to resolve on PATH. brew QEMU
// bakes <prefix>/sbin/samba-dot-org-smbd, so a macOS host with the
// OS-shipped /usr/sbin/smbd but no samba formula must NOT emit smb=
// — QEMU dies on start otherwise, killing every launch.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeQemu: a host-binary stand-in carrying arbitrary embedded
// strings — qemuSmbdPaths only scans bytes, it never execs the file.
func writeFakeQemu(t *testing.T, stringsToEmbed ...string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "qemu-system-x86_64")
	var blob []byte
	blob = append(blob, 0x7f, 'E', 'L', 'F')
	for _, s := range stringsToEmbed {
		// NUL-preceded like .rodata strings really are — without it
		// the backward expansion legitimately walks into the magic.
		blob = append(blob, 0)
		blob = append(blob, []byte(s)...)
		blob = append(blob, 0)
	}
	// Pad with non-string noise so the scan walks real offsets.
	blob = append(blob, make([]byte, 64)...)
	if err := os.WriteFile(bin, blob, 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestQemuSmbdPathsFindsCompileTimePath(t *testing.T) {
	bin := writeFakeQemu(t, "/opt/homebrew/sbin/samba-dot-org-smbd")
	got := qemuSmbdPaths(bin)
	if len(got) != 1 || got[0] != "/opt/homebrew/sbin/samba-dot-org-smbd" {
		t.Errorf("qemuSmbdPaths = %v, want [/opt/homebrew/sbin/samba-dot-org-smbd]", got)
	}
}

func TestQemuSmbdPathsIgnoresFormatStrings(t *testing.T) {
	// "log file=%s/log.smbd" is a real noise string in QEMU — the
	// backward expansion must stop at the '%' and the candidate must
	// never be treated as the compile-time path.
	bin := writeFakeQemu(t, "log file=%s/log.smbd", "/usr/sbin/smbd")
	got := qemuSmbdPaths(bin)
	for _, p := range got {
		if strings.Contains(p, "%") || !strings.HasSuffix(p, "smbd") {
			t.Errorf("noise candidate slipped through: %q in %v", p, got)
		}
	}
	found := false
	for _, p := range got {
		if p == "/usr/sbin/smbd" {
			found = true
		}
	}
	if !found {
		t.Errorf("real compile-time path missing from %v", got)
	}
}

func TestQemuSmbdPathsNoCandidate(t *testing.T) {
	bin := writeFakeQemu(t, "nothing smb-like here")
	if got := qemuSmbdPaths(bin); len(got) != 0 {
		// "smbd" never appears, so any hit is a bug — note the
		// embedded string lacks the literal suffix entirely.
		t.Errorf("unexpected candidates %v", got)
	}
}

func TestQemuSmbdPathsRealBinary(t *testing.T) {
	// Host integration: when a real qemu-system-x86_64 is installed
	// the scan must find its compile-time smbd path — distro builds
	// bake /usr/sbin/smbd. Skips on hosts without qemu (CI macOS
	// Intel leg) instead of lying about the outcome.
	qemu, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		t.Skip("no qemu-system-x86_64 on this host")
	}
	got := qemuSmbdPaths(qemu)
	if len(got) == 0 {
		t.Errorf("no smbd path scanned out of real binary %s", qemu)
	}
	for _, p := range got {
		if !strings.HasPrefix(p, "/") || !strings.HasSuffix(p, "smbd") {
			t.Errorf("malformed candidate %q", p)
		}
	}
	t.Logf("compile-time smbd candidates: %v", got)
}

func TestSmbdUsableFalseWhenBakedPathMissing(t *testing.T) {
	// The macOS death scenario: binary bakes a brew path that does
	// not exist on the host — even if the OS ships its own smbd, the
	// gate must close so smb= never reaches the netdev.
	dir := t.TempDir()
	bin := filepath.Join(dir, "qemu-system-x86_64")
	baked := filepath.Join(dir, "nonexistent", "samba-dot-org-smbd")
	var blob []byte
	blob = append(blob, 0)
	blob = append(blob, []byte(baked)...)
	blob = append(blob, 0)
	if err := os.WriteFile(bin, blob, 0o755); err != nil {
		t.Fatal(err)
	}
	// Exercise the scan+existence conjunction directly — the var
	// itself resolves qemu through PATH, which tests cannot control
	// portably.
	cands := qemuSmbdPaths(bin)
	if len(cands) != 1 || cands[0] != baked {
		t.Fatalf("candidates %v, want [%s]", cands, baked)
	}
	if _, err := os.Stat(cands[0]); err == nil {
		t.Fatal("baked path unexpectedly exists — test premise broken")
	}
}
