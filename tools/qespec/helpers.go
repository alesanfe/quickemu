// Package qespec is the project test harness: the former ShellSpec
// suite ported to Go. Helpers here replace spec/spec_helper.sh,
// spec/e2e/support/e2e_lib.sh and the spec/fake-bin stubs — a single
// multicall binary (fakebin/) provides qemu-img/qemu-system/socat/
// xdg-open doubles dispatched on argv[0].
//
// Tests execute the real repo binaries: bin/<entry> and
// tools/<name>/<name>, self-bootstrapped by TestMain via `go build`.
package qespec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// ---------- repo paths ----------

var rootOnce sync.Once
var rootDir string

// Root returns the repo root (walks up to the dir holding go.work).
func Root() string {
	rootOnce.Do(func() {
		dir, err := os.Getwd()
		if err != nil {
			dir = "."
		}
		for {
			if st, err := os.Stat(filepath.Join(dir, "go.work")); err == nil && !st.IsDir() {
				rootDir = dir
				return
			}
			up := filepath.Dir(dir)
			if up == dir {
				rootDir, _ = os.Getwd()
				return
			}
			dir = up
		}
	})
	return rootDir
}

// Bin resolves a repo binary. When TestMain prepared a per-run build
// dir, ONLY that dir is consulted — a stale bin/ or tools/*/ artifact
// must never satisfy a test (freshness is the whole point). Without
// it (helpers used outside TestMain) the repo dev-tree paths apply.
func Bin(t *testing.T, name string) string {
	t.Helper()
	if p, ok := binPath(name); ok {
		return p
	}
	t.Fatalf("binary %q not found — run `go run ./tools/dev build`", name)
	return ""
}

// binPath resolves a repo binary without a *testing.T so fuzz targets
// and goroutines can use it. Same freshness rules as Bin.
func binPath(name string) (string, bool) {
	if testBinDir != "" {
		p := filepath.Join(testBinDir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, true
		}
		return "", false
	}
	for _, p := range []string{
		filepath.Join(Root(), "bin", name),
		filepath.Join(Root(), "tools", name, name),
	} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, true
		}
	}
	return "", false
}

// ---------- per-run test binary bootstrap (TestMain) ----------

// testBinDir is the fresh build dir TestMain populates before m.Run().
var testBinDir string

// toolTarget is one binary the suite builds: importPath is the go
// package, name the output filename inside the build dir.
type toolTarget struct {
	importPath string
	name       string
}

// qespecSkippedBins are tools/* main packages that are not products —
// the test harness itself and the dev task runner.
var qespecSkippedBins = map[string]bool{"dev": true, "qespec": true}

// parseEntries reads the tools/entries manifest — "<module> <public>"
// lines, comments and "-" public names skipped — into module→public.
func parseEntries(text string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		f := strings.Fields(l)
		if len(f) != 2 || f[1] == "-" {
			continue
		}
		out[f[0]] = f[1]
	}
	return out
}

// goBin resolves the toolchain that compiled this test binary —
// `go` is not guaranteed on PATH (nix shells, minimal CI images).
func goBin() string {
	if goroot := runtime.GOROOT(); goroot != "" {
		p := filepath.Join(goroot, "bin", "go")
		if st, err := os.Stat(p); err == nil && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return "go"
}

// workspaceModuleDirs parses the go.work `use (...)` block into the
// repo-relative module dirs — the tool modules are independent
// modules, so a ./tools/... pattern can never resolve from root.
func workspaceModuleDirs(root string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "go.work"))
	if err != nil {
		return nil, fmt.Errorf("read go.work: %w", err)
	}
	var dirs []string
	inUse := false
	for _, l := range strings.Split(string(raw), "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "use (":
			inUse = true
		case inUse && l == ")":
			inUse = false
		case inUse || strings.HasPrefix(l, "use "):
			f := strings.Fields(strings.TrimPrefix(l, "use"))
			if len(f) == 1 {
				dirs = append(dirs, f[0])
			}
		}
	}
	return dirs, nil
}

