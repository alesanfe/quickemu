package main

// envchecks_net_test.go — regression battery for the net-* shell
// probes against stubbed guest tools. The defining case: busybox ip
// (cirros, openwrt-era images) implements no oneline flag for link
// objects — 'ip -o link show up' exits 0 with EMPTY output even when
// interfaces are up, so a probe built on -o reads healthy networking
// as down. The probe must pass against the words a real busybox
// prints, and must still fail when nothing but lo is up.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func netCheckSh(t *testing.T, id string) string {
	t.Helper()
	for _, c := range universalChecks {
		if c.id == id {
			return c.sh
		}
	}
	t.Fatalf("%s probe not in universalChecks", id)
	return ""
}

// busyboxIpStub mimics busybox v1.29's ip applet: any invocation whose
// args mention -o produces silence (the unimplemented oneline flag
// aborts the command without error), while plain 'link show up'
// prints the multi-line format busybox really emits — verified against
// the busybox binary extracted from the published cirros-0.5.0 image.
func busyboxIpStub(t *testing.T, dir string, linkUp bool) {
	t.Helper()
	body := `case "$*" in
*-o*) exit 0 ;;
esac
`
	if linkUp {
		body += `printf '1: lo: <LOOPBACK,UP,LOWER_UP> mtu 65536 qdisc noqueue qlen 1000\n    link/loopback 00:00:00:00:00:00 brd 00:00:00:00:00:00\n2: eth0: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500 qdisc mq qlen 1000\n    link/ether 52:54:00:12:34:56 brd ff:ff:ff:ff:ff:ff\n'
`
	}
	// linkUp=false prints nothing at all: 'link show up' filters
	// operstate, so a guest with every real interface down is silent.
	path := filepath.Join(dir, "ip")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("ip stub: %v", err)
	}
}

func runNetProbe(t *testing.T, sh, dir string) error {
	t.Helper()
	cmd := exec.Command("sh", "-c", sh)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return cmd.Run()
}

func TestNetLinkUpBusyboxIp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell probe harness")
	}
	sh := netCheckSh(t, "net-link-up")

	t.Run("passes with eth0 up through busybox ip", func(t *testing.T) {
		dir := t.TempDir()
		busyboxIpStub(t, dir, true)
		if err := runNetProbe(t, sh, dir); err != nil {
			t.Fatalf("net-link-up must pass on busybox guests with a link up: %v", err)
		}
	})

	t.Run("still fails when nothing but lo is up", func(t *testing.T) {
		dir := t.TempDir()
		busyboxIpStub(t, dir, false)
		if err := runNetProbe(t, sh, dir); err == nil {
			t.Fatal("net-link-up must fail when no real interface is up")
		}
	})
}

// TestFstabVerifyUnsupportedFlag: cirros 0.4 ships findmnt from
// util-linux 2.27 — 'findmnt --verify' does not exist there at all,
// the error goes to stderr, stdout stays empty, and the bare output
// grep read the missing flag as a broken fstab. A probe that cannot
// run on the guest's tooling must skip (77), not fail. The probe reads
// /etc/fstab by absolute path, so the test bind-mounts a controlled
// one inside a user+mount namespace; skips where namespaces are
// unavailable.
func TestFstabVerifyUnsupportedFlag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell probe harness")
	}
	if _, err := exec.LookPath("unshare"); err != nil {
		t.Skip("unshare unavailable")
	}
	sh := netCheckSh(t, "fstab-verify")
	dir := t.TempDir()

	// findmnt stub mimicking util-linux 2.27: no --verify at all.
	stub := `#!/bin/sh
case "$*" in
*--verify*) echo "findmnt: unrecognized option '--verify'" >&2; exit 1 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "findmnt"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	fstab := filepath.Join(dir, "fstab")
	if err := os.WriteFile(fstab, []byte("/dev/root / auto rw,noauto 0 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// shq single-quotes for the shell — %q is Go quoting and would
	// leave $ expandable inside the double quotes it emits.
	shq := func(s string) string {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	probe := fmt.Sprintf(
		"mount --bind %s /etc/fstab 2>/dev/null; PATH=%s:$PATH sh -c %s; rc=$?; echo rc=$rc",
		shq(fstab), shq(dir), shq(sh))
	cmd := exec.Command("unshare", "-rm", "sh", "-c", probe)
	out, err := cmd.CombinedOutput()
	t.Logf("probe: %s", out)
	if err != nil {
		t.Skipf("namespace unavailable: %v", err)
	}
	if !strings.Contains(string(out), "rc=77") {
		t.Fatalf("unsupported --verify must skip (77), got: %s", out)
	}
}
