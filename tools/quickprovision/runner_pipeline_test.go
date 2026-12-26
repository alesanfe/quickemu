package main

// runner_pipeline_test.go — the run pipeline: cmd*/dispatch arms, runSteps over fakes (provider stub + quickemu PATH stub + dead-pid pidfile + in-process sshd), resume/cancel/visual-fallback, verify selection.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ---- cmdReconfigure error branches (emitErr seam) -------------------

func TestCmdReconfigureErrorBranches(t *testing.T) {
	recs := stubEmitErr(t)
	// Missing both flags.
	if rc := cmdReconfigure(nil); rc != 1 || lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("no args rc=%d err=%v", rc, lastErr(recs))
	}
	// Unparseable profile.
	bad := filepath.Join(t.TempDir(), "bad.toml")
	os.WriteFile(bad, []byte("this is not = toml ["), 0o600)
	recs = stubEmitErr(t)
	if rc := cmdReconfigure([]string{"--profile", bad,
		"--vmdir", t.TempDir()}); rc != 1 || lastErr(recs).code != "BAD_PROFILE" {
		t.Fatalf("bad profile rc=%d err=%v", rc, lastErr(recs))
	}
	// Valid profile, unknown provider.
	pf := writeProfile(t, `[system]
os="debian"
release="12"
[automation]
provider="bogus-provider"
`)
	recs = stubEmitErr(t)
	if rc := cmdReconfigure([]string{"--profile", pf,
		"--vmdir", t.TempDir()}); rc != 1 || lastErr(recs).code != "NO_PROVIDER" {
		t.Fatalf("no provider rc=%d err=%v", rc, lastErr(recs))
	}
	// Valid provider but a bogus --repair-approve level.
	pf2 := writeProfile(t, `[system]
os="debian"
release="12"
[automation]
provider="nocloud-image"
`)
	recs = stubEmitErr(t)
	if rc := cmdReconfigure([]string{"--profile", pf2,
		"--vmdir", t.TempDir(), "--repair-approve", "yolo"}); rc != 1 ||
		lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("bad approve rc=%d err=%v", rc, lastErr(recs))
	}
}

// reconfigureRun: a completed state with no sshPort cannot reach the
// guest — fail before touching artifacts.
func TestReconfigureRunNoSSHPort(t *testing.T) {
	recs := stubEmitErr(t)
	vmdir, _, p := reconfigureFixture(t, 0)
	prov := NewTestProvider(t, "debian-preseed")
	if rc := reconfigureRun(p, prov, t.TempDir(), vmdir, ""); rc != 1 ||
		lastErr(recs).code != "RECONFIGURE" {
		t.Fatalf("no-port rc=%d err=%v", rc, lastErr(recs))
	}
}

// The reconf-* artifact dir lives under .quickprovision — a read-only
// journal dir makes MkdirAll fail and the run must report it, not
// panic or limp on.
func TestReconfigureRunArtifactsBlocked(t *testing.T) {
	recs := stubEmitErr(t)
	srv := startSSHServerPassword(t, func(string) (string, int) { return "", 0 })
	vmdir, _, p := reconfigureFixture(t, srv.port())
	qp := filepath.Join(vmdir, ".quickprovision")
	if err := os.Chmod(qp, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(qp, 0o755) })
	prov := NewTestProvider(t, "debian-preseed")
	if rc := reconfigureRun(p, prov, t.TempDir(), vmdir, ""); rc != 1 ||
		!strings.Contains(lastErr(recs).msg, "artifacts") {
		t.Fatalf("blocked artifacts rc=%d err=%v", rc, lastErr(recs))
	}
}

// ---- cmdPlan: visual warning + provision.files stat loop --------------

func TestCmdPlanVisualWarningAndFiles(t *testing.T) {
	recs := stubEmitErr(t)
	dir := t.TempDir()
	// One readable source, one missing — both stat branches run.
	os.WriteFile(filepath.Join(dir, "f.txt"), []byte("data"), 0o600)
	pf := writeProfile(t, `[system]
os = "ubuntu"
release = "24.04"
[automation]
provider = "ubuntu-autoinstall"
allow_visual_install = true
[[provision.files]]
source = "f.txt"
destination = "/etc/f.txt"
[[provision.files]]
source = "missing.bin"
destination = "/etc/m.bin"
`)
	// The profile's dir must hold f.txt — writeProfile uses its own
	// TempDir, so copy the fixture next to it.
	os.WriteFile(filepath.Join(filepath.Dir(pf), "f.txt"),
		[]byte("data"), 0o600)
	if rc := cmdPlan([]string{"--profile", pf}); rc != 0 {
		t.Fatalf("cmdPlan rc=%d errs=%v", rc, *recs)
	}
}

