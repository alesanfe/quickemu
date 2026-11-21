package qespec

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// --- Result/RunOpt surface -------------------------------------------------

func TestResultAccessors(t *testing.T) {
	r := Result{Stdout: "o", Stderr: "e", Code: 0}
	if !r.OK() || r.Failed() || r.Out() != "o" || r.Combined() != "oe" {
		t.Fatalf("accessors %+v", r)
	}
	r.Code = 2
	if r.OK() || !r.Failed() {
		t.Fatal("code 2 must fail")
	}
}

func TestRunOptFields(t *testing.T) {
	var c runCfg
	Stdin("hello")(&c)
	Env("A=1", "B=2")(&c)
	InDir("/tmp")(&c)
	Timeout(9 * time.Second)(&c)
	if c.stdin != "hello" || len(c.env) != 2 || c.dir != "/tmp" ||
		c.tmo != 9*time.Second {
		t.Fatalf("cfg %+v", c)
	}
}

// --- runResolved execution matrix (QEM-003) --------------------------------
//
// RunArgv is the escape hatch for arbitrary binaries; the matrix below
// pins that dir/env/stdin/timeout/exit-code behave identically to Run
// (they share one spawn path since the helpers refactor).

func TestRunArgvDirEnvStdin(t *testing.T) {
	dir := t.TempDir()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	r := RunArgv(t, sh,
		[]RunOpt{InDir(dir), Env("QE_MATRIX=ok"), Stdin("stdin-bytes")},
		"-c", "cat; printf '|%s|%s' \"$QE_MATRIX\" \"$(pwd)\"")
	r.Contains(t, "stdin-bytes")
	if !strings.Contains(r.Stdout, "|ok|") {
		t.Fatalf("env not propagated: %q", r.Stdout)
	}
	if !strings.HasSuffix(strings.TrimSpace(r.Stdout), dir) {
		t.Fatalf("cwd %q, want %q", r.Stdout, dir)
	}
}

func TestRunArgvExitCode(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	r := RunArgv(t, sh, nil, "-c", "echo out; echo err >&2; exit 3")
	if r.Code != 3 || r.OK() || !r.Failed() {
		t.Fatalf("code=%d stdout=%q stderr=%q", r.Code, r.Stdout, r.Stderr)
	}
	if r.Out() != "out\n" || !strings.Contains(r.Stderr, "err") {
		t.Fatalf("streams split wrong: %+v", r)
	}
	r.CombinedContains(t, "out", "err")
}

// TestRunArgvTimeoutFails proves the timeout path really kills the
// child: runResolved calls t.Fatalf, which can only be observed from
// a subprocess (Goexit unwinds the test goroutine).
func TestRunArgvTimeoutFails(t *testing.T) {
	if os.Getenv("QE_QESPEC_HELPER") == "1" {
		sleep, err := exec.LookPath("sleep")
		if err != nil {
			os.Exit(0)
		}
		RunArgv(t, sleep, []RunOpt{Timeout(300 * time.Millisecond)}, "30")
		os.Exit(0) // unreachable: runResolved must Fatalf first
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestRunArgvTimeoutFails")
	cmd.Env = append(os.Environ(), "QE_QESPEC_HELPER=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("timeout did not fail the test:\n%s", out)
	}
	if !strings.Contains(string(out), "timed out") {
		t.Fatalf("timeout message missing:\n%s", out)
	}
}

func TestResultCombinedContains(t *testing.T) {
	r := Result{Stdout: "a", Stderr: "b"}
	r.CombinedContains(t, "a", "b")
}

// --- TestMain build mechanism (QEM-008) ------------------------------------

func TestParseEntries(t *testing.T) {
	got := parseEntries("# comment\nquickemu-cli quickemu\n\n" +
		"dev -\nqespec -\nquickemu-net quickemu-net\n" +
		"badline\nquickemu-launch quickemu-launch\n")
	want := map[string]string{
		"quickemu-cli":    "quickemu",
		"quickemu-net":    "quickemu-net",
		"quickemu-launch": "quickemu-launch",
	}
	if len(got) != len(want) {
		t.Fatalf("entries %v want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("entries[%q]=%q want %q", k, got[k], v)
		}
	}
	if _, ok := got["dev"]; ok {
		t.Fatal("'-' public name must be skipped")
	}
}

func TestBuildTargets(t *testing.T) {
	mains := []string{
		"example.com/repo/tools/dev",
		"example.com/repo/tools/qespec",
		"example.com/repo/tools/quickemu-cli",
		"example.com/repo/tools/quickemu-launch",
	}
	entries := map[string]string{"quickemu-cli": "quickemu"}
	got := buildTargets(mains, entries)
	var names []string
	for _, tg := range got {
		names = append(names, tg.name)
	}
	want := []string{"quickemu", "quickemu-cli", "quickemu-launch"}
	if len(names) != len(want) {
		t.Fatalf("targets %v want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("targets %v want %v", names, want)
		}
	}
	// Entry module must answer to BOTH spellings.
	var cliTargets int
	for _, tg := range got {
		if tg.importPath == "example.com/repo/tools/quickemu-cli" {
			cliTargets++
		}
	}
	if cliTargets != 2 {
		t.Fatalf("quickemu-cli built %d times, want 2 (libexec+entry names)", cliTargets)
	}
}

func TestBuildOneFailureIsLoud(t *testing.T) {
	// A bogus import path must surface the package and compiler output —
	// never a bare exit code that looks like a functional failure.
	err := buildOne(Root(), t.TempDir(), toolTarget{
		importPath: "example.com/does/not/exist",
		name:       "bogus",
	})
	if err == nil {
		t.Fatal("build of nonexistent package must fail")
	}
	if got := err.Error(); !strings.Contains(got, "bogus") ||
		!strings.Contains(got, "does/not/exist") {
		t.Fatalf("error lacks target identity: %v", got)
	}
}
