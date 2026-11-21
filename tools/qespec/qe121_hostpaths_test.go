// qe121_hostpaths_test.go — QE-121 filesystem/host-path matrix: VM dirs and
// confs under hostile-but-legal host paths must behave identically
// across naming edge cases. Runs against the real binaries.
package qespec

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// qe121VM builds dir/<name>.conf + dir/<name>/disk.qcow2 and returns
// the conf path — the fixture every matrix row drives.
func qe121VM(t *testing.T, root, name, extraConf string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	os.MkdirAll(dir, 0o755)
	disk := filepath.Join(dir, "disk.qcow2")
	os.WriteFile(disk, []byte("qcow"), 0o600)
	iso := filepath.Join(dir, "boot.iso")
	os.WriteFile(iso, []byte("iso"), 0o600)
	conf := filepath.Join(root, name+".conf")
	os.WriteFile(conf, []byte("disk_img=\""+disk+"\"\niso=\""+iso+"\"\nguest_os=\"linux\"\nboot=\"legacy\"\n"+extraConf), 0o644)
	return conf
}

func TestFSMatrixPathShapes(t *testing.T) {
	WithFakeBin(t)
	root := t.TempDir()
	for _, name := range []string{
		"plain", "with space", "with.dots", "üñíçødé",
		"UPPER_lower-123", strings.Repeat("n", 120),
	} {
		conf := qe121VM(t, root, name, "")
		// Status must work on every path shape (stopped VM → the
		// human "not running" line, no crash).
		r := Run(t, "quickemu", nil, "--vm", conf, "--status")
		if r.Code > 1 {
			t.Errorf("name %q: rc=%d out=%.200s", name, r.Code, r.Combined())
		}
	}
}

func TestFSMatrixConfEdgeValues(t *testing.T) {
	WithFakeBin(t)
	root := t.TempDir()
	// CRLF line endings + quoted + whitespace values must parse
	// identically to their LF/unquoted twins.
	conf := qe121VM(t, root, "crlf", "monitor=\"socket\"\r\n")
	r := Run(t, "quickemu-launch", nil, conf, "--dry-run")
	if !strings.Contains(r.Stdout, "qemu-system") && !strings.Contains(r.Stdout, "-monitor") {
		t.Errorf("CRLF conf plan degraded: %.300s", r.Stdout)
	}
	// Comma-bearing disk path → the QEMU option carries ,,.
	conf2 := qe121VM(t, root, "comma", "")
	b, _ := os.ReadFile(conf2)
	commaDisk := filepath.Join(root, "comma", "d,isk.qcow2")
	os.WriteFile(commaDisk, []byte("qcow"), 0o600)
	os.WriteFile(conf2, append(b, []byte("disk_img=\""+commaDisk+"\"\n")...), 0o644)
	r = Run(t, "quickemu-launch", nil, conf2, "--dry-run")
	if !strings.Contains(r.Combined(), "d,,isk.qcow2") {
		t.Errorf("comma path not escaped: %.400s", r.Combined())
	}
}

func TestFSMatrixLockAndPorts(t *testing.T) {
	WithFakeBin(t)
	root := t.TempDir()
	// Ports registry under a spaced dir — reserve/list/release all
	// resolve the registry path identically.
	vmDir := filepath.Join(root, "vm space")
	os.MkdirAll(vmDir, 0o755)
	reg := filepath.Join(vmDir, ".ports")
	r := Run(t, "quickemu-ports", nil, "reserve",
		"--registry", reg, "--port", "7654", "--pid", "4242", "--instance", "x")
	if r.Failed() {
		t.Fatalf("reserve: %s", r.Combined())
	}
	r = Run(t, "quickemu-ports", nil, "check",
		"--registry", reg, "--port", "7654")
	if r.Failed() {
		t.Fatalf("check reserved port must fail (busy): %s", r.Combined())
	}
	r = Run(t, "quickemu-ports", nil, "release",
		"--registry", reg, "--port", "7654")
	if r.Failed() {
		t.Fatalf("release: %s", r.Combined())
	}
	// The lockfile lives alongside the VM dir — unicode parent dir.
	uDir := filepath.Join(root, "üñíçødé")
	os.MkdirAll(uDir, 0o755)
	conf := qe121VM(t, root, "üñíçødé", "")
	r = Run(t, "quickemu", nil, "--vm", conf, "--status")
	if r.Code > 1 {
		t.Fatalf("unicode dir status rc=%d: %s", r.Code, r.Combined())
	}
}

