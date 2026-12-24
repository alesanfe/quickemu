package main

import (
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// QE-265: broken-rule diagnosis — every finding kind, the inert-network
// footgun, and the collision matrices.

func TestNetModeRendersForwards(t *testing.T) {
	for _, c := range []struct {
		conf map[string]string
		want bool
	}{
		{map[string]string{}, true},                        // default user net
		{map[string]string{"network": "restrict"}, true},
		{map[string]string{"network": "slirp"}, true},
		{map[string]string{"network": "none"}, false},
		{map[string]string{"network": "passt"}, false},
		{map[string]string{"network": "qenet:main"}, false},
		{map[string]string{"bridge": "br0"}, false},        // bridge key overrides
		{map[string]string{"network": "", "bridge": "br0"}, false},
	} {
		if got := netModeRendersForwards(c.conf); got != c.want {
			t.Errorf("netModeRendersForwards(%v) = %v, want %v", c.conf, got, c.want)
		}
	}
}

func findingsByKind(fs []portFinding) map[string]int {
	out := map[string]int{}
	for _, f := range fs {
		out[f.Kind]++
	}
	return out
}

func TestDiagnoseFwdConf(t *testing.T) {
	// Inert network — the silent footgun is an error.
	fs := diagnoseFwdConf(map[string]string{
		"port_forwards": "8080:80", "network": "none",
	}, nil)
	if findingsByKind(fs)["inert-network"] != 1 {
		t.Fatalf("inert-network missing: %+v", fs)
	}
	// Clean conf — no findings.
	fs = diagnoseFwdConf(map[string]string{"port_forwards": "8080:80"}, nil)
	if len(fs) != 0 {
		t.Fatalf("clean conf must produce no findings: %+v", fs)
	}
	// Malformed token.
	fs = diagnoseFwdConf(map[string]string{"port_forwards": "garbage"}, nil)
	if findingsByKind(fs)["malformed"] != 1 {
		t.Fatalf("malformed missing: %+v", fs)
	}
	// Self-collision: tcp-only + both on one host port.
	fs = diagnoseFwdConf(map[string]string{"port_forwards": "8080:80/tcp 8080:90"}, nil)
	if findingsByKind(fs)["self-collision"] != 1 {
		t.Fatalf("self-collision missing: %+v", fs)
	}
	// tcp + udp on the same port do NOT collide.
	fs = diagnoseFwdConf(map[string]string{"port_forwards": "8080:80/tcp 8080:90/udp"}, nil)
	if len(fs) != 0 {
		t.Fatalf("tcp+udp coexistence must be clean: %+v", fs)
	}
	// Foreign occupation.
	fs = diagnoseFwdConf(map[string]string{"port_forwards": "8080:80"},
		map[int]string{8080: "another process"})
	if findingsByKind(fs)["host-occupied"] != 1 {
		t.Fatalf("host-occupied missing: %+v", fs)
	}
	// No port_forwards — nothing at all, not even inert-network.
	fs = diagnoseFwdConf(map[string]string{"network": "none"}, nil)
	if len(fs) != 0 {
		t.Fatalf("no forwards no findings: %+v", fs)
	}
}

func TestCrossVMCollision(t *testing.T) {
	mine := []qelib.FwdRule{{Host: 8080, Guest: 80, Proto: "both"}}
	others := map[string][]qelib.FwdRule{
		"vm2": {{Host: 8080, Guest: 8080, Proto: "tcp"}},
		"vm3": {{Host: 9090, Guest: 90, Proto: "both"}},
	}
	fs := crossVMCollision("vm1", mine, others)
	if len(fs) != 1 || fs[0].Kind != "cross-vm-collision" || fs[0].Severity != "warn" {
		t.Fatalf("collision = %+v", fs)
	}
	// Self excluded — same VM name never collides with itself.
	fs = crossVMCollision("vm1", mine, map[string][]qelib.FwdRule{"vm1": mine})
	if len(fs) != 0 {
		t.Fatalf("self must be excluded: %+v", fs)
	}
	// Disjoint — nothing.
	fs = crossVMCollision("vm1", mine, map[string][]qelib.FwdRule{"vm2": {{Host: 8081, Guest: 80, Proto: "both"}}})
	if len(fs) != 0 {
		t.Fatalf("disjoint must be clean: %+v", fs)
	}
	// tcp vs udp on the same host port across VMs is fine.
	fs = crossVMCollision("vm1",
		[]qelib.FwdRule{{Host: 8080, Guest: 80, Proto: "tcp"}},
		map[string][]qelib.FwdRule{"vm2": {{Host: 8080, Guest: 80, Proto: "udp"}}})
	if len(fs) != 0 {
		t.Fatalf("tcp/udp cross-VM coexistence must be clean: %+v", fs)
	}
}