// ---- cmdResume: attach override + provider/approve failures ------------

func resumeState(t *testing.T, vmdir, profile string, st runState) {
	t.Helper()
	d := filepath.Join(vmdir, ".quickprovision", st.RunID)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	st.Profile = profile
	b, _ := json.Marshal(st)
	if err := os.WriteFile(filepath.Join(d, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCmdResumeErrorBranches(t *testing.T) {
	// attach-provider state skips pickProvider and hits the
	// --repair-approve validation instead.
	recs := stubEmitErr(t)
	vdir := t.TempDir()
	pf := writeProfile(t, `[system]
os = "debian"
release = "12"
[automation]
provider = "nocloud-image"
`)
	resumeState(t, vdir, pf, runState{
		RunID: "run-att", Status: "paused",
		Provider: "attach", ConfPath: filepath.Join(vdir, "vm.conf")})
	if rc := cmdResume([]string{"--vmdir", vdir,
		"--repair-approve", "bogus"}); rc != 1 || lastErr(recs).code != "BAD_ARGS" {
		t.Fatalf("attach+approve rc=%d err=%v", rc, lastErr(recs))
	}

	// Non-attach state with an unknown provider → NO_PROVIDER.
	recs = stubEmitErr(t)
	pf2 := writeProfile(t, `[system]
os = "debian"
release = "12"
[automation]
provider = "bogus-provider"
`)
	resumeState(t, vdir, pf2, runState{
		RunID: "run-bad", Status: "paused"})
	if rc := cmdResume([]string{"--vmdir", vdir}); rc != 1 ||
		lastErr(recs).code != "NO_PROVIDER" {
		t.Fatalf("no-provider rc=%d err=%v", rc, lastErr(recs))
	}
}

// ---- dispatch: every subcommand arm reaches its cmd* function ---------

func TestDispatchSubcommandArms(t *testing.T) {
	recs := stubEmitErr(t)
	// Each arm with no args hits its BAD_ARGS/lookup path through the
	// stubbed emitErr — covering the switch itself, not the cmd body
	// (those have dedicated tests).
	for _, sub := range []string{
		"validate", "run", "list", "verify-artifacts",
		"cancel", "resume", "reconfigure",
	} {
		before := len(*recs)
		dispatch([]string{"quickprovision", sub})
		if len(*recs) == before {
			t.Fatalf("%s produced no emitErr", sub)
		}
	}
}

func TestAcquireConfReuse(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.prov = NewTestProvider(t, "debian-preseed")
	r.confPath = filepath.Join(dir, "vm.conf")
	if err := r.acquire(context.Background()); err != nil {
		t.Fatalf("acquire reuse: %v", err)
	}
	// opID stays "" when quickemu-ops isn't built — the reuse path
	// tolerates a missing journal binary by design.
}

// installDiagnostics packages the failure evidence — serial tail,
// seed-request tail, screenshot slot — into the run.diagnostics
// payload plus the legacy prose blob.

func TestLaunchQuickemuError(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.prov = NewTestProvider(t, "debian-preseed")
	r.confPath = filepath.Join(dir, "vm.conf")
	os.WriteFile(r.confPath, []byte("guest_os=debian\n"), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.launch(ctx); err == nil {
		t.Fatal("canceled ctx launched cleanly?")
	}
}

// launch's pidfile deadline: quickemu returns but no .pid ever
// materialises → named timeout error via the launchWait seam.

func TestLaunchNoPidfile(t *testing.T) {
	old := launchWait
	launchWait = 300 * time.Millisecond
	defer func() { launchWait = old }()

	r, dir := testRunCtx(t)
	r.artDir = filepath.Join(dir, "art")
	os.MkdirAll(r.artDir, 0o755)
	r.e = newEmitter(r.runID, r.vmName, r.vmDir, r.artDir, true)
	defer r.e.close()
	r.prov = NewTestProvider(t, "debian-preseed")
	r.confPath = filepath.Join(dir, "vm.conf")
	os.WriteFile(r.confPath, []byte("guest_os=debian\n"), 0o600)

	// quickemu is either absent (toolOut error — acceptable) or exits
	// without spawning (pidfile never appears → deadline error).
	err := r.launch(context.Background())
	if err == nil {
		t.Fatal("launch succeeded with no pidfile")
	}
	if !strings.Contains(err.Error(), "quickemu") &&
		!strings.Contains(err.Error(), "did not start") {
		t.Fatalf("unexpected launch error: %v", err)
	}
}

// toolOut/toolRunEnv resolve siblings then exec — a missing binary
// and a failing child each surface through the error return.

func TestVerifyCheckExpansion(t *testing.T) {
	// stepChecks: prefix + field propagation + unnamed steps.
	v := VerifyCheck{Name: "boot", Severity: "warning",
		TimeoutSec: 30, Platforms: []string{"linux"},
		Steps: []VerifyCheck{
			{Name: "first"},
			{Name: "", Severity: "required"},
		}}
	steps := stepChecks(v)
	if len(steps) != 2 || steps[0].Name != "boot-first" ||
		steps[1].Name != "boot-step-2" {
		t.Fatalf("names=%v", []string{steps[0].Name, steps[1].Name})
	}
	if steps[0].Severity != "warning" || steps[0].TimeoutSec != 30 ||
		steps[0].Platforms[0] != "linux" {
		t.Fatal("marker fields not propagated")
	}
	if steps[1].Severity != "required" { // explicit wins
		t.Fatal("explicit severity overwritten")
	}

	// chainChecks: step N needs step N-1; first needs marker needs.
	chain := chainChecks(VerifyCheck{Name: "c", Needs: []string{"base"},
		Steps: []VerifyCheck{{Name: "a"}, {Name: "b"}}})
	if len(chain[0].Needs) != 1 || chain[0].Needs[0] != "base" {
		t.Fatalf("first needs=%v", chain[0].Needs)
	}
	// Only the FIRST step inherits marker needs — later steps chain
	// to their predecessor alone (marker needs already gate step 1).
	if len(chain[1].Needs) != 1 || chain[1].Needs[0] != "c-a" {
		t.Fatalf("second needs=%v", chain[1].Needs)
	}

	// groupChecks: shared marker needs, no inter-step chaining.
	grp := groupChecks(VerifyCheck{Name: "g", Needs: []string{"base"},
		Steps: []VerifyCheck{{Name: "a"}, {Name: "b"}}})
	for _, s := range grp {
		if len(s.Needs) != 1 || s.Needs[0] != "base" {
			t.Fatalf("group step needs=%v", s.Needs)
		}
	}

	// deriveChecks per archetype — names/types/overrides.
	atoms := func(d string) []VerifyCheck {
		return deriveChecks(VerifyCheck{Name: "docker", Derive: d,
			Severity: "info"})
	}
	tool := atoms("tool")
	if len(tool) != 2 || tool[0].Name != "docker-installed" ||
		tool[0].Type != "binary" || tool[1].Name != "docker-runnable" {
		t.Fatalf("tool atoms=%v", tool)
	}
	daemon := atoms("daemon")
	if len(daemon) != 5 { // 2 tool + 3 service atoms
		t.Fatalf("daemon atoms=%d", len(daemon))
	}
	svc := atoms("service")
	if len(svc) != 3 || svc[0].Name != "docker-running" {
		t.Fatalf("service atoms=%v", svc)
	}
	web := deriveChecks(VerifyCheck{Name: "nginx", Derive: "web-service",
		Port: 8080, URL: "http://x/health"})
	var names []string
	for _, a := range web {
		names = append(names, a.Name)
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{"nginx-listening", "nginx-responds"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("web-service missing %s: %s", want, joined)
		}
	}
	// URL/port defaults when unset.
	webDef := deriveChecks(VerifyCheck{Name: "x", Derive: "web-service"})
	var listening, responds *VerifyCheck
	for i := range webDef {
		switch webDef[i].Name {
		case "x-listening":
			listening = &webDef[i]
		case "x-responds":
			responds = &webDef[i]
		}
	}
	if listening == nil || listening.Port != 80 {
		t.Fatalf("default port=%v", listening)
	}
	if responds == nil || responds.URL != "http://127.0.0.1:80/" {
		t.Fatalf("default url=%v", responds)
	}
	mnt := atoms("mount")
	if len(mnt) != 2 || mnt[0].Type != "mount" {
		t.Fatalf("mount atoms=%v", mnt)
	}
	// Overrides: bin/package/service fields beat the name.
	ovr := deriveChecks(VerifyCheck{Name: "svc", Derive: "service",
		Bin: "realbin", Package: "realpkg", Service: "realunit"})
	if ovr[0].Service != "realunit" ||
		!strings.Contains(strings.Join([]string{ovr[0].Repair}, ""), "realunit") {
		t.Fatalf("service override lost: %+v", ovr[0])
	}
}

// gatedProvider/ubuntuFlavourProvider: the OS+edition+release matrix
// that routes profiles to unattended providers — every boundary the
// catalog documents gets a cell.

func TestGatedProviderMatrix(t *testing.T) {
	cases := []struct {
		os, release, edition, want string
		ok                         bool
	}{
		// Ubuntu flavours — installer swapped mid-stream.
		{"xubuntu", "23.04", "", "ubiquity-preseed", true},
		{"xubuntu", "23.10", "", "ubuntu-desktop-autoinstall", true},
		{"ubuntu-budgie", "24.04", "", "ubuntu-desktop-autoinstall", true},
		{"ubuntu-mate", "22.04", "", "ubiquity-preseed", true},
		{"ubuntukylin", "latest", "", "ubuntu-desktop-autoinstall", true},
		{"ubuntustudio", "23.04", "", "casper-clone", true}, // Calamares window
		{"ubuntustudio", "23.10", "", "ubuntu-desktop-autoinstall", true},
		{"ubuntustudio", "19.04", "", "ubiquity-preseed", true},
		{"ubuntustudio", "20.10", "", "casper-clone", true},
		{"kubuntu", "24.04", "", "casper-clone", true}, // never flutter
		{"kubuntu", "22.04", "", "ubiquity-preseed", true},
		// Debian-family d-i editions.
		{"debian", "13", "", "debian-preseed", true},
		{"debian", "13", "netinst", "debian-preseed", true},
		{"debian", "13", "standard", "debian-preseed", true},
		{"debian", "13", "xfce", "live-clone", true}, // calamares live — clone
		{"devuan", "5", "netinst", "debian-preseed", true},
		{"devuan", "5", "desktop", "live-clone", true},
		{"trisquel", "11", "netinst", "debian-preseed", true},
		{"trisquel", "11", "desktop", "live-clone", true},
		// Fedora anaconda editions only.
		{"fedora", "42", "Server", "anaconda-kickstart", true},
		{"fedora", "42", "Everything", "anaconda-kickstart", true},
		{"fedora", "42", "Spins", "live-clone", true},
		// Misc gates.
		{"mageia", "8", "DVD", "mageia-autoinst", true},
		{"mageia", "8", "Live", "live-clone", true},
		{"opensuse", "15.6", "", "opensuse-autoyast", true},
		{"opensuse", "microos", "", "", false},
		{"opensuse-slowroll", "15.6", "", "opensuse-autoyast", true},
		{"alpine", "3.20", "", "alpine-unattended", true},
		{"alpine", "3.15", "", "", false}, // below mkinitfs floor
		{"alpine", "3.24", "", "", false}, // above verified ceiling
		{"turnkey", "18.4", "", "turnkey-clone", true},
		{"turnkey", "18", "", "", false}, // single-component = current
		{"turnkey", "19", "", "", false},
		{"freepbx", "17", "", "debian-preseed", true},
		{"freepbx", "16", "", "", false},
		{"elastix", "anything", "", "debian-preseed", true},
		{"gentoo", "latest", "livegui", "live-clone", true},
		{"gentoo", "latest", "minimal", "", false}, // static stage3
		{"voyager", "", "debian", "live-clone", true},
		{"voyager", "", "lts", "casper-clone", true},
		{"altlinux", "", "server", "visual", true},
		{"altlinux", "", "workstation", "", false}, // static live-clone
		{"rosa", "", "server", "live-clone", true},
		{"rosa", "", "plasma5", "", false}, // static live-clone
		{"unknown-os", "1", "", "", false},
	}
	for _, tc := range cases {
		p := &Profile{}
		p.System.OS = tc.os
		p.System.Release = tc.release
		p.System.Edition = tc.edition
		got, ok := gatedProvider(p)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("gatedProvider(%s %s %s)=(%q,%v) want (%q,%v)",
				tc.os, tc.release, tc.edition, got, ok, tc.want, tc.ok)
		}
	}
}

// productionChecks' profile-derived tail: each declared profile field
// must emit its expectation check with the right name and content.

func TestProductionChecksDerived(t *testing.T) {
	p := &Profile{}
	p.System.Release = "13"
	p.Locale.Timezone = "Europe/Madrid"
	p.Machine.DiskSize = "64G"
	p.Finalize.Snapshot = "sealed"
	p.Provision.Services = []string{"nginx", "cron"}
	p.Provision.Packages = []string{"curl", "vim"}
	p.Provision.Files = []struct {
		Source      string `toml:"source"`
		Destination string `toml:"destination"`
		Mode        string `toml:"mode"`
		Owner       string `toml:"owner"`
	}{{Source: "a", Destination: "/etc/qp.conf"}}

	checks := productionChecks(p)
	byName := map[string]VerifyCheck{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	// Fixed catalogue anchors.
	for _, want := range []string{"qmp-responsive", "sudo-access",
		"post-reboot-verify", "installation-manifest-valid"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("catalogue check %q missing", want)
		}
	}
	// Derived: release→os-version, tz→timezone, disk→expected-size,
	// snapshot→snapshot-present, services→enabled+no-restart-loop,
	// packages→requested-packages-installed, files→provisioned-*.
	if c, ok := byName["os-version"]; !ok || c.Expect != "13" {
		t.Fatalf("os-version=%+v", c)
	}
	if c, ok := byName["timezone"]; !ok || c.Expect != "Europe/Madrid" {
		t.Fatalf("timezone=%+v", c)
	}
	if c, ok := byName["expected-disk-size"]; !ok ||
		!strings.Contains(c.Run, "-ge 62") { // 64G - 2GiB tolerance
		t.Fatalf("disk-size=%+v", c)
	}
	if c, ok := byName["snapshot-present"]; !ok || c.Expect != "sealed" {
		t.Fatalf("snapshot=%+v", c)
	}
	for _, svc := range []string{"nginx", "cron"} {
		if _, ok := byName[svc+"-enabled"]; !ok {
			t.Fatalf("%s-enabled missing", svc)
		}
		if _, ok := byName[svc+"-no-restart-loop"]; !ok {
			t.Fatalf("%s-no-restart-loop missing", svc)
		}
	}
	if c, ok := byName["requested-packages-installed"]; !ok ||
		!strings.Contains(c.Run, "curl") || !strings.Contains(c.Run, "vim") ||
		len(c.RepairPkgs) != 2 {
		t.Fatalf("packages check=%+v", c)
	}
	if _, ok := byName["provisioned-qp.conf"]; !ok {
		t.Fatal("provisioned file check missing")
	}

	// Empty profile → none of the derived checks appear.
	bare := productionChecks(&Profile{})
	bareNames := map[string]bool{}
	for _, c := range bare {
		bareNames[c.Name] = true
	}
	for _, absent := range []string{"os-version", "timezone",
		"expected-disk-size", "snapshot-present",
		"requested-packages-installed"} {
		if bareNames[absent] {
			t.Fatalf("%q emitted for empty profile", absent)
		}
	}
}

// quickprovisionPidAlive's Linux /proc path: self pid (test binary
// name contains "quickprovision"), a foreign process and a dead pid.

// ---- runSteps: the full pipeline over fakes --------------------------
//
// fakePipeProvider + a stub `quickemu` on PATH + the in-process sshd
// drive every step of the launch-install→seal plan hermetically: the
// pidfile the stub writes carries a reaped pid so the poweroff waits
// return instantly, and the conf-reuse path skips quickget entirely.

type fakePipeProvider struct{ failStep string }

func (fakePipeProvider) id() string { return "fake-pipe" }

func (f fakePipeProvider) prepare(r *runCtx) error {
	if f.failStep == "prepare" {
		return errors.New("prepare boom")
	}
	if err := confSet(r.confPath, map[string]string{
		"kernel": "vmlinuz-fake", "initrd": "initrd-fake",
		"boot_args": "console=ttyS0"}); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.artDir, "seed.bin"),
		[]byte("seed"), 0o644)
}

func (fakePipeProvider) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args"}
}

