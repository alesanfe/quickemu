package main

// helpers_test.go — offline tests of helpers.go: line trimming,
// pid liveness, the counting reader, conf get/set/drop and the
// VM-dir/conf-path resolution helpers.

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- helpers.go ---------------------------------------------------------

func TestTrimLine(t *testing.T) {
	if trimLine("  x \n") != "x" {
		t.Fatal("trim")
	}
}

func TestPidAlive(t *testing.T) {
	if pidAlive(0) || pidAlive(-1) {
		t.Fatal("non-positive pid must be dead")
	}
	if !pidAlive(os.Getpid()) {
		t.Fatal("self pid must be alive")
	}
}

func TestByteReader(t *testing.T) {
	r := NewBytesReader([]byte("abc"))
	b, err := io.ReadAll(r)
	if err != nil || string(b) != "abc" {
		t.Fatalf("read %q %v", b, err)
	}
	if n, err := r.Read(make([]byte, 4)); n != 0 || err != io.EOF {
		t.Fatal("exhausted reader must EOF")
	}
	if _, err := NewBytesReader(nil).Read(make([]byte, 4)); err != io.EOF {
		t.Fatal("empty reader must EOF")
	}
}

func TestConfSetGetDrop(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\nram=\"2G\"\niso=\"a.iso\"\n"), 0o600)

	if confGet(conf, "ram") != "2G" || confGet(conf, "missing") != "" {
		t.Fatal("confGet")
	}
	if confGet(filepath.Join(dir, "none.conf"), "x") != "" {
		t.Fatal("confGet unreadable must be empty")
	}

	if err := confSet(conf, map[string]string{
		"ram": "4G", "boot": "legacy", "iso": ""}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(conf)
	s := string(b)
	if !strings.Contains(s, `ram="4G"`) || !strings.Contains(s, `boot="legacy"`) {
		t.Fatalf("confSet %s", s)
	}
	// iso="" means delete — and the original iso line is replaced, not dup'd.
	if strings.Contains(s, "iso=") {
		t.Fatalf("iso must be dropped: %s", s)
	}
	if strings.Count(s, `ram=`) != 1 {
		t.Fatalf("ram duplicated: %s", s)
	}
	if confGet(conf, "iso") != "" || confGet(conf, "boot") != "legacy" {
		t.Fatal("post-set read")
	}

	if err := confDrop(conf, "boot", "guest_os"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(conf)
	if strings.Contains(string(b), "boot=") || strings.Contains(string(b), "guest_os=") {
		t.Fatalf("confDrop %s", b)
	}
	if confSet(filepath.Join(dir, "none.conf"), map[string]string{"a": "b"}) == nil {
		t.Fatal("missing conf must fail")
	}
	// Values land inside key="..." verbatim — a newline breaks out
	// of the line and injects conf entries; confSet must refuse.
	// '"' stays legal: kernel args legitimately carry quoted params.
	for _, bad := range []string{"a\nb", "a\rb", "x\nfoo=\"1"} {
		if err := confSet(conf, map[string]string{"evil": bad}); err == nil {
			t.Fatalf("confSet(%q) must fail", bad)
		}
	}
	if err := confSet(conf, map[string]string{"q": `a"b`}); err != nil {
		t.Fatalf("quoted value must pass: %v", err)
	}
	if confDrop(filepath.Join(dir, "none.conf"), "a") == nil {
		t.Fatal("missing conf must fail")
	}
}

func TestDeriveVMDir(t *testing.T) {
	dir := t.TempDir()
	// disk_img points into a subdir → vmdir is where the disk lives.
	vmSub := filepath.Join(dir, "myvm")
	os.MkdirAll(vmSub, 0o755)
	conf := filepath.Join(dir, "myvm.conf")
	os.WriteFile(conf, []byte("disk_img=\"myvm/disk.qcow2\"\n"), 0o600)
	if got := deriveVMDir(conf); got != vmSub {
		t.Fatalf("disk_img dir %s want %s", got, vmSub)
	}
	// absolute disk path wins.
	conf2 := filepath.Join(dir, "abs.conf")
	os.WriteFile(conf2, []byte("disk_img=\"/elsewhere/d.qcow2\"\n"), 0o600)
	if got := deriveVMDir(conf2); got != "/elsewhere" {
		t.Fatalf("abs %s", got)
	}
	// no disk keys: existing <confdir>/<name> dir is the vmdir.
	conf3 := filepath.Join(dir, "myvm2.conf")
	os.MkdirAll(filepath.Join(dir, "myvm2"), 0o755)
	os.WriteFile(conf3, []byte("guest_os=\"linux\"\n"), 0o600)
	if got := deriveVMDir(conf3); got != filepath.Join(dir, "myvm2") {
		t.Fatalf("sibling dir %s", got)
	}
	// nothing at all → the conf's own dir.
	conf4 := filepath.Join(dir, "lone.conf")
	os.WriteFile(conf4, []byte("guest_os=\"linux\"\n"), 0o600)
	if got := deriveVMDir(conf4); got != dir {
		t.Fatalf("confdir %s", got)
	}
}

func TestResolveConfPath(t *testing.T) {
	if resolveConfPath("/d/v.conf", "/abs/x") != "/abs/x" {
		t.Fatal("abs passthrough")
	}
	if got := resolveConfPath("/d/v.conf", "sub/f.iso"); got != filepath.Join("/d", "sub", "f.iso") {
		t.Fatalf("rel %s", got)
	}
}

func TestFindVMConf(t *testing.T) {
	dir := t.TempDir()
	if _, _, _, err := findVMConf(dir); err == nil {
		t.Fatal("empty dir must fail")
	}
	// flat layout: <dir>/os-rel.conf — vmdir falls back to confdir.
	conf := filepath.Join(dir, "cirros-0.6.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o600)
	cp, vd, vn, err := findVMConf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cp != conf || vn != "cirros-0.6" || vd != dir {
		t.Fatalf("flat %s %s %s", cp, vd, vn)
	}
	// nested layout wins when newer: <dir>/<name>/<name>.conf.
	nested := filepath.Join(dir, "nested-1")
	os.MkdirAll(nested, 0o755)
	nc := filepath.Join(nested, "nested-1.conf")
	os.WriteFile(nc, []byte("disk_img=\"disk.qcow2\"\n"), 0o600)
	os.Chtimes(nc, time.Now(), time.Now().Add(time.Hour))
	cp, vd, vn, err = findVMConf(dir)
	if err != nil || cp != nc || vn != "nested-1" || vd != nested {
		t.Fatalf("nested %s %s %s %v", cp, vd, vn, err)
	}
}