// mainImportPaths lists the import paths of every main package among
// the workspace modules under tools/ — the same set the ship manifest
// documents ("any other main package under tools/ ships to libexec").
func mainImportPaths(root string) ([]string, error) {
	dirs, err := workspaceModuleDirs(root)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, d := range dirs {
		if !strings.HasPrefix(d, "./tools/") || d == "./tools/qespec" {
			continue
		}
		cmd := exec.Command(goBin(), "list", "-f", `{{if eq .Name "main"}}{{.ImportPath}}{{end}}`, ".")
		cmd.Dir = filepath.Join(root, d)
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list %s: %w", d, err)
		}
		if ip := strings.TrimSpace(string(out)); ip != "" {
			paths = append(paths, ip)
		}
	}
	return paths, nil
}

// buildTargets computes the binary set: every product main package
// answers to its module dir name (the libexec name tools/<mod>/<mod>),
// and entry modules additionally answer to their public bin/ name —
// tests call Bin() with both spellings.
func buildTargets(importPaths []string, entries map[string]string) []toolTarget {
	var targets []toolTarget
	for _, ip := range importPaths {
		dir := ip[strings.LastIndex(ip, "/")+1:]
		if qespecSkippedBins[dir] {
			continue
		}
		targets = append(targets, toolTarget{ip, dir})
		if pub, ok := entries[dir]; ok && pub != dir {
			targets = append(targets, toolTarget{ip, pub})
		}
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].name < targets[j].name })
	return targets
}

// buildOne compiles a single target into dir — the error carries the
// package and the compiler output so a build failure is never mistaken
// for a functional test failure.
func buildOne(root, dir string, tg toolTarget) error {
	cmd := exec.Command(goBin(), "build", "-o", filepath.Join(dir, tg.name), tg.importPath)
	cmd.Dir = root
	// Import-path builds need the workspace: `qedev check` runs this
	// suite with GOWORK=off, and the repo root has no go.mod of its
	// own — pin go.work explicitly so the child resolves packages.
	cmd.Env = append(os.Environ(), "GOWORK="+filepath.Join(root, "go.work"))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build %s (%s): %v\n%s", tg.name, tg.importPath, err, out)
	}
	return nil
}

// prepareTestBinDir builds every product binary into a fresh temp dir —
// always, never incrementally — so a modified source can never be
// masked by a previous artifact. The flat layout doubles as the
// sibling-resolution layout FindTool expects (dir/<name> first), and
// QUICKEMU_DATA_DIR keeps DataFile pointed at the repo catalog.
// Two concurrent `go test` runs get independent dirs — no shared
// bin/ to race on.
func prepareTestBinDir() (string, error) {
	root := Root()
	paths, err := mainImportPaths(root)
	if err != nil {
		return "", err
	}
	entriesRaw, err := os.ReadFile(filepath.Join(root, "tools", "entries"))
	if err != nil {
		return "", fmt.Errorf("read tools/entries: %w", err)
	}
	targets := buildTargets(paths, parseEntries(string(entriesRaw)))
	if len(targets) == 0 {
		return "", fmt.Errorf("no product binaries discovered under tools/")
	}
	// The bin dir holds ~200M of tool binaries; on hosts where /tmp is
	// a small tmpfs this hits EDQUOT mid-build (the prov-e2e batch saw
	// exactly that). GOTMPDIR is already pointed at a disk-backed
	// scratch by the batch runner — prefer it over the tmpfs default.
	tmpRoot := os.Getenv("TMPDIR")
	if tmpRoot == "" {
		tmpRoot = os.Getenv("GOTMPDIR")
	}
	dir, err := os.MkdirTemp(tmpRoot, "qespec-bin-")
	if err != nil {
		return "", fmt.Errorf("create build dir: %w", err)
	}
	// Bounded parallelism: `go build` is cache-safe concurrently and
	// ~20 cold links would otherwise dominate the suite's startup.
	sem := make(chan struct{}, 8)
	errs := make(chan error, len(targets))
	var wg sync.WaitGroup
	for _, tg := range targets {
		wg.Add(1)
		go func(tg toolTarget) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := buildOne(root, dir, tg); err != nil {
				errs <- err
			}
		}(tg)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		os.RemoveAll(dir)
		return "", err
	}
	if err := os.Setenv("QUICKEMU_DATA_DIR", root); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("set QUICKEMU_DATA_DIR: %w", err)
	}
	return dir, nil
}

