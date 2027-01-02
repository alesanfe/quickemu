package main

// main_confpin_test.go — the recursion inoculation and the --conf
// pin validation. The first-boot auto-drive (quickemu DP-06.3) made
// quickemu a quickprovision spawner; without the inoculation the
// pipeline's own quickemu launches re-drove it recursively (observed
// live: nested runs re-acquiring the ISO one directory level deeper
// every 8 minutes). And without --conf the drive would bind the
// newest conf in a workdir — the wrong VM whenever the dir holds
// several.

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInoculateAutoProvision(t *testing.T) {
	// Forced unconditionally — a stray non-"off" value in the parent
	// environment would re-open the recursion.
	for _, pre := range []string{"", "on", "yes", "off"} {
		t.Setenv("QE_PROVISION", pre)
		inoculateAutoProvision()
		if got := os.Getenv("QE_PROVISION"); got != "off" {
			t.Fatalf("pre=%q: QE_PROVISION=%q, want off", pre, got)
		}
	}
}

func TestCmdRunConfPinValidation(t *testing.T) {
	recs := stubEmitErr(t)
	pf := writeProfile(t, "[system]\nos=\"cirros\"\nrelease=\"0.6\"\n")
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o600)

	// --conf naming a missing file is a hard error.
	if rc := cmdRun([]string{"--profile", pf, "--conf", filepath.Join(dir, "nope.conf")}); rc == 0 {
		t.Fatal("missing --conf target must fail")
	}
	if lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("missing conf err = %v", lastErr(recs))
	}
	// --conf must name a .conf file.
	iso := filepath.Join(dir, "x.iso")
	os.WriteFile(iso, []byte("x"), 0o600)
	if rc := cmdRun([]string{"--profile", pf, "--conf", iso}); rc == 0 {
		t.Fatal("non-.conf --conf target must fail")
	}
	// --conf + --delete-vm is a contradiction — the pinned VM is borrowed.
	if rc := cmdRun([]string{"--profile", pf, "--conf", conf, "--delete-vm"}); rc == 0 {
		t.Fatal("--conf + --delete-vm must fail")
	}
	// --conf + --attach is redundant — attach pins its own target.
	if rc := cmdRun([]string{"--profile", pf, "--conf", conf, "--attach", conf}); rc == 0 {
		t.Fatal("--conf + --attach must fail")
	}
}

// The pin must beat findVMConf's newest-conf scan: two confs in the
// workdir, the pinned one older — an unpinned run would bind the
// newest, so the scan itself is the hazard the pin exists to defeat.
func TestFindVMConfScanPicksNewest(t *testing.T) {
	dir := t.TempDir()
	oldConf := filepath.Join(dir, "pinned.conf")
	newConf := filepath.Join(dir, "other.conf")
	os.WriteFile(oldConf, []byte("guest_os=\"linux\"\n"), 0o600)
	os.WriteFile(newConf, []byte("guest_os=\"linux\"\n"), 0o600)
	os.Chtimes(oldConf, time.Unix(1000, 0), time.Unix(1000, 0))
	os.Chtimes(newConf, time.Unix(2000, 0), time.Unix(2000, 0))

	cp, _, _, err := findVMConf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cp != newConf {
		t.Fatalf("scan picks %s, want the newest %s — this is the "+
			"lottery --conf exists to defeat", cp, newConf)
	}
}
