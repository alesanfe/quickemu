package main

// tempdir_sweep_test.go — leaked-temp reaper for the suite. A test
// binary killed mid-run (SIGKILL, OOM, go test -timeout, hard VM
// hangs) never executes t.TempDir() cleanup, and a single leaked dir
// can hold hundreds of MB of extracted boot payloads; repeated kills
// filled the host disk (>100 GB) in one day. TestMain sweeps leftovers
// from dead runs before the suite starts.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// tempSweepMaxAge bounds how fresh a temp dir must be to count as live.
// Far beyond any single test's lifespan, short enough that killed-run
// leftovers cannot accumulate.
const tempSweepMaxAge = time.Hour

// staleTempName matches per-run temp shapes under os.TempDir():
// t.TempDir() emits <TestName><digits>, helpers emit diskfs_iso<digits>
// and qelaunch-test-reg<digits>. go-build dirs are excluded on purpose:
// a long suite may still re-exec its own binary out of one.
var staleTempName = regexp.MustCompile(`^(Test[A-Za-z0-9_]*|diskfs_iso|qelaunch-test-reg)\d+$`)

func TestMain(m *testing.M) {
	// spawnJanitor re-execs os.Executable() — under `go test` that is
	// THIS test binary. Without the dispatch the child would run the
	// whole suite again instead of watchdogging, and its own
	// janitor-spawning tests would recurse exponentially (observed:
	// load >200 from ~2^n test-binary trees in under a minute).
	if len(os.Args) > 1 && os.Args[1] == "janitor" {
		os.Exit(janitorMain(os.Args[2:]))
	}
	sweepStaleTestTempDirs(os.TempDir(), time.Now().Add(-tempSweepMaxAge))
	os.Exit(m.Run())
}

// sweepStaleTestTempDirs removes temp dirs whose whole subtree is older
// than cutoff. The subtree check (not just the dir's own mtime) keeps a
// concurrently-running suite's active workdirs — e.g. an e2e install
// still writing artifacts an hour in — out of the reaper's reach.
func sweepStaleTestTempDirs(dir string, cutoff time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !staleTempName.MatchString(e.Name()) {
			continue
		}
		root := filepath.Join(dir, e.Name())
		if tempDirFullyStale(root, cutoff) {
			_ = os.RemoveAll(root)
		}
	}
}

// tempDirFullyStale reports whether no entry under root was modified
// after cutoff — i.e. nothing is actively writing there anymore.
func tempDirFullyStale(root string, cutoff time.Time) bool {
	stale := true
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !stale {
			return nil
		}
		info, err := d.Info()
		if err == nil && info.ModTime().After(cutoff) {
			stale = false
			return filepath.SkipAll
		}
		return nil
	})
	return stale
}

func TestSweepStaleTestTempDirs(t *testing.T) {
	base := t.TempDir()
	cutoff := time.Now()

	staleDir := filepath.Join(base, "TestOldRun123456")
	liveDir := filepath.Join(base, "TestLiveRun654321")
	keptDir := filepath.Join(base, "keepme")
	for _, d := range []string{staleDir, liveDir, keptDir} {
		if err := os.MkdirAll(filepath.Join(d, "nested"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := cutoff.Add(-2 * tempSweepMaxAge)
	if err := os.Chtimes(staleDir, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(staleDir, "nested"), old, old); err != nil {
		t.Fatal(err)
	}
	// liveDir's own mtime is old but a file inside is fresh.
	if err := os.Chtimes(liveDir, old, old); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(liveDir, "nested", "artifact.log")
	if err := os.WriteFile(fresh, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	sweepStaleTestTempDirs(base, cutoff)

	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Errorf("stale dir not removed: %v", err)
	}
	if _, err := os.Stat(liveDir); err != nil {
		t.Errorf("active-subtree dir wrongly removed: %v", err)
	}
	if _, err := os.Stat(keptDir); err != nil {
		t.Errorf("non-matching dir wrongly removed: %v", err)
	}
}
