package main

// envchecks_net_test.go — regression battery for the net-* shell
// probes against stubbed guest tools. The defining case: busybox ip
// (cirros, openwrt-era images) implements no oneline flag for link
// objects — 'ip -o link show up' exits 0 with EMPTY output even when
// interfaces are up, so a probe built on -o reads healthy networking
// as down. The probe must pass against the words a real busybox
// prints, and must still fail when nothing but lo is up.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
