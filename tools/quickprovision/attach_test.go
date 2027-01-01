package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// resolveAttachTarget accepts a .conf path, a VM directory (flat or
// nested), and a bare VM name resolved under --dir.
func TestResolveAttachTarget(t *testing.T) {
	work := t.TempDir()
	// Flat layout: <work>/<name>.conf + <work>/<name>/ runtime dir.
	flat := filepath.Join(work, "alpha.conf")
	os.WriteFile(flat, []byte("guest_os=\"linux\"\n"), 0o600)
	// Nested layout: <work>/<name>/<name>.conf.
	nestedDir := filepath.Join(work, "beta")
	os.MkdirAll(nestedDir, 0o755)
	nested := filepath.Join(nestedDir, "beta.conf")
	os.WriteFile(nested, []byte("guest_os=\"linux\"\n"), 0o600)

	for arg, want := range map[string]string{
		flat:                        flat,
		"alpha.conf":                flat,
		"alpha":                     flat,
		nestedDir:                   nested,
		"beta":                      nested,
		filepath.Join(work, "beta"): nested,
	} {
		got, err := resolveAttachTarget(arg, work)
		if err != nil || got != want {
			t.Fatalf("attach %q → %q, %v (want %q)", arg, got, err, want)
		}
	}
	if _, err := resolveAttachTarget("missing", work); err == nil {
		t.Fatal("unknown name must error, not silently pick a conf")
	}
	if _, err := resolveAttachTarget("", work); err == nil {
		t.Fatal("empty --attach must error")
	}
}

func TestConfSSHForward(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	os.WriteFile(conf, []byte("port_forwards=\"2222:22 8080:80\"\n"), 0o600)
	if got := confSSHForward(conf); got != 2222 {
		t.Fatalf("forward → %d, want 2222", got)
	}
	os.WriteFile(conf, []byte("port_forwards=\"8080:80\"\n"), 0o600)
	if got := confSSHForward(conf); got != 0 {
		t.Fatalf("no :22 forward → %d, want 0", got)
	}
}

func TestQmpMonitorCmd(t *testing.T) {
	got := qmpMonitorCmd(`hostfwd_add tcp::2222-:22`)
	var parsed struct {
		Execute   string `json:"execute"`
		Arguments struct {
			CommandLine string `json:"command-line"`
		} `json:"arguments"`
	}
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("envelope not valid JSON: %v\n%s", err, got)
	}
	if parsed.Arguments.CommandLine != "hostfwd_add tcp::2222-:22" {
		t.Fatalf("command-line: %q", parsed.Arguments.CommandLine)
	}
}

// The attach provider's plan is reachability + provision + verify —
// never install or seal steps.
func TestPlanStepsAttach(t *testing.T) {
	got := planSteps(&attachProvider{}, &Profile{})
	want := []string{"attach", "wait-ssh", "provision", "verify"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("attach steps %v, want %v", got, want)
	}
	for _, banned := range []string{"resolve", "acquire-image", "seal", "shutdown", "scrub"} {
		for _, s := range got {
			if s == banned {
				t.Fatalf("attach plan must not contain %s", banned)
			}
		}
	}
}

// attachVM refuses to touch the VM when the profile carries no
// credentials — there is no run key on an installed guest.
func TestAttachVMNoCredentials(t *testing.T) {
	r, dir := testRunCtx(t)
	r.prov = &attachProvider{}
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	if err := r.attachVM(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "credentials") {
		t.Fatalf("attachVM without credentials: %v", err)
	}
}

// Stopped VM without a forward: the step writes the conf forward
// before attempting launch (which fails on the fake quickemu).
func TestAttachVMStoppedWritesForward(t *testing.T) {
	fakeTool(t, "quickemu", "exit 1")
	r, dir := testRunCtx(t)
	r.prov = &attachProvider{confPath: r.confPath}
	r.p.Identity.Password = "pw123"
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()

	err := r.attachVM(context.Background())
	if err == nil || !strings.Contains(err.Error(), "quickemu") {
		t.Fatalf("launch failure expected, got %v", err)
	}
	if got := confSSHForward(r.confPath); got != r.sshPort {
		t.Fatalf("conf forward = %d, want %d", got, r.sshPort)
	}
}