// ---------- running tools ----------

// Result captures one tool invocation.
type Result struct {
	Stdout string
	Stderr string
	Code   int
}

func (r Result) OK() bool         { return r.Code == 0 }
func (r Result) Failed() bool     { return r.Code != 0 }
func (r Result) Out() string      { return r.Stdout }
func (r Result) Combined() string { return r.Stdout + r.Stderr }

// Contains asserts substring presence in stdout.
func (r Result) Contains(t *testing.T, subs ...string) Result {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(r.Stdout, s) {
			t.Errorf("stdout missing %q\ngot: %.400s", s, r.Stdout)
		}
	}
	return r
}

// CombinedContains asserts substring presence in stdout+stderr — for
// tools that legitimately split the same diagnostic across both.
func (r Result) CombinedContains(t *testing.T, subs ...string) Result {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(r.Combined(), s) {
			t.Errorf("output missing %q\ngot: %.400s", s, r.Combined())
		}
	}
	return r
}

// ErrContains asserts substring presence in stderr.
func (r Result) ErrContains(t *testing.T, subs ...string) Result {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(r.Stderr, s) {
			t.Errorf("stderr missing %q\ngot: %.400s", s, r.Stderr)
		}
	}
	return r
}

// JSON decodes stdout (or the first {...} line when a human preamble
// precedes the payload) as a JSON value.
func (r Result) JSON(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &m); err == nil {
		return m
	}
	for _, l := range strings.Split(r.Stdout, "\n") {
		if strings.HasPrefix(l, "{") && json.Unmarshal([]byte(l), &m) == nil {
			return m
		}
	}
	t.Fatalf("stdout is not JSON: %.400s", r.Stdout)
	return nil
}

// Envelope asserts the v1 envelope keys and returns the parsed object.
func (r Result) Envelope(t *testing.T) map[string]any {
	t.Helper()
	m := r.JSON(t)
	for _, k := range []string{"schemaVersion", "command", "success", "data", "warnings", "errors", "meta"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("envelope missing key %q in %.300s", k, r.Stdout)
		}
	}
	if v, _ := m["schemaVersion"].(float64); v != 1 {
		t.Fatalf("schemaVersion %v != 1", m["schemaVersion"])
	}
	if _, ok := m["success"].(bool); !ok {
		t.Fatalf("envelope success is not bool: %.300s", r.Stdout)
	}
	if _, ok := m["errors"].([]any); !ok {
		t.Fatalf("envelope errors is not array: %.300s", r.Stdout)
	}
	return m
}

type runCfg struct {
	dir   string
	env   []string
	stdin string
	tmo   time.Duration
}

// RunOpt tweaks one invocation.
type RunOpt func(*runCfg)

func InDir(d string) RunOpt          { return func(c *runCfg) { c.dir = d } }
func Env(kv ...string) RunOpt        { return func(c *runCfg) { c.env = kv } }
func Stdin(s string) RunOpt          { return func(c *runCfg) { c.stdin = s } }
func Timeout(d time.Duration) RunOpt { return func(c *runCfg) { c.tmo = d } }

// runResolved is the single spawn path behind Run and RunArgv — one
// implementation so timeout/dir/env/stdin semantics can never drift.
func runResolved(t *testing.T, bin, label string, opts []RunOpt, args ...string) Result {
	t.Helper()
	cfg := runCfg{tmo: 60 * time.Second}
	for _, o := range opts {
		o(&cfg)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.tmo)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	if cfg.dir != "" {
		cmd.Dir = cfg.dir
	}
	if cfg.env != nil {
		cmd.Env = append(os.Environ(), cfg.env...)
	}
	if cfg.stdin != "" {
		cmd.Stdin = strings.NewReader(cfg.stdin)
	}
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	rc := 0
	if err != nil {
		// A deadline-killed child surfaces as *ExitError (signal:
		// killed) — check ctx FIRST so timeouts fail loudly instead
		// of masquerading as exit code -1.
		if ctx.Err() != nil {
			t.Fatalf("%s %v: timed out after %s", label, args, cfg.tmo)
		}
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		} else {
			t.Fatalf("%s %v: %v", label, args, err)
		}
	}
	return Result{Stdout: so.String(), Stderr: se.String(), Code: rc}
}

