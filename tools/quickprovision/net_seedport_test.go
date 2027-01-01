package main

// net_seedport_test.go — startSeedHTTPServerPref: the resume rebind
// contract. A recorded port must be honored when free (baked-media
// installs can only resolve that one) and abandoned when taken
// (serial providers re-type the fresh URL, so any port works).

import (
	"fmt"
	"net"
	"net/http"
	"testing"
)

func TestSeedServerPrefBindsRecordedPort(t *testing.T) {
	// Reserve-then-release a port so the test knows one that is
	// almost certainly free without racing the kernel's assigner.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	want := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	port, srv, err := startSeedHTTPServerPref(t.TempDir(), want)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	if port != want {
		t.Fatalf("preferred port ignored: got %d want %d", port, want)
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/install.sh", port))
	if err != nil {
		t.Fatalf("server unreachable on recorded port: %v", err)
	}
	_ = resp.Body.Close()
}

func TestSeedServerPrefFallsBackWhenTaken(t *testing.T) {
	holder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	taken := holder.Addr().(*net.TCPAddr).Port

	port, srv, err := startSeedHTTPServerPref(t.TempDir(), taken)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	if port == taken {
		t.Fatalf("bound the taken port %d — the holder must win", taken)
	}
	if port == 0 {
		t.Fatal("no fallback port bound")
	}
}

func TestSeedServerZeroPrefStaysEphemeral(t *testing.T) {
	port, srv, err := startSeedHTTPServerPref(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	if port == 0 {
		t.Fatal("zero preference must still bind a real port")
	}
}

// The resume regression itself: a prior run's recorded port must
// leave the resumed runner with a live server on that very port —
// the state the ":0" serial line proved missing on 2026-12-31.
func TestResumeSeedServerRestart(t *testing.T) {
	dir := t.TempDir()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	want := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	r := &runCtx{artDir: dir, e: newEmitter("r", "vm", dir, dir, true)}
	r.resumeSeedServer(&runState{ArtPort: want})
	if r.seedSrv == nil {
		t.Fatal("recorded seed port did not restart the server")
	}
	defer func() { _ = r.seedSrv.Close() }()
	if r.artPort != want {
		t.Fatalf("artPort = %d, want the recorded %d", r.artPort, want)
	}
	if _, err := http.Get(fmt.Sprintf(
		"http://127.0.0.1:%d/install.sh", want)); err != nil {
		t.Fatalf("restarted seed unreachable on recorded port: %v", err)
	}
}

// No recorded port (legacy state.json, or a run that never reached
// prepare) must stay a no-op — binding one anyway would pin a port
// for the whole run with no consumer.
func TestResumeSeedServerNoRecordNoop(t *testing.T) {
	dir := t.TempDir()
	r := &runCtx{artDir: dir, e: newEmitter("r", "vm", dir, dir, true)}
	r.resumeSeedServer(&runState{})
	if r.seedSrv != nil || r.artPort != 0 {
		t.Fatal("zero recorded port must not start any server")
	}
}
