package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func regEnv(t *testing.T) string {
	t.Helper()
	reg := filepath.Join(t.TempDir(), "ports")
	t.Setenv("QE_PORT_REGISTRY", reg)
	return reg
}

func TestRegistryReserveTakenRelease(t *testing.T) {
	reg := regEnv(t)
	me := os.Getpid()

	portRegistryReserve(55900, me, "i1", "vm-a")
	if !portRegistryTaken(55900) {
		t.Fatal("reserved port must be taken")
	}
	b, _ := os.ReadFile(filepath.Join(reg, "55900"))
	var pid int
	fmt.Sscanf(string(b), "%d", &pid)
	if pid != me {
		t.Fatalf("record pid=%d want %d", pid, me)
	}

	portRegistryRelease(me)
	if portRegistryTaken(55900) {
		t.Fatal("released port must be free")
	}
}

// A record owned by a dead pid is treated as free AND removed —
// stale leases must not hold ports hostage.
func TestRegistryReclaimsDeadOwner(t *testing.T) {
	reg := regEnv(t)
	os.MkdirAll(reg, 0o755)
	os.WriteFile(filepath.Join(reg, "55901"),
		[]byte("1073741824 1 i vm-b\n"), 0o644)
	if portRegistryTaken(55901) {
		t.Fatal("dead owner must not hold the port")
	}
	if _, err := os.Stat(filepath.Join(reg, "55901")); !os.IsNotExist(err) {
		t.Fatal("stale record must be removed")
	}
}

// Garbage in the record (no parseable pid) is the same as dead.
func TestRegistryGarbageRecordReclaimed(t *testing.T) {
	reg := regEnv(t)
	os.MkdirAll(reg, 0o755)
	os.WriteFile(filepath.Join(reg, "55902"), []byte("junk\n"), 0o644)
	if portRegistryTaken(55902) {
		t.Fatal("garbage record must not hold the port")
	}
}

// Release only drops records owned by the pid — records of other
// owners are left for Taken() to reclaim.
func TestRegistryReleaseOwnerScoped(t *testing.T) {
	regEnv(t)
	me := os.Getpid()
	portRegistryReserve(55903, me, "i1", "a")
	reg := portRegistry()
	os.WriteFile(filepath.Join(reg, "55904"),
		[]byte("1073741824 1 i b\n"), 0o644)
	portRegistryRelease(me)
	if portRegistryTaken(55903) {
		t.Fatal("own reservation must be released")
	}
	if _, err := os.Stat(filepath.Join(reg, "55904")); err != nil {
		t.Fatal("foreign record must survive release")
	}
}

// A live lock owner can never be stolen: the second acquirer retries
// (~5s) then reports the lock timeout, matching get_port's -1.
func TestRegistryLockTimeout(t *testing.T) {
	regEnv(t)
	if !portRegistryLock() {
		t.Fatal("first lock failed")
	}
	defer portRegistryUnlock()
	if portRegistryLock() {
		portRegistryUnlock()
		t.Fatal("live lock must not be stolen")
	}
	if p := getPort(5900, 3, os.Getpid(), "vm"); p != -1 {
		t.Fatalf("getPort under held lock: %d, want -1", p)
	}
}

func TestPlanPortScansDoNotMutateRegistry(t *testing.T) {
	reg := regEnv(t)
	if p := firstFreePortMode("", 22220, 22229, "vm", false); p == "" {
		t.Fatal("plan firstFreePortMode found no port")
	}
	if p := getPortMode(22900, 9, os.Getpid(), "vm", false); p <= 0 {
		t.Fatalf("plan getPortMode found no port: %d", p)
	}
	if _, err := os.Stat(reg); !os.IsNotExist(err) {
		t.Fatalf("plan scans created the port registry: %v", err)
	}
}