// Run executes bin-or-tool `name` and captures the result.
func Run(t *testing.T, name string, opts []RunOpt, args ...string) Result {
	t.Helper()
	return runResolved(t, Bin(t, name), name, opts, args...)
}

// RunArgv executes an arbitrary binary path (for isolated copies).
func RunArgv(t *testing.T, bin string, opts []RunOpt, args ...string) Result {
	t.Helper()
	return runResolved(t, bin, bin, opts, args...)
}

// ---------- fixtures ----------

// Write creates dir/name with the given contents.
func Write(t *testing.T, dir, name, contents string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// VMConf writes a minimal guest conf and returns its path.
func VMConf(t *testing.T, dir, extra string) string {
	t.Helper()
	return Write(t, dir, "vm.conf",
		"guest_os=\"linux\"\ndisk_img=\"disk.qcow2\"\niso=\"stub.iso\"\nram=\"256M\"\ndisplay=\"none\"\nboot=\"legacy\"\n"+extra)
}

// VMFixture builds the e2e_lib vm_fixture equivalent: conf + disk +
// stub iso under dir; returns the conf path. Uses real qemu-img when
// present, else writes a stand-in (non-boot tests only).
func VMFixture(t *testing.T, dir string) string {
	t.Helper()
	conf := VMConf(t, dir, "")
	disk := filepath.Join(dir, "disk.qcow2")
	if img, err := exec.LookPath("qemu-img"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, img, "create", "-f", "qcow2", disk, "64M").CombinedOutput(); err != nil {
			t.Fatalf("qemu-img create: %v\n%s", err, out)
		}
	} else if err := os.WriteFile(disk, []byte{0}, 0o644); err != nil {
		t.Fatalf("fixture disk: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stub.iso"), []byte("x"), 0o644); err != nil {
		t.Fatalf("fixture iso: %v", err)
	}
	return conf
}

// HTTPServer serves dir's files over a random localhost port; closed
// at test cleanup. Replaces `python3 -m http.server` + fixed ports.
func HTTPServer(t *testing.T, dir string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	t.Cleanup(srv.Close)
	return srv
}

// WaitFor polls cond until true or timeout; fails the test with msg.
func WaitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("%s (after %s)", msg, timeout)
}

// SocketExists reports whether path is a unix socket.
func SocketExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode()&os.ModeSocket != 0
}

// PidAlive wraps qelib-style liveness (EPERM = alive).
func PidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return qelib.Alive(pid)
}

// procByToken finds a live process whose /proc/<pid>/cmdline contains
// token — used by e2e cleanups to locate a QEMU whose pidfile is gone
// (it always carries `-name <vm>,process=<vm>` in argv).
func procByToken(t *testing.T, token string) int {
	t.Helper()
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		if strings.Contains(string(b), token) {
			return pid
		}
	}
	return 0
}

// VMState runs `quickemu --vm conf --status` and returns the first word.
func VMState(t *testing.T, conf string) string {
	t.Helper()
	r := Run(t, "quickemu", nil, "--vm", conf, "--status")
	if f := strings.Fields(r.Stdout); len(f) > 0 {
		return f[0]
	}
	return ""
}



