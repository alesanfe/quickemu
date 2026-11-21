// qe120_adversarial_test.go — QE-120 adversarial cases: hostile inputs thrown at
// the real binaries must be refused or sanitised before they reach
// monitor commands, QEMU options, blob paths or the conf.
//
// Every case executes the real code path and asserts the observable
// effect (refusal, defined warning, sanitised argv, checksum error) —
// no source-grep evidence. Defenses whose behavior lives in other
// suites (dirty-bitmap QMP commands in backup_incr_test/qe122, OCI
// digest shape in oci_test) are covered there, not duplicated here.
package qespec

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// qe120Conf writes a minimal VM conf + fake disk and returns (dir, conf).
func qe120Conf(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	disk := filepath.Join(dir, "disk.qcow2")
	// quickemu-launch rejects disks at/below its "unused" threshold —
	// 2 MiB is enough for the dry-run plan.
	if err := os.WriteFile(disk, make([]byte, 2<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(dir, "boot.iso")
	os.WriteFile(iso, []byte("iso"), 0o600)
	conf := dir + ".conf"
	// boot=legacy keeps the plan off the EFI/OVMF path — the dry-run
	// assertions target argv shaping, not firmware resolution.
	os.WriteFile(conf, []byte(
		"disk_img=\""+disk+"\"\niso=\""+iso+"\"\nguest_os=\"linux\"\n"+
			"ram=\"512M\"\nboot=\"legacy\"\n"), 0o644)
	return dir, conf
}

// qe120LaunchArgv runs quickemu-launch --dry-run and returns the
// emitted qemu-system argv line plus the full output for warnings.
func qe120LaunchArgv(t *testing.T, conf string) (argv, all string) {
	t.Helper()
	r := Run(t, "quickemu-launch", nil, conf, "--dry-run")
	if r.Failed() {
		t.Fatalf("dry-run failed rc=%d: %s", r.Code, r.Combined())
	}
	for _, ln := range strings.Split(r.Stdout, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "qemu-system-") {
			return strings.TrimSpace(ln), r.Combined()
		}
	}
	t.Fatalf("no qemu-system argv emitted:\n%s", r.Combined())
	return "", ""
}

// qe120WriteConf writes a conf with the given extra key/value lines.
func qe120WriteConf(t *testing.T, extra string) string {
	t.Helper()
	_, base := qe120Conf(t)
	b, _ := os.ReadFile(base)
	f := filepath.Join(t.TempDir(), "vm.conf")
	os.WriteFile(f, append(b, []byte(extra)...), 0o644)
	return f
}

func TestAdversarialSnapshotTags(t *testing.T) {
	WithFakeBin(t)
	dir, conf := qe120Conf(t)
	for _, tag := range []string{
		"x;rm -rf /", "$(id)", "a b", "a/../b", "-d",
		"tag'quote", "tag`tick`", "tag|pipe", "tag&gt",
		// control characters and escapes
		"tag\nline", "tag\tsep", "tag\x01ctl", `tag\nliteral`,
		// shell variables and substitution forms
		"${HOME}", "$HOME", "~root", "a`id`b", "$(id)",
		// unicode and confusable codepoints (U+202E RTL override)
		"täg", "ｔａｇ", "\u202etag", "tаg",
		// qemu option-list metacharacters
		"a,b", "a=b", "a:b",
	} {
		r := Run(t, "quickemu-vm", []RunOpt{Env("QE_VMCONF=" + conf)},
			"snapshot-create", dir, tag)
		if r.OK() {
			t.Errorf("tag %q accepted — got rc=0", tag)
		}
		if !strings.Contains(r.Combined(), "[A-Za-z0-9._-]") {
			t.Errorf("tag %q: expected charset refusal, got %.200s", tag, r.Combined())
		}
	}
	// A sane tag passes the gate (qemu-img stub accepts).
	r := Run(t, "quickemu-vm", []RunOpt{Env("QE_VMCONF=" + conf)},
		"snapshot-create", dir, "good.tag-1")
	if r.Failed() {
		t.Errorf("legit tag refused: %s", r.Combined())
	}
}

func TestAdversarialCliMemSnapshotTag(t *testing.T) {
	WithFakeBin(t)
	_, conf := qe120Conf(t)
	// Charset gate runs BEFORE the running check — a stopped VM with
	// a hostile tag must still fail at validation.
	r := Run(t, "quickemu", nil, "--vm", conf, "--snapshot", "create",
		"bad;tag", "--memory")
	if r.OK() {
		t.Fatal("hostile tag accepted")
	}
	r.Contains(t, "[A-Za-z0-9._-]+")
}

func TestAdversarialOCIRefAndIndex(t *testing.T) {
	dir := t.TempDir()
	// Push: hostile refs refuse before any blob writes.
	arc := filepath.Join(dir, "x.quickvm.tar.gz")
	os.WriteFile(arc, []byte("fake"), 0o600)
	for _, ref := range []string{
		"a/b:c", "a:b:c:d", "x:..", ".:1", "a/:1",
		"a b:c", "a@b:c", ":::bad", "a::b",
		"täg:1", "name with space:tag",
	} {
		r := Run(t, "quickemu-archive", nil, "oci-push", "--archive", arc,
			"--dest", dir, "--ref", ref)
		if r.OK() {
			t.Errorf("ref %q accepted", ref)
		}
	}
	// Pull: index.json with a traversal/invalid digest must not read
	// outside blobs/ or resolve a non-digest path.
	layout := filepath.Join(dir, "evil")
	os.MkdirAll(filepath.Join(layout, "blobs", "sha256"), 0o755)
	os.WriteFile(filepath.Join(layout, "oci-layout"),
		[]byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644)
	for _, dg := range []string{
		"sha256:" + strings.Repeat("a", 64) + "/../../victim",
		"md5:deadbeef",
		"sha256:short",
		"SHA256:" + strings.Repeat("a", 64),
		"sha256:" + strings.Repeat("a", 63),
		"sha256:" + strings.Repeat("a", 65),
		"sha256:" + strings.Repeat("a", 32) + "/" + strings.Repeat("b", 32),
	} {
		idx := `{"manifests":[{"digest":"` + dg + `"}]}`
		os.WriteFile(filepath.Join(layout, "index.json"), []byte(idx), 0o644)
		r := Run(t, "quickemu-archive", nil, "oci-pull",
			"--oci", layout, "--dest", t.TempDir())
		if r.OK() {
			t.Errorf("digest %q accepted", dg)
		}
	}
}

// A structurally valid OCI chain whose layer bytes do not match the
// declared digest must fail with CHECKSUM_MISMATCH — and a matching
// layer must pull cleanly (the gate is not a blanket refusal).
func TestAdversarialOCILayerChecksum(t *testing.T) {
	layout := t.TempDir()
	blobDir := filepath.Join(layout, "blobs", "sha256")
	os.MkdirAll(blobDir, 0o755)
	os.WriteFile(filepath.Join(layout, "oci-layout"),
		[]byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644)

	sha := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	writeBlob := func(content []byte) string {
		h := sha(content)
		os.WriteFile(filepath.Join(blobDir, h), content, 0o644)
		return h
	}

	// Manifest declares a layer digest that does NOT match the bytes
	// stored under that digest's filename.
	layerDigest := "sha256:" + sha([]byte("expected-content"))
	manifest := []byte(`{"schemaVersion":2,"layers":[{"mediaType":"application/gzip","digest":"` +
		layerDigest + `","size":12}]}`)
	manHex := writeBlob(manifest)
	idx := `{"manifests":[{"digest":"sha256:` + manHex + `"}]}`
	os.WriteFile(filepath.Join(layout, "index.json"), []byte(idx), 0o644)
	// The blob file exists at the declared digest path but holds
	// different bytes → verification must catch it.
	os.WriteFile(filepath.Join(blobDir, layerDigest[len("sha256:"):]),
		[]byte("evil-bytes!"), 0o644)

	dest := t.TempDir()
	r := Run(t, "quickemu-archive", nil, "oci-pull",
		"--oci", layout, "--dest", dest)
	if r.OK() {
		t.Fatal("corrupt layer blob accepted")
	}
	r.Contains(t, "CHECKSUM_MISMATCH")
	if _, err := os.Stat(filepath.Join(dest, "quickvm.quickvm.tar.gz")); err == nil {
		t.Error("corrupt layer was materialised into dest")
	}

	// Positive control: honest bytes under the honest digest pull fine.
	good := []byte("honest-layer-bytes")
	goodHex := writeBlob(good)
	manifest2 := []byte(`{"schemaVersion":2,"layers":[{"mediaType":"application/gzip","digest":"sha256:` +
		goodHex + `","size":19}]}`)
	man2Hex := writeBlob(manifest2)
	os.WriteFile(filepath.Join(layout, "index.json"),
		[]byte(`{"manifests":[{"digest":"sha256:`+man2Hex+`"}]}`), 0o644)
	r = Run(t, "quickemu-archive", nil, "oci-pull",
		"--oci", layout, "--dest", dest, "--force")
	if r.Failed() {
		t.Fatalf("honest layer refused: %s", r.Combined())
	}
	b, err := os.ReadFile(filepath.Join(dest, "quickvm.quickvm.tar.gz"))
	if err != nil || string(b) != string(good) {
		t.Errorf("pulled blob mismatch: %v %q", err, b)
	}
}

func TestAdversarialConfInjection(t *testing.T) {
	WithFakeBin(t)

	t.Run("loadvm charset gate", func(t *testing.T) {
		for _, kv := range []string{
			`loadvm="x -machine none"`,
			`loadvm="bad;tag"`,
			`loadvm="$(id)"`,
			`loadvm="a/b"`,
			`loadvm="täg"`,
			`loadvm="a,b"`,
			`loadvm="a=b"`,
		} {
			conf := qe120WriteConf(t, kv+"\n")
			argv, _ := qe120LaunchArgv(t, conf)
			if strings.Contains(argv, "-loadvm") {
				t.Errorf("%s: hostile loadvm reached argv: %s", kv, argv)
			}
			// Degradation contract: the VM still plans a boot.
			if !strings.Contains(argv, "-drive id=SystemDisk") {
				t.Errorf("%s: argv lost the system disk — not a clean degrade", kv)
			}
		}
		// Positive control: a legal tag is emitted as its own operand.
		conf := qe120WriteConf(t, "loadvm=\"good.tag-1\"\n")
		argv, _ := qe120LaunchArgv(t, conf)
		if !strings.Contains(argv, "-loadvm good.tag-1") {
			t.Errorf("legal loadvm tag not emitted: %s", argv)
		}
		// Boundary: a dash-prefixed tag is charset-legal and lands as
		// the -loadvm OPERAND — argv is exec'd without a shell, so it
		// cannot become a separate option. Pin that contract.
		conf = qe120WriteConf(t, "loadvm=\"--evil-opt\"\n")
		argv, _ = qe120LaunchArgv(t, conf)
		if !strings.Contains(argv, "-loadvm --evil-opt") {
			t.Errorf("dash tag should be an inert operand: %s", argv)
		}
	})

	t.Run("sandbox mode gate", func(t *testing.T) {
		conf := qe120WriteConf(t, "sandbox=\"bogus\"\n")
		argv, all := qe120LaunchArgv(t, conf)
		if strings.Contains(argv, "-sandbox") {
			t.Errorf("unknown sandbox mode emitted -sandbox: %s", argv)
		}
		if !strings.Contains(all, `unknown sandbox="bogus"`) {
			t.Errorf("expected defined warning for bogus sandbox, got: %s", all)
		}
		conf = qe120WriteConf(t, "sandbox=\"strict\"\n")
		argv, _ = qe120LaunchArgv(t, conf)
		if !strings.Contains(argv, "-sandbox on,obsolete=deny") ||
			!strings.Contains(argv, "spawn=deny") {
			t.Errorf("strict sandbox args wrong: %s", argv)
		}
	})

	t.Run("share tag charset gate", func(t *testing.T) {
		dir := t.TempDir()
		share := filepath.Join(dir, "share,dir")
		os.MkdirAll(share, 0o755)
		conf := qe120WriteConf(t,
			"share_dirs=\""+share+"\"\nshare_tags=\"bad;tag\"\n")
		argv, all := qe120LaunchArgv(t, conf)
		if strings.Contains(argv, "mount_tag=bad") {
			t.Errorf("hostile share tag reached argv: %s", argv)
		}
		if !strings.Contains(all, "must match") {
			t.Errorf("expected share-tag warning, got: %s", all)
		}
		// Legal tag passes and lands on the device operand.
		conf = qe120WriteConf(t,
			"share_dirs=\""+share+"\"\nshare_tags=\"ok.tag-1\"\n")
		argv, _ = qe120LaunchArgv(t, conf)
		if !strings.Contains(argv, "mount_tag=ok.tag-1") {
			t.Errorf("legal share tag not emitted: %s", argv)
		}
	})

	t.Run("qemu option-list escaping", func(t *testing.T) {
		dir := t.TempDir()
		share := filepath.Join(dir, "share,comma")
		os.MkdirAll(share, 0o755)
		conf := qe120WriteConf(t,
			"share_dirs=\""+share+"\"\nshare_tags=\"t1\"\n")
		argv, _ := qe120LaunchArgv(t, conf)
		// QEMU splits option lists on ','; a literal comma must appear
		// doubled inside the path operand or it injects bogus options.
		escaped := strings.ReplaceAll(share, ",", ",,")
		if !strings.Contains(argv, "path="+escaped+",security_model") {
			t.Errorf("comma in share path not escaped: %s", argv)
		}
		if strings.Contains(argv, "path="+share+",security_model") {
			t.Errorf("raw comma reached the option list: %s", argv)
		}
	})

	t.Run("resume_from shell quoting", func(t *testing.T) {
		conf := qe120WriteConf(t, `resume_from="/tmp/x';echo pwned'"`+"\n")
		argv, _ := qe120LaunchArgv(t, conf)
		// shellQuote must emit the '\'' idiom so the ';' stays inside
		// the single-quoted operand — never a live command separator.
		if !strings.Contains(argv, `exec:gzip -dc '/tmp/x'\'';echo pwned'`) {
			t.Errorf("resume_from not shell-quoted: %s", argv)
		}
	})
}