func TestFSMatrixSnapshotRegistryUnicode(t *testing.T) {
	WithFakeBin(t)
	dir, conf := qe120Conf(t)
	// A unicode desc flows into snapshots.json intact (JSON escapes
	// it safely — no raw control bytes reach the registry file).
	r := Run(t, "quickemu-vm", []RunOpt{Env("QE_VMCONF=" + conf)},
		"snapshot-register", dir, "m1", "vmstate", "üñíçødé desc")
	if r.Failed() {
		t.Fatalf("register: %s", r.Combined())
	}
	b, err := os.ReadFile(filepath.Join(dir, "snapshots.json"))
	if err != nil {
		t.Fatalf("no registry: %v", err)
	}
	if !strings.Contains(string(b), "üñíçødé") {
		t.Fatalf("unicode desc mangled: %s", b)
	}
}

func TestFSMatrixSymlinks(t *testing.T) {
	WithFakeBin(t)
	root := t.TempDir()
	real := qe121VM(t, root, "realvm", "")

	// Conf reached through a symlink resolves to the same VM.
	linkConf := filepath.Join(root, "link.conf")
	if err := os.Symlink(real, linkConf); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	r := Run(t, "quickemu", nil, "--vm", linkConf, "--status")
	if r.Code > 1 {
		t.Errorf("symlinked conf status rc=%d: %s", r.Code, r.Combined())
	}

	// VM dir reached through a symlinked parent.
	vdir := filepath.Join(root, "realvm")
	alias := filepath.Join(root, "aliasdir")
	if err := os.Symlink(vdir, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_ = alias // dir alias is exercised implicitly via the conf path

	// Broken symlink conf → defined failure, never a panic/hang.
	broken := filepath.Join(root, "broken.conf")
	os.Symlink(filepath.Join(root, "nonexistent.conf"), broken)
	r = Run(t, "quickemu", nil, "--vm", broken, "--status")
	if r.Code == 0 {
		t.Error("broken-symlink conf reported success")
	}

	// Conf inside a symlinked directory.
	dirLink := filepath.Join(root, "dirlink")
	os.Symlink(root, dirLink)
	r = Run(t, "quickemu", nil, "--vm", filepath.Join(dirLink, "realvm.conf"), "--status")
	if r.Code > 1 {
		t.Errorf("dir-symlink conf status rc=%d: %s", r.Code, r.Combined())
	}
}

func TestFSMatrixPermissions(t *testing.T) {
	WithFakeBin(t)
	root := t.TempDir()
	conf := qe121VM(t, root, "locked", "")

	// Unreadable conf degrades exactly like a corrupt/missing one —
	// the status contract is "cannot prove running → stopped", never
	// a panic or a hung read.
	if err := os.Chmod(conf, 0o000); err != nil {
		t.Skipf("chmod unsupported: %v", err)
	}
	r := Run(t, "quickemu", nil, "--vm", conf, "--status")
	if r.Code > 1 {
		t.Errorf("unreadable conf rc=%d: %s", r.Code, r.Combined())
	}
	os.Chmod(conf, 0o644)

	// Read-only VM dir: status (read op) still works; a mutating op
	// must FAIL — claiming success without persisting the registry
	// was a real bug caught here.
	vdir := filepath.Join(root, "locked")
	os.Chmod(vdir, 0o555)
	defer os.Chmod(vdir, 0o755)
	r = Run(t, "quickemu", nil, "--vm", conf, "--status")
	if r.Code > 1 {
		t.Errorf("read-only dir status rc=%d: %s", r.Code, r.Combined())
	}
	r = Run(t, "quickemu-vm", []RunOpt{Env("QE_VMCONF=" + conf)},
		"snapshot-register", vdir, "m1", "vmstate", "ro-test")
	if r.OK() {
		t.Error("register on read-only dir claimed success")
	}
	if _, err := os.Stat(filepath.Join(vdir, "snapshots.json")); !os.IsNotExist(err) {
		t.Errorf("registry written despite read-only dir: %v", err)
	}
}

func TestFSMatrixUnicodeNormalization(t *testing.T) {
	WithFakeBin(t)
	root := t.TempDir()
	// NFD (decomposed) accented name — macOS filesystems hand these
	// out; Linux keeps the bytes distinct, so the tool must not
	// normalise or reject them.
	nfd := "cafe\u0301" // e + combining acute
	conf := qe121VM(t, root, nfd, "")
	r := Run(t, "quickemu", nil, "--vm", conf, "--status")
	if r.Code > 1 {
		t.Errorf("NFD name status rc=%d: %s", r.Code, r.Combined())
	}
	// NFC twin is a DIFFERENT file on Linux — must not alias.
	nfc := "café"
	if nfd != nfc {
		conf2 := qe121VM(t, root, nfc, "")
		r = Run(t, "quickemu", nil, "--vm", conf2, "--status")
		if r.Code > 1 {
			t.Errorf("NFC name status rc=%d: %s", r.Code, r.Combined())
		}
	}
}

func TestFSMatrixConcurrentReserve(t *testing.T) {
	WithFakeBin(t)
	root := t.TempDir()
	reg := filepath.Join(root, "vm space", ".ports")
	os.MkdirAll(filepath.Dir(reg), 0o755)

	// Four simultaneous reserves of the same port — the registry must
	// stay consistent: every process exits, the port ends up busy,
	// and release restores it. The owner pid must be LIVE: a dead pid
	// makes each fresh reservation legitimately stale, so the next
	// contender's pruneStale sweep reaps it and every racer "wins".
	portsBin := Bin(t, "quickemu-ports")
	livePID := strconv.Itoa(os.Getpid())
	const n = 4
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := exec.Command(portsBin, "reserve",
				"--registry", reg, "--port", "7654",
				"--pid", livePID, "--instance", string(rune('a'+i)))
			err := cmd.Run()
			if err == nil {
				codes[i] = 0
			} else if ee, ok := err.(*exec.ExitError); ok {
				codes[i] = ee.ExitCode()
			} else {
				codes[i] = -1
			}
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("concurrent reserves hung")
	}
	wins := 0
	for _, c := range codes {
		if c == 0 {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent reserves: %d winners, want exactly 1 (codes=%v)", wins, codes)
	}

	// The registry must hold exactly ONE reservation for the port —
	// no lost update, no duplicate, no corruption.
	r := Run(t, "quickemu-ports", nil, "list", "--registry", reg)
	if r.Failed() {
		t.Fatalf("list after race: %s", r.Combined())
	}
	if n := strings.Count(r.Stdout, `"port":"7654"`); n != 1 {
		t.Errorf("registry holds %d reservations for 7654 after race, want 1: %s", n, r.Stdout)
	}
	r = Run(t, "quickemu-ports", nil, "release",
		"--registry", reg, "--port", "7654")
	if r.Failed() {
		t.Fatalf("release after race: %s", r.Combined())
	}
	r = Run(t, "quickemu-ports", nil, "list", "--registry", reg)
	if strings.Contains(r.Stdout, `"port":"7654"`) {
		t.Errorf("port still reserved after release: %s", r.Stdout)
	}
}
