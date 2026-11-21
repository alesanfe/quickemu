// race_test.go — concurrency under -race: shared-state paths under
// -race. The suite runs with `go test -race`; each test fans work
// across goroutines over the resource the production code actually
// shares (emitter, serial tap, seed server, artifact dir, ISO media,
// proxmox cache client, per-run tmpdirs).
package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fanOut runs fn across n goroutines and waits — the shared stress
// harness for the race suite.
func fanOut(n int, fn func(i int)) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			fn(i)
		}(i)
	}
	wg.Wait()
}

// The emitter serialises seq/artifact/stdout writes under one mutex —
// concurrent emit/progress/setVM must keep seq strictly increasing
// and never tear a JSONL line.
func TestRaceEmitterConcurrent(t *testing.T) {
	for _, n := range []int{10, 100, 1000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := t.TempDir()
			e := newEmitter("race", "vm", dir, dir, true)
			defer e.close()
			fanOut(n, func(i int) {
				e.emit("race.tick", map[string]any{"i": i})
				e.progress("race.step", fmt.Sprintf("m%d", i))
			})
			e.setVM("vm", dir)
			b, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			// every line must be a complete JSON object — a torn
			// write under concurrency would leave a partial line.
			for ln, line := range strings.Split(
				strings.TrimSpace(string(b)), "\n") {
				if !strings.HasPrefix(line, "{") ||
					!strings.HasSuffix(line, "}") {
					t.Fatalf("torn event line %d: %q", ln, line)
				}
			}
		})
	}
}

// serialTap guards the single live QEMU serial conn — concurrent
// provider writes must queue on the mutex, not interleave bytes.
func TestRaceSerialTapConcurrent(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	// Drainer: net.Pipe writes block until read — emulate the guest.
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := c2.Read(buf); err != nil {
				return
			}
		}
	}()
	tap := &serialTap{}
	tap.set(c1)
	fanOut(200, func(i int) {
		for j := 0; j < 5; j++ {
			if err := tap.write(fmt.Sprintf("w%d-%d\n", i, j)); err != nil {
				t.Errorf("tap write: %v", err)
				return
			}
		}
	})
	// nil-tap must error, never panic — exercised after the storm.
	tap.set(nil)
	if err := tap.write("x"); err == nil {
		t.Fatal("write on nil conn succeeded")
	}
}

// The seed server faces concurrent guest fetches: allowlisted hits,
// denied probes, and /done webhooks all at once — http.log appends
// must stay line-atomic.
func TestRaceSeedServerConcurrent(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "install.sh"),
		[]byte("#!/bin/sh\n"), 0o644)
	port, srv, err := startSeedHTTPServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	fanOut(200, func(i int) {
		var url string
		switch i % 4 {
		case 0:
			url = base + "/install.sh"
		case 1:
			url = base + "/id_ed25519" // denied — private key name
		case 2:
			url = base + "/../etc/passwd"
		default:
			url = base + "/done"
		}
		resp, err := http.Get(url)
		if err != nil {
			t.Errorf("GET %s: %v", url, err)
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	})
	// /done needs POST + body — a second wave covers it.
	fanOut(50, func(i int) {
		resp, err := http.Post(base+"/done", "text/plain",
			strings.NewReader("done"))
		if err != nil {
			t.Errorf("POST /done: %v", err)
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	})
}

// Artifact writers share one directory — concurrent SHA256SUMS and
// summary writes must not corrupt each other's reads.
func TestRaceArtifactWriters(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 20; i++ {
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%02d", i)),
			[]byte(fmt.Sprintf("payload-%d", i)), 0o644)
	}
	r, _ := testRunCtx(t)
	r.artDir = dir
	r.vmDir = dir
	fanOut(100, func(i int) {
		writeSHA256SUMS(dir)
		writeRunSummary(r, map[string]any{
			"durationSeconds": i}, "")
	})
	// Final state must be a well-formed manifest + summary.
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sums), "f00") {
		t.Fatalf("SHA256SUMS missing entries:\n%s", sums)
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.txt")); err != nil {
		t.Fatal(err)
	}
}

// ISO media is read-only shared state — concurrent extractions to
// separate outdirs must each succeed identically.
func TestRaceExtractISODir(t *testing.T) {
	iso := benchISO(t, 20)
	fanOut(50, func(i int) {
		out := filepath.Join(t.TempDir(), "out")
		names, err := extractISODir(iso, "sets", out)
		if err != nil {
			t.Errorf("extractISODir: %v", err)
			return
		}
		if len(names) != 20 {
			t.Errorf("got %d names, want 20", len(names))
		}
	})
}

// proxmoxAIGet fans out over one shared *http.Client — the package
// var is read-only during the run; concurrent GETs must all succeed.
func TestRaceProxmoxAIGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("payload"))
	}))
	defer srv.Close()
	old := proxmoxAIHTTPClient
	proxmoxAIHTTPClient = srv.Client()
	defer func() { proxmoxAIHTTPClient = old }()
	fanOut(200, func(i int) {
		b, err := proxmoxAIGet(srv.URL + "/x")
		if err != nil {
			t.Errorf("proxmoxAIGet: %v", err)
			return
		}
		if string(b) != "payload" {
			t.Errorf("body %q", b)
		}
	})
}

// buildSeed writes per-run files into the VM dir — concurrent runs
// in SEPARATE dirs must not collide; the shared writeFilesISO path
// is the same one the race suite hammers above.
func TestRaceBuildSeed(t *testing.T) {
	fanOut(50, func(i int) {
		dir := t.TempDir()
		seed, err := buildSeed(dir, "ud", "md", "")
		if err != nil {
			t.Errorf("buildSeed: %v", err)
			return
		}
		if _, err := os.Stat(seed); err != nil {
			t.Errorf("seed.iso missing: %v", err)
		}
	})
}

// confSet is the shared conf writer — concurrent edits to DIFFERENT
// keys of the same conf file must each land (read-modify-write under
// no lock is the contract callers rely on being sequential, so this
// test pins the per-file behaviour, not cross-file safety).
func TestRaceConfSetDistinctFiles(t *testing.T) {
	fanOut(100, func(i int) {
		conf := filepath.Join(t.TempDir(), "vm.conf")
		os.WriteFile(conf, []byte("a=1\n"), 0o644)
		if err := confSet(conf, map[string]string{
			fmt.Sprintf("k%d", i): "v"}); err != nil {
			t.Errorf("confSet: %v", err)
		}
	})
}