func (fakePipeProvider) postInstallFiles() []string {
	return []string{"unattended.iso"}
}

func (fakePipeProvider) needsSecondBoot() bool { return true }

func (fakePipeProvider) completion() completion {
	return completion{kind: completePoweroff}
}

func (fakePipeProvider) interactive() bool         { return false }
func (fakePipeProvider) sshUser(p *Profile) string { return "dev" }

// The stub quickemu: `--vm <conf>` → derive vmDir/vmName exactly like
// deriveVMDir (conf basename + its dir) and drop a pidfile holding a
// fully reaped pid — waitPIDGone reads it dead on the first poll.
const fakeQuickemuSh = `#!/bin/sh
conf=""
while [ $# -gt 0 ]; do
	if [ "$1" = "--vm" ]; then conf="$2"; shift 2; continue; fi
	shift
done
[ -n "$conf" ] || exit 1
name=$(basename "$conf" .conf)
vmdir=$(dirname "$conf")
sleep 0.01 & p=$!
wait $p 2>/dev/null
echo "$p" > "$vmdir/$name.pid"
exit 0
`

func TestRunStepsFullPipeline(t *testing.T) {
	workdir, confPath, srv := pipelineEnv(t, fakeQuickemuSh)
	vmDir := filepath.Dir(confPath)

	rc := runSteps(pipelineProfile(srv), "", workdir, false, false, nil,
		fakePipeProvider{})
	if rc != 0 {
		t.Fatalf("runSteps rc=%d", rc)
	}

	// reconfigure dropped the installer boot keys the prepare added.
	for _, k := range []string{"kernel", "initrd", "boot_args"} {
		if v := confGet(confPath, k); v != "" {
			t.Fatalf("conf key %s survived reconfigure: %q", k, v)
		}
	}
	// postInstallFiles cleanup ran.
	if _, err := os.Stat(filepath.Join(vmDir, "unattended.iso")); !os.IsNotExist(err) {
		t.Fatal("unattended.iso survived reconfigure")
	}
	// seal wrote the evidence set next to the artifacts.
	ad := runArtifactsDir(t, vmDir)
	for _, want := range []string{"manifest.json", "summary.json",
		"SHA256SUMS", "state.json", "events.jsonl"} {
		if _, err := os.Stat(filepath.Join(ad, want)); err != nil {
			t.Fatalf("missing artifact %s: %v", want, err)
		}
	}
	// state.json reports the completed run.
	var st runState
	b, err := os.ReadFile(filepath.Join(ad, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if st.Status != "completed" {
		t.Fatalf("state.status=%q", st.Status)
	}
}

// pipelineEnv builds the shared hermetic runSteps fixture: VM dir +
// conf + disk + installer media, the stub quickemu on PATH, the disk
// guard off and a permissive sshd whose port feeds Machine.SSHPort.
func pipelineEnv(t *testing.T, script string) (workdir, confPath string, srv *sshTestServer) {
	t.Helper()
	workdir = t.TempDir()
	vmDir := filepath.Join(workdir, "fakevm")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	confPath = filepath.Join(vmDir, "fakevm.conf")
	if err := os.WriteFile(confPath,
		[]byte("guest_os=\"linux\"\ndisk_img=\"disk.raw\"\nram=\"2G\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	df, err := os.Create(filepath.Join(vmDir, "disk.raw"))
	if err != nil {
		t.Fatal(err)
	}
	if err := df.Truncate(2 << 20); err != nil {
		t.Fatal(err)
	}
	df.Close()
	if err := os.WriteFile(filepath.Join(vmDir, "unattended.iso"),
		[]byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "quickemu"),
		[]byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("QE_MIN_HOST_FREE_MB", "0")
	// The stub quickemu writes a reaped pid — no real VM exists to
	// probe, so launch-ended runs skip the boot-evidence settle window.
	t.Setenv("QP_BOOT_PROBE", "0")
	oldDwell := minPoweroffDwell
	minPoweroffDwell = 0
	t.Cleanup(func() { minPoweroffDwell = oldDwell })
	srv = startSSHServer(t, func(cmd string) (string, int) {
		if strings.Contains(cmd, "uname") {
			return "Linux\n", 0
		}
		return "", 0
	})
	return workdir, confPath, srv
}

func pipelineProfile(srv *sshTestServer) *Profile {
	p := &Profile{}
	p.Profile.Name = "fake-pipe"
	p.System.OS = "linux"
	p.System.Release = "1"
	p.Machine.SSHPort = srv.port()
	p.Automation.InstallTimeoutMin = 1
	p.Automation.SSHTimeoutMin = 1
	p.Identity.Username = "dev"
	return p
}

func runArtifactsDir(t *testing.T, vmDir string) string {
	t.Helper()
	base := filepath.Join(vmDir, ".quickprovision")
	ents, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("artifacts base: %v", err)
	}
	for _, e := range ents {
		if e.IsDir() {
			return filepath.Join(base, e.Name())
		}
	}
	t.Fatal("no run artifacts dir")
	return ""
}

// Resume: prior state skips the completed prefix, keeps the original
// run id/creation time, reloads the keypair and journals run.resumed
// — plus the profileChanged warning when the hash drifted.
func TestRunStepsResumePipeline(t *testing.T) {
	workdir, confPath, srv := pipelineEnv(t, fakeQuickemuSh)
	vmDir := filepath.Dir(confPath)

	// The resumed run's artifact dir must already hold the keypair —
	// loadKeypair reads what genKeypair wrote on the original run.
	runID := "resume-run"
	artDir := filepath.Join(vmDir, ".quickprovision", runID)
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := genKeypair(artDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artDir, "events.jsonl"),
		[]byte("{}\n{}\n{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Installer keys the skipped prepare would have added — reconfigure
	// still has real keys to drop.
	if err := confSet(confPath, map[string]string{
		"kernel": "vmlinuz-fake", "boot_args": "console=ttyS0"}); err != nil {
		t.Fatal(err)
	}

	prior := &runState{
		RunID: runID, Workdir: workdir, SSHPort: srv.port(),
		OpID: "op-resume", Origin: "cli", ProfileHash: "bogus-hash",
		ConfPath: confPath, CompletedIndex: 5, Status: "failed",
		CurrentStep: "await-install", LastError: "old boom",
		CreatedAt: "2020-01-01T00:00:00Z", UpdatedAt: "2020-01-01T00:00:00Z",
	}
	rc := runSteps(pipelineProfile(srv), "", workdir, false, false, prior,
		fakePipeProvider{})
	if rc != 0 {
		t.Fatalf("resume rc=%d", rc)
	}

	ad := runArtifactsDir(t, vmDir)
	if filepath.Base(ad) != runID {
		t.Fatalf("resume did not keep run id: %s", ad)
	}
	b, err := os.ReadFile(filepath.Join(ad, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "run.resumed") {
		t.Fatal("events.jsonl missing run.resumed")
	}
	if !strings.Contains(string(b), "profile TOML changed") {
		t.Fatal("events.jsonl missing profileChanged warning")
	}
	var st runState
	sb, err := os.ReadFile(filepath.Join(ad, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(sb, &st); err != nil {
		t.Fatal(err)
	}
	if st.Status != "completed" {
		t.Fatalf("state.status=%q", st.Status)
	}
	// AUT-RUN-003: the original creation time survives resume.
	if st.CreatedAt != "2020-01-01T00:00:00Z" {
		t.Fatalf("createdAt not preserved: %q", st.CreatedAt)
	}
}

// Step failure: prepare errors → STEP_FAILED, state.json records
// where/why, the VM is shut down and rc=1.
func TestRunStepsStepFailure(t *testing.T) {
	workdir, confPath, srv := pipelineEnv(t, fakeQuickemuSh)
	rc := runSteps(pipelineProfile(srv), "", workdir, false, false, nil,
		fakePipeProvider{failStep: "prepare"})
	if rc != 1 {
		t.Fatalf("rc=%d, want 1", rc)
	}
	ad := runArtifactsDir(t, filepath.Dir(confPath))
	var st runState
	b, err := os.ReadFile(filepath.Join(ad, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if st.Status != "failed" {
		t.Fatalf("state.status=%q", st.Status)
	}
	if st.CurrentStep != "prepare" {
		t.Fatalf("currentStep=%q", st.CurrentStep)
	}
	if !strings.Contains(st.LastError, "prepare") {
		t.Fatalf("lastError=%q", st.LastError)
	}
}

// Cancel: a resume whose ops journal says cancelRequested aborts at
// the first step boundary — clean shutdown, failed state, rc=1.
func TestRunStepsCancelled(t *testing.T) {
	workdir, confPath, srv := pipelineEnv(t, fakeQuickemuSh)
	vmDir := filepath.Dir(confPath)
	runID := "cancel-run"
	artDir := filepath.Join(vmDir, ".quickprovision", runID)
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := genKeypair(artDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(vmDir, "ops"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "ops", "op-cancel.json"),
		[]byte(`{"state":"cancelRequested"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	prior := &runState{
		RunID: runID, Workdir: workdir, SSHPort: srv.port(),
		OpID: "op-cancel", CompletedIndex: 0, Status: "running",
		CreatedAt: "2020-01-01T00:00:00Z",
	}
	rc := runSteps(pipelineProfile(srv), "", workdir, false, false, prior,
		fakePipeProvider{})
	if rc != 1 {
		t.Fatalf("rc=%d, want 1", rc)
	}
	ad := runArtifactsDir(t, vmDir)
	var st runState
	b, err := os.ReadFile(filepath.Join(ad, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if st.Status != "failed" || !strings.Contains(st.LastError, "cancel") {
		t.Fatalf("state=%+v", st)
	}
}

// Visual fallback: launch-install fails → allow_visual_install splices
// [prepare, launch] with the visual provider and the run completes at
// launch — the unattended tail never runs.
const fakeQuickemuFailOnceSh = `#!/bin/sh
conf=""
while [ $# -gt 0 ]; do
	if [ "$1" = "--vm" ]; then conf="$2"; shift 2; continue; fi
	shift
done
name=$(basename "$conf" .conf)
vmdir=$(dirname "$conf")
count="$vmdir/.qemu-calls"
n=$(( $(cat "$count" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$count"
if [ "$n" -eq 1 ]; then exit 1; fi
sleep 0.01 & p=$!
wait $p 2>/dev/null
echo "$p" > "$vmdir/$name.pid"
exit 0
`

func TestRunStepsVisualFallback(t *testing.T) {
	workdir, confPath, srv := pipelineEnv(t, fakeQuickemuFailOnceSh)
	p := pipelineProfile(srv)
	p.Automation.AllowVisualInstall = true
	rc := runSteps(p, "", workdir, false, false, nil, fakePipeProvider{})
	if rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	// The visual provider's prepare ran: display/serial wiring keys.
	if v := confGet(confPath, "monitor"); v != "socket" {
		t.Fatalf("visual prepare did not run, monitor=%q", v)
	}
	// The unattended boot keys were dropped before the splice.
	if v := confGet(confPath, "kernel"); v != "" {
		t.Fatalf("kernel key survived fallback: %q", v)
	}
	ad := runArtifactsDir(t, filepath.Dir(confPath))
	b, err := os.ReadFile(filepath.Join(ad, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "VISUAL_FALLBACK") {
		t.Fatal("events.jsonl missing VISUAL_FALLBACK warning")
	}
}

// acquireMacPayload is a thin toolRunEnv wrapper — a stub
// quickget-vm on PATH covers both its progress filter and error path.

// The RAM-guard retry: quickemu refusing launch on transient memory
// pressure must not kill the pipeline — the stub fails twice with the
// guard signature, then launches; the run completes and the retry
// progress lines land in the event stream.
func TestRunStepsMemGuardRetry(t *testing.T) {
	t.Setenv("QP_MEMRETRY_BACKOFF_SEC", "0")
	stub := `#!/bin/sh
conf=""
while [ $# -gt 0 ]; do
	if [ "$1" = "--vm" ]; then conf="$2"; shift 2; continue; fi
	shift
done
[ -n "$conf" ] || exit 1
name=$(basename "$conf" .conf)
vmdir=$(dirname "$conf")
countf="$vmdir/.launchcount"
n=0
[ -f "$countf" ] && n=$(cat "$countf")
n=$((n+1))
echo "$n" > "$countf"
if [ "$n" -le 2 ]; then
	echo "ERROR! ram=2G exceeds available memory (300M free) — refusing to launch a guest that would thrash the host." >&2
	exit 1
fi
sleep 0.01 & p=$!
wait $p 2>/dev/null
echo "$p" > "$vmdir/$name.pid"
exit 0
`
	workdir, confPath, srv := pipelineEnv(t, stub)
	vmDir := filepath.Dir(confPath)

	rc := runSteps(pipelineProfile(srv), "", workdir, false, false, nil,
		fakePipeProvider{})
	if rc != 0 {
		t.Fatalf("runSteps rc=%d — mem-guard retries should not fail the run", rc)
	}
	b, err := os.ReadFile(filepath.Join(vmDir, ".launchcount"))
	if err != nil {
		t.Fatal(err)
	}
	// two guard refusals then at least one success per launch phase —
	// the pipeline launches twice (install + installed), so 4+ total.
	n, cerr := strconv.Atoi(strings.TrimSpace(string(b)))
	if cerr != nil || n < 4 {
		t.Fatalf("launchcount=%d err=%v — want guard retries absorbed then both launches", n, cerr)
	}
	ad := runArtifactsDir(t, vmDir)
	ev, err := os.ReadFile(filepath.Join(ad, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ev), "RAM guard") {
		t.Fatal("events.jsonl lacks the RAM-guard retry progress lines")
	}
}
