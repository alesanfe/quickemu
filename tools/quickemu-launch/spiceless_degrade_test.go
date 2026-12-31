// spiceless_degrade_test.go — QEMU builds without spice-server (brew,
// macports — every macOS formula) must not get the -spice stack: the
// spicevmc chardevs kill the guest on start, so display=none degrades
// to plain headless sockets and the null audio backend.
package main

import (
	"strings"
	"testing"
)

// pinSpiceless overrides the compile-probe for one test — the probe
// itself is environment-dependent by design (TestMain pins it true
// suite-wide), degradation assertions need the false leg.
func pinSpiceless(t *testing.T) {
	t.Helper()
	old := qemuHasSpice
	qemuHasSpice = func(string) bool { return false }
	t.Cleanup(func() { qemuHasSpice = old })
}

func TestSpicelessDegrade(t *testing.T) {
	pinSpiceless(t)
	dir := t.TempDir()

	// display=none on a spiceless build: no -spice server, no
	// spicevmc/spiceport chardevs — the vdagent/webdav channels ride
	// spicevmc, so they leave with it. Monitor/serial/qga unix sockets
	// are display-independent and unaffected (qgaArgs coverage).
	for _, d := range []string{"none", "spice", "spice+vnc"} {
		a := spiceArgs(Conf{"display": d, "_vmdir": dir, "_vmname": "vm"}, dir, "vm", "linux")
		for _, tok := range a {
			if strings.Contains(tok, "spice") {
				t.Fatalf("display=%s spiceless argv carries spice token %q: %v", d, tok, a)
			}
		}
	}

	// The audio backend follows: spice audio dies with the rest of the
	// stack — the null backend keeps the guest sound card visible.
	a := audioArgs(Conf{"display": "none"}, "linux", OsTuning{})
	if !has(a, "none,id=audio0") || has(a, "spice,id=audio0") {
		t.Fatalf("spiceless audio backend %v", a)
	}
}

func TestSpicePresentKeepsStack(t *testing.T) {
	// The probe-pinned-true leg (TestMain default): the full stack is
	// emitted exactly as before — regression coverage for the gate.
	dir := t.TempDir()
	a := spiceArgs(Conf{"display": "none", "_vmdir": dir, "_vmname": "vm"}, dir, "vm", "linux")
	if !has(a, "-spice") || !has(a, "spicevmc") {
		t.Fatalf("spice-capable argv lost the stack %v", a)
	}
	aa := audioArgs(Conf{"display": "none"}, "linux", OsTuning{})
	if !has(aa, "spice,id=audio0") {
		t.Fatalf("spice-capable audio backend %v", aa)
	}
}