// SpawnRealVM starts a REAL paused qemu-system-x86_64 standing in
// for the VM's guest: -S halts the CPU at reset, -name process=<name>
// gives /proc comm the VM name, and a real qcow2 drive inside dir
// carries the vmdir cmdline token — the same running-VM identity
// signals SpawnFakeVM faked with a renamed sleep, now genuine.
// Writes dir/<name>.pid. Self-skips without qemu-system/qemu-img.
func SpawnRealVM(t *testing.T, dir, name string) int {
	t.Helper()
	qemu, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		t.Skip("qemu-system-x86_64 not installed")
	}
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not installed")
	}
	disk := filepath.Join(dir, name+".qcow2")
	if out, err := exec.Command(qi,
		"create", "-q", "-f", "qcow2", disk, "1M").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img create: %v\n%s", err, out)
	}
	cmd := exec.Command(qemu,
		"-S", "-display", "none", "-monitor", "none", "-serial", "none",
		"-name", "guest="+name+",process="+name,
		"-drive", "file="+disk+",format=qcow2,if=virtio")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start qemu-system: %v", err)
	}
	pid := cmd.Process.Pid
	os.WriteFile(filepath.Join(dir, name+".pid"),
		[]byte(fmt.Sprint(pid)), 0o644)
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	// A bad arg kills QEMU at exec — require the process to survive a
	// settle window so no caller reads a dead pid as a live guest.
	time.Sleep(300 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("qemu died during startup: %v", err)
	}
	return pid
}

// SourceFile reads a repo file — the former grep-based audit specs.
func SourceFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(Root(), rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// SourceTree concatenates every non-test .go file in a package dir —
// the grep-based audit specs keep working after a package is split
// out of its original main.go.
func SourceTree(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(Root(), dir))
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	var buf strings.Builder
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(Root(), dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s/%s: %v", dir, e.Name(), err)
		}
		buf.Write(b)
	}
	return buf.String()
}

// ---------- fakebin ----------

var fakeOnce sync.Once
var fakeDir string
var fakeErr error

// FakeBinDir compiles tools/qespec/fakebin once and returns a dir with
// it linked under every stub name.
func FakeBinDir(t *testing.T) string {
	t.Helper()
	fakeOnce.Do(func() {
		fakeDir, fakeErr = os.MkdirTemp("", "qe-fakebin-")
		if fakeErr != nil {
			return
		}
		out := filepath.Join(fakeDir, "fakebin")
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-o", out, "./fakebin")
		cmd.Dir = filepath.Join(Root(), "tools", "qespec")
		if b, err := cmd.CombinedOutput(); err != nil {
			fakeErr = fmt.Errorf("build fakebin: %v\n%s", err, b)
			return
		}
		for _, n := range []string{"qemu-img", "qemu-system-x86_64", "socat", "xdg-open", "quickemu"} {
			dst := filepath.Join(fakeDir, n)
			if err := os.Link(out, dst); err != nil {
				if b2, err2 := os.ReadFile(out); err2 == nil {
					os.WriteFile(dst, b2, 0o755)
				}
			}
		}
	})
	if fakeErr != nil {
		t.Fatal(fakeErr)
	}
	return fakeDir
}

// WithFakeBin prepends the fake-bin dir to PATH for the test.
func WithFakeBin(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", FakeBinDir(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// ---------- environment probes ----------

func QemuAvailable() bool {
	_, err := exec.LookPath("qemu-system-x86_64")
	return err == nil
}

func QemuImgAvailable() bool {
	_, err := exec.LookPath("qemu-img")
	return err == nil
}

// KVMUsable probes /dev/kvm the way QEMU does — open O_RDWR. The node
// can exist but be restricted (GH runners before the udev rule, WSL2),
// so existence alone is not enough.
func KVMUsable() bool {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// UnixDial opens a unix socket (replaces socat in QMP tests).
func UnixDial(t *testing.T, sock string, payload string, readFor time.Duration) string {
	t.Helper()
	c, err := net.DialTimeout("unix", sock, 3*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", sock, err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	done := time.Now().Add(readFor)
	for time.Now().Before(done) {
		c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		chunk := make([]byte, 4096)
		n, err := c.Read(chunk)
		buf.Write(chunk[:n])
		if err == nil {
			continue
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			continue // slow peer — keep the window open until readFor
		}
		break
	}
	return buf.String()
}