// Running VM WITH an existing forward: reuses it, never launches.
func TestAttachVMRunningReusesForward(t *testing.T) {
	fakeTool(t, "quickemu", "exit 1") // must never be called
	r, dir := testRunCtx(t)
	r.prov = &attachProvider{confPath: r.confPath}
	r.p.Identity.Password = "pw123"
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	// Pre-existing forward + a live pidfile → attach is a no-op.
	os.WriteFile(r.confPath, []byte(
		"guest_os=\"linux\"\nport_forwards=\"2222:22\"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(os.Getpid())), 0o600)

	if err := r.attachVM(context.Background()); err != nil {
		t.Fatalf("attachVM on running VM: %v", err)
	}
	if r.sshPort != 2222 {
		t.Fatalf("sshPort = %d, want reused 2222", r.sshPort)
	}
}

// Attach runs skip "resolve" — the step that opens the ops journal —
// so attachVM must register itself or the run is invisible to
// `status`/`cancel` and a dead worker leaves stale state forever.
func TestAttachVMOpensJournal(t *testing.T) {
	fakeTool(t, "quickemu", "exit 1")
	fakeTool(t, "quickemu-ops", `echo op-attach-1`)
	r, dir := testRunCtx(t)
	r.prov = &attachProvider{confPath: r.confPath}
	r.p.Identity.Password = "pw123"
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	os.WriteFile(r.confPath, []byte(
		"guest_os=\"linux\"\nport_forwards=\"2222:22\"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(os.Getpid())), 0o600)

	if err := r.attachVM(context.Background()); err != nil {
		t.Fatalf("attachVM: %v", err)
	}
	if r.opID != "op-attach-1" {
		t.Fatalf("opID = %q, want op-attach-1", r.opID)
	}
}

// Attach derives system.os from the conf's guest_os when the profile
// leaves it unset — the conf is the honest OS source for a guest the
// profile didn't install.
func TestAttachVMDerivesOS(t *testing.T) {
	fakeTool(t, "quickemu", "exit 1")
	r, dir := testRunCtx(t)
	r.prov = &attachProvider{confPath: r.confPath}
	r.p.Identity.Password = "pw123"
	r.p.System.OS = ""
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	os.WriteFile(r.confPath, []byte(
		"guest_os=\"macos\"\nport_forwards=\"2222:22\"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(os.Getpid())), 0o600)

	if err := r.attachVM(context.Background()); err != nil {
		t.Fatalf("attachVM: %v", err)
	}
	if r.p.System.OS != "macos" {
		t.Fatalf("system.os = %q, want macos derived from conf", r.p.System.OS)
	}
}

// A declared system.os acts as an expectation: a family mismatch
// against the conf's guest_os emits the OS_MISMATCH warning rather
// than silently gating platforms wrong.
func TestAttachVMOSMismatchWarns(t *testing.T) {
	fakeTool(t, "quickemu", "exit 1")
	r, dir := testRunCtx(t)
	r.prov = &attachProvider{confPath: r.confPath}
	r.p.Identity.Password = "pw123"
	r.p.System.OS = "windows-11"
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	os.WriteFile(r.confPath, []byte(
		"guest_os=\"linux\"\nport_forwards=\"2222:22\"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(os.Getpid())), 0o600)

	if err := r.attachVM(context.Background()); err != nil {
		t.Fatalf("attachVM: %v", err)
	}
	if r.p.System.OS != "windows-11" {
		t.Fatalf("declared system.os overwritten: %q", r.p.System.OS)
	}
	b, err := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "OS_MISMATCH") {
		t.Fatalf("no OS_MISMATCH warning in events:\n%s", b)
	}
}

// Same-family declared OS vs conf → no warning noise.
func TestAttachVMOSSameFamilyNoWarn(t *testing.T) {
	fakeTool(t, "quickemu", "exit 1")
	r, dir := testRunCtx(t)
	r.prov = &attachProvider{confPath: r.confPath}
	r.p.Identity.Password = "pw123"
	r.p.System.OS = "ubuntu"
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	os.WriteFile(r.confPath, []byte(
		"guest_os=\"linux\"\nport_forwards=\"2222:22\"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(os.Getpid())), 0o600)

	if err := r.attachVM(context.Background()); err != nil {
		t.Fatalf("attachVM: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "OS_MISMATCH") {
		t.Fatalf("spurious OS_MISMATCH for same family:\n%s", b)
	}
}

// Attach mode tolerates a profile without system.os/system.release;
// the pipeline profile loader still demands both.
func TestLoadProfileForAttachOmitsOS(t *testing.T) {
	dir := t.TempDir()
	pf := filepath.Join(dir, "p.toml")
	os.WriteFile(pf, []byte("[profile]\nname = \"a\"\n"+
		"[identity]\nusername = \"root\"\npassword = \"x\"\n"), 0o600)

	if _, err := loadProfile(pf); err == nil ||
		!strings.Contains(err.Error(), "system.os") {
		t.Fatalf("pipeline loader must still require system.os: %v", err)
	}
	p, err := loadProfileForAttach(pf)
	if err != nil {
		t.Fatalf("attach loader rejected os-less profile: %v", err)
	}
	if p.System.OS != "" {
		t.Fatalf("os = %q, want empty (attach derives at run time)", p.System.OS)
	}
	// Undeclared hostname must stay empty — attach never renames the VM.
	if p.Identity.Hostname != "" {
		t.Fatalf("hostname defaulted to %q — attach must keep it empty",
			p.Identity.Hostname)
	}
}

// Running VM WITHOUT a forward: asks the monitor for a live hostfwd;
// a failing qmp tool surfaces as an actionable error.
func TestAttachVMRunningHostfwd(t *testing.T) {
	fakeTool(t, "quickemu", "exit 1")
	r, dir := testRunCtx(t)
	r.prov = &attachProvider{confPath: r.confPath}
	r.p.Identity.Password = "pw123"
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	os.WriteFile(filepath.Join(dir, "vm.pid"),
		[]byte(fmt.Sprint(os.Getpid())), 0o600)

	fakeTool(t, "quickemu-qmp", "exit 1")
	err := r.attachVM(context.Background())
	if err == nil || !strings.Contains(err.Error(), "hostfwd") {
		t.Fatalf("expected hostfwd failure, got %v", err)
	}
}

// recordSkip lands in the event stream AND provision-results.json.
func TestProvisionSkipEvidence(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()

	r.recordSkip(provisionSkip{Section: "sysctl", Items: 2,
		Dialect: "windows", Reason: "no equivalent"})
	r.writeProvisionSkips()

	b, err := os.ReadFile(filepath.Join(r.artDir, "provision-results.json"))
	if err != nil {
		t.Fatalf("provision-results.json: %v", err)
	}
	var doc struct {
		Skips []provisionSkip `json:"skips"`
	}
	if err := json.Unmarshal(b, &doc); err != nil || len(doc.Skips) != 1 {
		t.Fatalf("skips doc: %v rows=%d", err, len(doc.Skips))
	}
	if doc.Skips[0].Section != "sysctl" || doc.Skips[0].Dialect != "windows" {
		t.Fatalf("skip row: %+v", doc.Skips[0])
	}
	ev, err := os.ReadFile(filepath.Join(r.artDir, "events.jsonl"))
	if err != nil || !strings.Contains(string(ev), "provision.skip") {
		t.Fatalf("provision.skip event missing: %v", err)
	}
}

// purposesInapplicable names the roles whose platform floor leaves
// the declared guest with an empty expansion.
func TestPurposesInapplicable(t *testing.T) {
	var p Profile
	p.System.OS = "windows"
	p.Provision.Purposes = []string{"docker", "python"}
	got := purposesInapplicable(&p)
	if len(got) != 2 {
		t.Fatalf("windows guest: inapplicable %v, want both linux-floored roles", got)
	}
	p.System.OS = "ubuntu-server"
	if got := purposesInapplicable(&p); len(got) != 0 {
		t.Fatalf("linux guest: %v, want none", got)
	}
}

// expectForbidden and validateProfile share the silent-type rule —
// sysctl emits its key's value, so it must NOT be classified silent
// (a drift between the two validators rejects a valid profile).
func TestExpectForbiddenDrift(t *testing.T) {
	// sysctl emits output — expect on it is meaningful.
	if expectForbidden(VerifyCheck{Type: "sysctl", Expect: "0", Path: "vm.swappiness"}) {
		t.Fatal("sysctl is output-emitting — expect must stay allowed")
	}
	// silent POSIX type + expect → forbidden.
	if !expectForbidden(VerifyCheck{Type: "service", Expect: "active", Service: "x"}) {
		t.Fatal("silent service check + expect must be forbidden")
	}
	// routeros-only gate keeps expect legal (ROS emits verdicts).
	if expectForbidden(VerifyCheck{
		Type: "service", Expect: "enabled", Service: "x",
		Platforms: []string{"routeros"},
	}) {
		t.Fatal("routeros-only service + expect must stay allowed")
	}
	// mixed platforms → forbidden.
	if !expectForbidden(VerifyCheck{
		Type: "service", Expect: "x", Service: "x",
		Platforms: []string{"routeros", "linux"},
	}) {
		t.Fatal("mixed routeros+linux gate must be forbidden")
	}
	// The map's silent set is exactly the POSIX/Windows silent types —
	// drift against the live compiler output is a real bug.
	for _, typ := range []string{
		"service", "file", "port", "http", "binary",
		"mount", "listener", "process",
	} {
		if !silentCheckTypes[typ] {
			t.Fatalf("silentCheckTypes missing %s", typ)
		}
	}
	// dns emits the resolved answer (expect can pin an address) and
	// sysctl emits the knob's value — neither is silent.
	if silentCheckTypes["dns"] || silentCheckTypes["sysctl"] ||
		silentCheckTypes["command"] ||
		silentCheckTypes["metric"] || silentCheckTypes["log"] {
		t.Fatal("output-emitting type classified silent")
	}
}

// Attach runs must never power off the user's VM.
func TestShutdownVMAttachNoop(t *testing.T) {
	r, _ := testRunCtx(t)
	r.prov = &attachProvider{}
	// A live pidfile pointing at the TEST process would make a real
	// shutdownVM try to kill us — the guard must return first.
	os.WriteFile(filepath.Join(r.vmDir, r.vmName+".pid"),
		[]byte(fmt.Sprint(os.Getpid())), 0o600)
	r.shutdownVM() // returns silently — no ssh, no signal
}

// Desktop zero-config defaults: a desktop-edition profile that never
// mentions autologin or visual_check loads with both ON (the VM boots
// to a session and the framebuffer is verified); explicit false in
// the TOML is a deliberate choice the loader must respect. Server
// editions get neither default.
func TestDesktopZeroConfigDefaults(t *testing.T) {
	write := func(body string) string {
		f := filepath.Join(t.TempDir(), "p.toml")
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	desktop := func(extra string) string {
		return "[system]\n" +
			"os = \"ubuntu\"\n" +
			"release = \"24.04\"\n" +
			"edition = \"desktop\"\n" + extra
	}
	// Absent keys -> defaults on for desktop.
	p, err := loadProfile(write(desktop("")))
	if err != nil {
		t.Fatalf("desktop profile rejected: %v", err)
	}
	if !p.Identity.Autologin {
		t.Fatal("desktop profile without the key must default autologin on")
	}
	if !p.Provision.VisualCheck {
		t.Fatal("desktop profile without the key must default visual_check on")
	}
	// Explicit false survives — IsDefined tells it apart from absent.
	explicit := "[identity]\nautologin = false\n" +
		"[provision]\nvisual_check = false\n"
	p, err = loadProfile(write(desktop(explicit)))
	if err != nil {
		t.Fatalf("explicit-false desktop profile rejected: %v", err)
	}
	if p.Identity.Autologin {
		t.Fatal("explicit autologin=false must be respected")
	}
	if p.Provision.VisualCheck {
		t.Fatal("explicit visual_check=false must be respected")
	}
	// Server edition — no desktop defaults at all.
	server := "[system]\n" +
		"os = \"ubuntu\"\n" +
		"release = \"24.04\"\n" +
		"edition = \"server\"\n"
	p, err = loadProfile(write(server))
	if err != nil {
		t.Fatalf("server profile rejected: %v", err)
	}
	if p.Identity.Autologin || p.Provision.VisualCheck {
		t.Fatal("server edition must not inherit desktop defaults")
	}
}
