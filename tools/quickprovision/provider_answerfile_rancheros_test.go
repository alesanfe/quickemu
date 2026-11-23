package main

import (
	"strings"
	"testing"
)

// provider_answerfile_rancheros_test.go pins the unattended-install
// contract: the cloud-config must carry the sr0-guarded rc.local that
// runs ros install once, reports ROS_RC to ttyS0, and the installed
// config must carry no installer plumbing.

func TestRancherosConfigInstalledClean(t *testing.T) {
	out := renderRancherosConfig(&Profile{}, []string{"ssh-ed25519 AAAA"}, "", false)
	if !strings.HasPrefix(out, "#cloud-config\n") {
		t.Fatalf("missing cloud-config header: %q", out[:40])
	}
	for _, bad := range []string{"rc.local", "write_files", "ros install", "sr0"} {
		if strings.Contains(out, bad) {
			t.Fatalf("installed config leaks installer plumbing %q:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "ssh-ed25519 AAAA") {
		t.Fatal("ssh key missing from installed config")
	}
}

func TestRancherosConfigInstallerContract(t *testing.T) {
	out := renderRancherosConfig(&Profile{}, []string{"ssh-ed25519 AAAA"},
		"http://10.0.2.2:8080/config.yaml", true)
	for _, want := range []string{
		"/etc/rc.local",
		"[ -b /dev/sr0 ] || exit 0",  // guard: installed boot has no medium
		"wait-for-docker",            // ros install needs the docker image
		"ros install -f --no-reboot", // unattended flags
		"http://10.0.2.2:8080/config.yaml",
		`echo "ROS_RC=$?" > /dev/ttyS0`, // completion marker on serial
		"poweroff -f",                   // provider controls completion
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("boot config missing %q:\n%s", want, out)
		}
	}
	// The installer hook must never reach the installed config.
	clean := renderRancherosConfig(&Profile{}, nil, "", false)
	if strings.Contains(clean, "ROS_RC") || strings.Contains(clean, "ros install") {
		t.Fatal("installed config retains installer hook")
	}
}

func TestRancherosProviderContract(t *testing.T) {
	p := &rancherosConfigURL{}
	if p.id() != "rancheros-configurl" {
		t.Fatalf("id %q", p.id())
	}
	if !p.needsSecondBoot() || p.interactive() {
		t.Fatal("needs poweroff→disk-boot→ssh flow, no interactive phase")
	}
	c := p.completion()
	if c.kind != completePoweroff {
		t.Fatalf("completion kind %v", c.kind)
	}
	if c.failRegex != `ROS_RC=[1-9]` {
		t.Fatalf("failRegex %q — failed ros install must not read as success", c.failRegex)
	}
	if p.sshUser(&Profile{}) != "rancher" {
		t.Fatal("rancher is the stock account")
	}
	dropped := strings.Join(p.dropConfKeys(), ",")
	for _, k := range []string{"iso", "kernel", "initrd", "boot_args"} {
		if !strings.Contains(dropped, k) {
			t.Fatalf("dropConfKeys missing %s", k)
		}
	}
}

func TestRancherosInference(t *testing.T) {
	var p Profile
	p.System.OS = "rancheros"
	if got := inferProvider(&p); got != "rancheros-configurl" {
		t.Fatalf("rancheros → %q, want rancheros-configurl", got)
	}
	// Config-driven siblings without a proven install contract stay visual.
	for _, osid := range []string{"k3os", "taloslinux", "knoppix", "tails"} {
		p.System.OS = osid
		if got := inferProvider(&p); got == "rancheros-configurl" {
			t.Fatalf("%s wrongly mapped to rancheros-configurl", osid)
		}
	}
}