func TestPlanPortScansDoNotDoubleAllocateWithinOnePlan(t *testing.T) {
	regEnv(t)
	oldListen := netListen
	netListen = func(_, _ string) (net.Listener, error) {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	defer func() { netListen = oldListen }()
	c := Conf{}
	first := firstFreePortMode("", 22220, 22229, "vm", false, c)
	second := firstFreePortMode("", 22220, 22229, "vm", false, c)
	if first == "" || second == "" || first == second {
		t.Fatalf("plan port probes double-allocated: first=%q second=%q", first, second)
	}
}

// The read-only scan treats a dead owner reservation as free but
// leaves reaping to a real launch - even corrective cleanup is a write.
func TestPlanPortScanLeavesStaleRecordInPlace(t *testing.T) {
	reg := regEnv(t)
	os.MkdirAll(reg, 0o755)
	dead := filepath.Join(reg, "22220")
	os.WriteFile(dead, []byte("1073741824 1 i vm-b\n"), 0o644)
	// Stub the TCP probe so host port state cannot make the scan skip
	// 22220 for reasons unrelated to the stale registry record.
	oldListen := netListen
	netListen = func(_, _ string) (net.Listener, error) {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	defer func() { netListen = oldListen }()
	if p := firstFreePortMode("", 22220, 22229, "vm", false); p != "22220" {
		t.Fatalf("dead reservation must not block the plan pick: %q", p)
	}
	if _, err := os.Stat(dead); err != nil {
		t.Fatalf("plan scan reaped the stale reservation: %v", err)
	}
}

// get_port reservations are global: a port taken via getPort must be
// skipped by firstFreePort's scan, and a fully-reserved range reads
// as exhausted.
func TestFirstFreePortSkipsRegistryTaken(t *testing.T) {
	regEnv(t)
	oldListen := netListen
	netListen = func(_, _ string) (net.Listener, error) {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	defer func() { netListen = oldListen }()
	me := os.Getpid()
	portRegistryLock()
	portRegistryReserve(22220, me, "i", "other")
	portRegistryUnlock()
	if p := firstFreePort("", 22220, 22229, "vm"); p != "22221" {
		t.Fatalf("firstFreePort must skip registry-taken port: %q", p)
	}
	portRegistryRelease(me)
}

// QE-256: persistent range reservations — the allocation scan must
// never hand out a port inside a reserved interval, in either mode.
func TestFirstFreePortHonorsRangeReservations(t *testing.T) {
	regEnv(t)
	oldListen := netListen
	netListen = func(_, _ string) (net.Listener, error) {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	defer func() { netListen = oldListen }()
	// Reserve 22220-22224 persistently (pidless — no live process
	// backs it, which is exactly what makes it a range reservation).
	if err := qelib.WritePortRanges(portRegistry(), []qelib.PortRange{
		{Lo: 22220, Hi: 22224, Owner: "infra"},
	}); err != nil {
		t.Fatal(err)
	}
	// Run mode: the pick must skip the whole interval.
	if p := firstFreePort("", 22220, 22229, "vm"); p != "22225" {
		t.Fatalf("run-mode pick must skip the reserved range: %q", p)
	}
	// The run-mode pick reserved 22225 for this process — release it
	// so the plan-mode assertion observes the range exclusion alone.
	portRegistryRelease(os.Getpid())
	// Plan mode: same exclusion without touching the registry.
	if p := firstFreePortMode("", 22220, 22229, "vm", false); p != "22225" {
		t.Fatalf("plan-mode pick must skip the reserved range: %q", p)
	}
	// A range swallowing the whole scan window reads as exhausted.
	if err := qelib.WritePortRanges(portRegistry(), []qelib.PortRange{
		{Lo: 22220, Hi: 22229, Owner: "infra"},
	}); err != nil {
		t.Fatal(err)
	}
	if p := firstFreePortMode("", 22220, 22229, "vm", false); p != "" {
		t.Fatalf("fully reserved window must exhaust: %q", p)
	}
}
