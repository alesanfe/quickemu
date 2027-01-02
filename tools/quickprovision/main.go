// quickprovision: automated OS install/provision/verify runs inside
// Quickemu VMs. The engine Quickgui drives — declarative TOML profile
// in, JSONL event stream out, ops-journal state for watchers.
//
//	quickprovision plan   --profile <file.toml>
//	quickprovision run    --profile <file.toml> [--dir <workdir>]
//	quickprovision status --vmdir <dir> --id <op-id>
//	quickprovision cancel --vmdir <dir> --id <op-id>
package main

import (
	"context"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func main() {
	inoculateAutoProvision()
	os.Exit(dispatch(qelib.NormArgs(os.Args)))
}

// inoculateAutoProvision marks the whole process tree as
// provisioner-driven: quickemu's first-boot auto-provisioning gate
// (DP-06.3) must never fire for quickemu instances quickprovision
// itself spawns — the launcher IS the provisioner. Without this the
// launch-install spawn re-drives quickprovision recursively: observed
// live as an 8-minute cycle of nested runs, each re-acquiring the
// ISO one directory level deeper. Forced unconditionally — a stray
// non-"off" value in the environment would re-open the recursion.
func inoculateAutoProvision() {
	os.Setenv("QE_PROVISION", "off")
}

func dispatch(args []string) int {
	if len(args) < 2 {
		usage()
		return 2
	}
	switch args[1] {
	case "plan":
		return cmdPlan(args[2:])
	case "profile":
		return cmdProfile(args[2:])
	case "validate":
		return cmdValidate(args[2:])
	case "janitor":
		return janitorMain(args)
	case "run":
		return cmdRun(args[2:])
	case "status":
		return cmdStatus(args[2:])
	case "list":
		return cmdList(args[2:])
	case "verify-artifacts":
		return cmdVerifyArtifacts(args[2:])
	case "cancel":
		return cmdCancel(args[2:])
	case "resume":
		return cmdResume(args[2:])
	case "reconfigure":
		return cmdReconfigure(args[2:])
	case "--version", "version":
		fmt.Println("quickprovision " + version)
		return 0
	case "--help", "help", "-h":
		usage()
		return 0
	}
	fmt.Fprintf(os.Stderr, "quickprovision: unknown command %s\n", args[1])
	usage()
	return 2
}

func usage() {
	fmt.Println(`quickprovision ` + version + ` — automated VM install/provision/verify for Quickemu

Usage:
  quickprovision profile <os> <release> [edition]  Generate a zero-config profile TOML on stdout
  quickprovision plan   --profile <file.toml>   Resolve a profile into a step plan (v1 envelope)
                   [--attach <vm|dir|conf>]   preview the attach pipeline instead
  quickprovision validate --profile <file.toml> Validate a profile; coded issues (v1 envelope, exit 1 when invalid)
  quickprovision run    --profile <file.toml>   Execute a run; JSONL events on stdout
                   [--dir <workdir>]         where quickget places the VM (default: .)
                   [--conf <vm.conf>]        pin the exact install-target conf
                                             (default: newest conf in workdir)
                   [--keep]                  leave the VM running on failure
                   [--delete-vm]             delete the VM dir+conf when the run
                                             ends (created VMs only — CI/matrix)
                   [--repair-approve <lvls>] auto-run gated repairs — csv of
                                              safe-confirm|privileged-confirm|all
                   [--attach <vm|dir|conf>]   provision+verify an already-installed
                                              VM — no install, no seal, VM stays on
  quickprovision status --vmdir <dir> --id <op>  Journal entry for a run
  quickprovision cancel --vmdir <dir> --id <op>  Request cancellation (checked per-step)
  quickprovision resume --vmdir <dir>            Resume the newest unfinished run
  quickprovision reconfigure --profile <file.toml> --vmdir <dir>
                   [--run <runId>]              Re-apply provisioning+verify to
                                                 an installed guest (completed runs)
  quickprovision --version | --help`)
}

// flag pulls "--name value" (post-NormArgs, --name=value already
// split) from args.
func flag(args []string, name, def string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return def
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == name {
			return true
		}
	}
	return false
}

// mergeRepairApprove folds the --repair-approve CSV into the
// profile's approved repair levels — a run-scoped grant so a
// confirming UI (or operator) can unlock gated repairs without
// editing the profile. Values are validated like the profile field.
func mergeRepairApprove(p *Profile, csv string) error {
	for _, lvl := range strings.Split(csv, ",") {
		lvl = strings.TrimSpace(lvl)
		if lvl == "" {
			continue
		}
		switch lvl {
		case "safe-confirm", "privileged-confirm", "all":
		default:
			return fmt.Errorf("--repair-approve entry %q — expected "+
				"safe-confirm|privileged-confirm|all", lvl)
		}
		if !slices.Contains(p.Automation.RepairApprove, lvl) {
			p.Automation.RepairApprove = append(p.Automation.RepairApprove, lvl)
		}
	}
	return nil
}

// emitErr is the pre-run failure path — the v1 envelope, no JSONL
// stream because no run exists yet.
// amd64OnlyProviders hardcode x86-64 answer files or ship x86-only
// images — an aarch64 profile against them would fail minutes into
// the run instead of up front.
var amd64OnlyProviders = map[string]bool{
	"windows-autounattend": true, // processorArchitecture="amd64" in the XML
	"proxmox-autoinstall":  true, // PVE ships x86_64 installers only
	"harvester-configurl":  true, // Harvester OS is x86_64 only
	"routeros-chr":         true, // CHR images are x86 only
	"openwrt-serial":       true, // OpenWrt x86/64 target images
	"live-clone":           true, // install script installs i386-pc grub
	"casper-clone":         true, // grub-install targets x86_64-efi/i386-pc
	"rancheros-configurl":  true, // RancherOS ships x86_64 ISOs only
}

// normArch folds the common aliases so warnings compare canonically.
func normArch(a string) string {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "x86_64", "x64", "amd64", "":
		return "amd64"
	case "arm64", "aarch64":
		return "aarch64"
	default:
		return strings.ToLower(a)
	}
}

// preflightWarnings implements the ONB-02 "validate ISO, architecture
// and compatibility before starting" acceptance — plan-time checks
// the run would otherwise discover late or not at all.
func preflightWarnings(p *Profile) []string {
	var out []string
	arch := normArch(p.System.Arch)
	if arch != "amd64" && arch != "aarch64" {
		out = append(out, fmt.Sprintf(
			"unknown arch %q — supported values are amd64 and aarch64",
			p.System.Arch))
	}
	if amd64OnlyProviders[p.Automation.Provider] && arch != "amd64" {
		out = append(out, fmt.Sprintf(
			"provider %s only ships amd64 answer files — arch %q will not install unattended",
			p.Automation.Provider, p.System.Arch))
	}
	if p.Identity.Password != "" && len(p.Identity.SSHAuthorizedKeys) == 0 && p.Identity.SSHKeyFile == "" {
		out = append(out,
			"password without an SSH key — if the guest disables password SSH you may be locked out")
	}
	if p.Identity.PasswordEnv != "" && p.Identity.Password == "" {
		out = append(out, fmt.Sprintf(
			"password_env %q is declared but the variable is empty — the guest will be created without a password",
			p.Identity.PasswordEnv))
	}
	return out
}

// emitErr is a var seam: qelib.Fail ends in os.Exit(1), which makes
// every cmd* error path untestable in-process. Tests stub it to
// record the envelope fields; every call site returns right after,
// so a non-exiting stub preserves control flow exactly.
var emitErr = func(code, msg string) {
	qelib.Fail(qelib.CmdName("quickprovision"), "quickprovision/"+version, code, msg)
}

// cmdValidate is the machine-readable pre-flight: parse + expand the
// profile, then report EVERY issue — coded per-check problems from
// ValidateCheckCompatibility plus the fail-fast semantic pass as a
// single PROFILE_INVALID entry. The GUI renders codes, never parses
// prose; exit status is 1 when any error-severity issue exists.
func cmdValidate(args []string) int {
	pf := flag(args, "--profile", "")
	if pf == "" {
		emitErr("BAD_ARGS", "--profile required")
		return 1
	}
	issues, valid := validateProfileIssues(pf, hasFlag(args, "--attach"))
	qelib.EmitOK("quickprovision.validate", "quickprovision/"+version,
		map[string]any{
			"profile": pf,
			"valid":   valid,
			"issues":  issues,
		})
	if !valid {
		return 1
	}
	return 0
}

// validateProfileIssues parses + expands the profile and returns every
// issue — coded per-check problems from ValidateCheckCompatibility plus
// the fail-fast semantic pass as PROFILE_INVALID entries. Split from
// cmdValidate so tests can assert on the issue list without stdout.
func validateProfileIssues(pf string, attach bool) ([]ValidationIssue, bool) {
	var issues []ValidationIssue
	p, err := parseProfileMode(pf, attach)
	if err != nil {
		issues = append(issues, ValidationIssue{
			Code: CodeProfileInvalid, Severity: "error",
			Message: err.Error(),
		})
	} else {
		// Coded per-check issues first — stable codes the GUI maps
		// to localized strings; the semantic pass below adds whatever
		// non-check rules it catches as profile-level issues.
		for i, v := range p.Verify {
			issues = append(issues, ValidateCheckCompatibility(v, i)...)
		}
		if err := validateProfile(p); err != nil {
			issues = append(issues, ValidationIssue{
				Code: CodeProfileInvalid, Severity: "error",
				Message: err.Error(),
			})
		}
	}
	valid := true
	for _, is := range issues {
		if is.Severity == "error" {
			valid = false
			break
		}
	}
	if issues == nil {
		issues = []ValidationIssue{}
	}
	return issues, valid
}

func cmdPlan(args []string) int {
	pf := flag(args, "--profile", "")
	if pf == "" {
		emitErr("BAD_ARGS", "--profile required")
		return 1
	}
	planAttach := flag(args, "--attach", "")
	var p *Profile
	var err error
	if planAttach != "" {
		p, err = loadProfileForAttach(pf)
	} else {
		p, err = loadProfile(pf)
	}
	if err != nil {
		emitErr("BAD_PROFILE", err.Error())
		return 1
	}
	var warnings []string
	prov, err := pickProvider(p)
	steps := []string{"resolve", "acquire-image", "prepare"}
	interactive := false
	if attachArg := flag(args, "--attach", ""); attachArg != "" {
		// --attach previews the same steps the run would take —
		// resolving the target validates it exists.
		dir := flag(args, "--dir", ".")
		confPath, aerr := resolveAttachTarget(attachArg, dir)
		if aerr != nil {
			warnings = append(warnings, aerr.Error())
		}
		// Plan the attach provider regardless — the failure warning is
		// reported, but the preview must still show the real steps
		// (attach → wait-ssh → provision → verify), not the pipeline's.
		prov = &attachProvider{confPath: confPath}
		err = nil
	}
	if err != nil {
		warnings = append(warnings, err.Error())
	} else {
		steps = planSteps(prov, p)
		// A self-completing provider ends at launch by design (the
		// pre-imaged guest boots ready) — that is a finished run, not
		// a hand-over to a graphical installer.
		interactive = prov.interactive()
		if s, ok := prov.(selfCompleter); ok && s.selfCompletes() {
			interactive = false
		}
	}
	providerID := p.Automation.Provider
	if _, isAttach := prov.(*attachProvider); isAttach {
		providerID = "attach"
	}
	warnings = append(warnings, preflightWarnings(p)...)
	// AUT-FRM-002: surface the fallback contract in the plan — the
	// run ends after the visual launch, so the user knows
	// provision/verify/seal will NOT run on that path.
	if p.Automation.AllowVisualInstall && !interactive {
		warnings = append(warnings, "allow_visual_install: an unattended "+
			"install failure falls back to the visual installer — the "+
			"run then ends after launch (no provision/verify/seal)")
	}
	data := map[string]any{
		"profile":     p.Profile.Name,
		"os":          p.System.OS,
		"release":     p.System.Release,
		"edition":     p.System.Edition,
		"arch":        p.System.Arch,
		"provider":    providerID,
		"steps":       steps,
		"interactive": interactive,
		"resources": map[string]any{
			"cpus": p.Machine.CPUs, "ram": p.Machine.RAM,
			"diskSize": p.Machine.DiskSize,
		},
		"identity": map[string]any{
			"hostname": p.Identity.Hostname, "user": p.Identity.Username,
		},
		// AUT-FRM-001/002/006: the knobs the GUI promotes to native
		// controls must be visible in the plan — the user confirms
		// firmware, SSH port and visual fallback before launch.
		"machine": map[string]any{
			"boot": p.Machine.Boot, "sshPort": p.Machine.SSHPort,
		},
		"automation": map[string]any{
			"allowVisualInstall": p.Automation.AllowVisualInstall,
		},
	}
	// AUT-FILE-004: fingerprint provision.files sources at plan time
	// — size+sha256 when readable, an explicit error otherwise. The
	// run re-fingerprints at start and warns (SOURCE_CHANGED) if a
	// source was swapped during the install.
	if len(p.Provision.Files) > 0 {
		files := make([]any, 0, len(p.Provision.Files))
		for _, f := range p.Provision.Files {
			src := f.Source
			if !filepath.IsAbs(src) {
				src = filepath.Join(filepath.Dir(pf), src)
			}
			ent := map[string]any{"destination": f.Destination}
			if b, err := os.ReadFile(src); err == nil {
				ent["bytes"] = len(b)
				ent["sha256"] = fmt.Sprintf("%x", sha256.Sum256(b))
			} else {
				ent["error"] = "unreadable: " + err.Error()
			}
			files = append(files, ent)
		}
		data["provisionFiles"] = files
	}
	if len(warnings) > 0 {
		data["warnings"] = warnings
	}
	qelib.EmitOK("quickprovision.plan", "quickprovision/"+version, data)
	return 0
}

func cmdRun(args []string) int {
	pf := flag(args, "--profile", "")
	if pf == "" {
		emitErr("BAD_ARGS", "--profile required")
		return 1
	}
	dir := flag(args, "--dir", ".")
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	// --attach tolerates missing system.os/system.release — the guest
	// is already installed, so those describe nothing; the conf's
	// guest_os fills them (or cross-checks a declared expectation).
	attachArg := flag(args, "--attach", "")
	var p *Profile
	var err error
	if attachArg != "" {
		p, err = loadProfileForAttach(pf)
	} else {
		p, err = loadProfile(pf)
	}
	if err != nil {
		emitErr("BAD_PROFILE", err.Error())
		return 1
	}
	if err := mergeRepairApprove(p, flag(args, "--repair-approve", "")); err != nil {
		emitErr("BAD_ARGS", err.Error())
		return 1
	}
	abs, _ := filepath.Abs(pf)
	// --attach <vm|dir|conf> provisions/verifies an already-installed
	// VM — no provider inference, no install, no seal.
	if attachArg != "" {
		if hasFlag(args, "--delete-vm") {
			emitErr("BAD_ARGS",
				"--attach borrows the user's VM — --delete-vm would destroy it")
			return 2
		}
		if flag(args, "--conf", "") != "" {
			emitErr("BAD_ARGS",
				"--attach already pins its target — --conf is redundant")
			return 2
		}
		return runAttach(p, filepath.Dir(abs), dir, attachArg, hasFlag(args, "--keep"))
	}
	if hasFlag(args, "--keep") && hasFlag(args, "--delete-vm") {
		emitErr("BAD_ARGS",
			"--keep (leave the VM running on failure) and --delete-vm are mutually exclusive")
		return 2
	}
	// --conf pins the exact install target — without it the run binds
	// the newest conf in the workdir, which is the wrong lottery when
	// the dir holds several VMs (zero-config first-boot drive).
	pinConf := flag(args, "--conf", "")
	if pinConf != "" {
		if hasFlag(args, "--delete-vm") {
			emitErr("BAD_ARGS",
				"--conf borrows the user's VM — --delete-vm would destroy it")
			return 2
		}
		if !strings.HasSuffix(pinConf, ".conf") {
			emitErr("BAD_ARGS", "--conf must name a .conf file")
			return 2
		}
		if st, err := os.Stat(pinConf); err != nil || st.IsDir() {
			emitErr("BAD_ARGS", "--conf: no such conf: "+pinConf)
			return 2
		}
		if absConf, err := filepath.Abs(pinConf); err == nil {
			pinConf = absConf
		}
	}
	if _, err := pickProvider(p); err != nil {
		emitErr("NO_PROVIDER", err.Error())
		return 1
	}
	return run(p, filepath.Dir(abs), dir,
		hasFlag(args, "--keep"), hasFlag(args, "--delete-vm"), pinConf)
}

func cmdStatus(args []string) int {
	vmdir := flag(args, "--vmdir", "")
	id := flag(args, "--id", "")
	if vmdir == "" || id == "" {
		emitErr("BAD_ARGS", "--vmdir and --id required")
		return 1
	}
	out, err := toolOut(context.Background(), "quickemu-ops", "status", "--vmdir", vmdir, "--id", id)
	if err != nil {
		emitErr("OP_LOOKUP", err.Error())
		return 1
	}
	fmt.Print(out)
	if !strings.HasSuffix(out, "\n") {
		fmt.Println()
	}
	return 0
}

func cmdCancel(args []string) int {
	vmdir := flag(args, "--vmdir", "")
	id := flag(args, "--id", "")
	if vmdir == "" || id == "" {
		emitErr("BAD_ARGS", "--vmdir and --id required")
		return 1
	}
	// ops set --state cancelled maps to the cancelRequested transition;
	// the runner checks the journal at each step boundary.
	_, err := toolOut(context.Background(), "quickemu-ops", "set", "--vmdir", vmdir, "--id", id,
		"--state", "cancelled")
	if err != nil {
		emitErr("OP_CANCEL", err.Error())
		return 1
	}
	return 0
}

// cmdList discovers provision runs under <vmdir>/.quickprovision and
// emits them as a JSON array — AUT-RUN-002/003. Read-only: corrupt or
// partial state files are skipped, never fatal, so a GUI can always
// show whatever evidence exists.
// runSummary is the `list` payload row — enough for a GUI to decide
// inspect/resume/cancel without launching anything (AUT-RUN-002/003).
type runSummary struct {
	RunID        string `json:"runId"`
	Profile      string `json:"profile"`
	Workdir      string `json:"workdir"`
	VMDir        string `json:"vmDir"`
	ArtifactsDir string `json:"artifactsDir"`
	OpID         string `json:"opId,omitempty"`
	Origin       string `json:"origin,omitempty"`
	ProfileHash  string `json:"profileHash,omitempty"`
	// JournalState is the ops journal's raw verdict for OpID
	// (ops/<id>.json `state`) — emitted inline so a GUI can skip a
	// per-run `status` subprocess for terminal verdicts. Empty on
	// pre-journal runs and missing/corrupt ops files.
	JournalState string `json:"journalState,omitempty"`
	// Provider is the run's provider id — "attach" marks a
	// --attach provisioning of an already-installed VM.
	Provider       string `json:"provider,omitempty"`
	SSHPort        int    `json:"sshPort"`
	CompletedIndex int    `json:"completedIndex"`
	Status         string `json:"status"`
	Resumable      bool   `json:"resumable"`
	External       bool   `json:"external"`
	// AUT-STA-003: in-flight step id and the error that failed the
	// run — empty on pre-field state files and healthy runs.
	CurrentStep string `json:"currentStep,omitempty"`
	LastError   string `json:"lastError,omitempty"`
	// AUT-RUN-003: lifecycle timestamps — empty only when neither the
	// state file nor the runId/mtime fallbacks can date the run.
	CreatedAt string `json:"createdAt,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// runIDStart parses the timestamp embedded in a run id
// ("20261115-231546-<rand>") — the pre-timestamp-field fallback for
// runs created before state.json carried createdAt.
func runIDStart(runID string) (time.Time, bool) {
	if len(runID) < 15 {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("20060102-150405", runID[:15], time.Local)
	return t, err == nil
}

// listRunSummaries discovers provision runs under
// <vmdir>/.quickprovision — read-only: corrupt or partial state files
// are skipped, never fatal, so a GUI can always show whatever
// evidence exists.
func listRunSummaries(vmdir string) []runSummary {
	matches, _ := filepath.Glob(filepath.Join(vmdir, ".quickprovision", "*", "state.json"))
	var runs []runSummary
	for _, m := range matches {
		// AUT-TST-006: state.json is small by contract — cap the read
		// so a hostile multi-GB file cannot exhaust memory.
		fi, err := os.Stat(m)
		if err != nil || fi.Size() > 1<<20 {
			continue
		}
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var st runState
		if json.Unmarshal(b, &st) != nil || st.RunID == "" ||
			!safeJournalID(st.RunID) {
			continue
		}
		if !safeJournalID(st.OpID) {
			st.OpID = ""
		}
		// AUT-RUN-003: prefer the state's own timestamps; older files
		// fall back to the runId-embedded start and the file mtime.
		created, updated := st.CreatedAt, st.UpdatedAt
		if created == "" {
			if t, ok := runIDStart(st.RunID); ok {
				created = t.Format(time.RFC3339)
			}
		}
		if updated == "" {
			updated = fi.ModTime().Format(time.RFC3339)
		}
		status, lastErr := st.Status, boundField(st.LastError, 512)
		// A killed runner leaves state.json frozen at "running" — no
		// worker ever rewrites it. Reconcile on read the same verdict
		// op_recover gives the journal: dead worker = failed run. The
		// run stays resumable; `resume` is the recovery path.
		if status == "running" {
			if live, _ := runAppearsLive(vmdir, &st); !live {
				status = "failed"
				if lastErr == "" {
					lastErr = "worker dead"
				}
			}
		}
		runs = append(runs, runSummary{
			RunID: st.RunID, Profile: st.Profile, Workdir: st.Workdir,
			VMDir: vmdir, ArtifactsDir: filepath.Dir(m), OpID: st.OpID,
			Origin: st.Origin, ProfileHash: st.ProfileHash,
			Provider:     st.Provider,
			JournalState: opJournalState(vmdir, st.OpID),
			SSHPort:      st.SSHPort, CompletedIndex: st.CompletedIndex,
			Status:    status,
			Resumable: status != "completed",
			External:  true, // discovered, not launched by this process
			// AUT-STA-003: surface where/why — bounded so a hostile
			// state.json can't flood the list payload.
			CurrentStep: boundField(st.CurrentStep, 128),
			LastError:   lastErr,
			CreatedAt:   created, UpdatedAt: updated,
		})
	}
	return runs
}

func cmdList(args []string) int {
	vmdir := flag(args, "--vmdir", "")
	if vmdir == "" {
		emitErr("BAD_ARGS", "--vmdir required")
		return 1
	}
	runs := listRunSummaries(vmdir)
	if runs == nil {
		runs = []runSummary{}
	}
	out, _ := json.Marshal(runs)
	fmt.Println(string(out))
	return 0
}

// boundField caps a state.json string before it enters the `list`
// payload — state files are user-writable, so an unbounded field is a
// memory/JSON-bomb vector (AUT-TST-006).
func boundField(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// artifactCheck is one SHA256SUMS row verdict.
type artifactCheck struct {
	Path   string `json:"path"`
	Status string `json:"status"` // ok|missing|mismatch|invalid-path
}

// artifactVerdict is the verify-artifacts result — counts plus the
// per-file rows the GUI renders.
type artifactVerdict struct {
	Results []artifactCheck `json:"results"`
	OK      int             `json:"ok"`
	Bad     int             `json:"bad"`
}

// verifyArtifactsDir re-hashes every file listed in dir/SHA256SUMS
// (AUT-EVI-003) — read-only, never modifies files. A tampered
// manifest can't point the checker outside dir (AUT-SEC-003).
func verifyArtifactsDir(dir string) (artifactVerdict, error) {
	b, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return artifactVerdict{}, err
	}
	var v artifactVerdict
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		name := fields[1]
		if strings.Contains(name, "/") || strings.Contains(name, "..") {
			v.Results = append(v.Results, artifactCheck{name, "invalid-path"})
			v.Bad++
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			v.Results = append(v.Results, artifactCheck{name, "missing"})
			v.Bad++
			continue
		}
		status := "mismatch"
		if fmt.Sprintf("%x", sha256.Sum256(data)) == fields[0] {
			status = "ok"
			v.OK++
		} else {
			v.Bad++
		}
		v.Results = append(v.Results, artifactCheck{name, status})
	}
	return v, nil
}

// cmdVerifyArtifacts emits the integrity verdict as JSON for the GUI.
func cmdVerifyArtifacts(args []string) int {
	dir := flag(args, "--dir", "")
	if dir == "" {
		emitErr("BAD_ARGS", "--dir required")
		return 1
	}
	v, err := verifyArtifactsDir(dir)
	if err != nil {
		emitErr("NO_MANIFEST", "no SHA256SUMS in "+dir)
		return 1
	}
	out, _ := json.Marshal(map[string]any{
		"dir": dir, "checked": v.OK + v.Bad, "ok": v.OK, "bad": v.Bad,
		"results": v.Results,
	})
	fmt.Println(string(out))
	if v.Bad > 0 {
		return 1
	}
	return 0
}

// cmdResume finds the newest run under <vmdir>/.quickprovision whose state
// is not "completed" and re-enters the pipeline at the first step that
// never finished — same run id, key and SSH port, so the event stream
// continues where the dead run left off.
func cmdResume(args []string) int {
	vmdir := flag(args, "--vmdir", "")
	if vmdir == "" {
		emitErr("BAD_ARGS", "--vmdir required")
		return 1
	}
	st, err := latestUnfinishedRun(vmdir)
	if err != nil {
		emitErr("RESUME", err.Error())
		return 1
	}
	// AUT-LIF-003: never resume under a live runner — two processes on
	// the same run would fight over the VM, the seed port and the
	// ops journal. --force overrides for ops-journal-less edge cases.
	if !hasFlag(args, "--force") {
		if live, why := runAppearsLive(vmdir, st); live {
			emitErr("RESUME_LIVE",
				"run "+st.RunID+" appears live ("+why+
					") — cancel it first or pass --force")
			return 1
		}
	}
	p, err := loadProfile(st.Profile)
	if err != nil {
		emitErr("RESUME", "profile: "+err.Error())
		return 1
	}
	var provOverride provider
	if st.Provider == "attach" {
		// state.json carries the exact conf the run pinned — re-pin
		// it so resume can't land on a different conf in the dir.
		provOverride = &attachProvider{confPath: st.ConfPath}
	}
	if _, err := pickProvider(p); provOverride == nil && err != nil {
		emitErr("NO_PROVIDER", err.Error())
		return 1
	}
	if err := mergeRepairApprove(p, flag(args, "--repair-approve", "")); err != nil {
		emitErr("BAD_ARGS", err.Error())
		return 1
	}
	return runSteps(p, filepath.Dir(st.Profile), st.Workdir,
		hasFlag(args, "--keep"), hasFlag(args, "--delete-vm"),
		st, provOverride)
}

// latestUnfinishedRun scans <vmdir>/.quickprovision/*/state.json and picks
// the most recent run that did not complete.
func latestUnfinishedRun(vmdir string) (*runState, error) {
	matches, err := filepath.Glob(filepath.Join(vmdir, ".quickprovision", "*", "state.json"))
	if err != nil || len(matches) == 0 {
		return nil, fmt.Errorf("no runs under %s", vmdir)
	}
	var best *runState
	var bestMod time.Time
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err != nil || fi.Size() > 1<<20 {
			continue
		}
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var st runState
		if json.Unmarshal(b, &st) != nil || st.Status == "completed" ||
			st.RunID == "" || st.Profile == "" ||
			!safeJournalID(st.RunID) {
			continue
		}
		// A hostile opId must never reach ops/<id>.json — drop the
		// journal link but keep the run resumable.
		if !safeJournalID(st.OpID) {
			st.OpID = ""
		}
		if best == nil || fi.ModTime().After(bestMod) {
			best, bestMod = &st, fi.ModTime()
		}
	}
	if best == nil {
		return nil, fmt.Errorf("no unfinished runs under %s", vmdir)
	}
	return best, nil
}

// opJournalState returns the ops journal's raw `state` for opID —
// "" when the id is unsafe, the file is absent/corrupt, or the read
// fails. Read-only and bounded like state.json: ops files are
// user-writable, so an oversized one is skipped rather than parsed.
func opJournalState(vmdir, opID string) string {
	if opID == "" || !safeJournalID(opID) {
		return ""
	}
	p := filepath.Join(vmdir, "ops", opID+".json")
	fi, err := os.Stat(p)
	if err != nil || fi.Size() > 1<<20 {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	var o struct {
		State string `json:"state"`
	}
	if json.Unmarshal(b, &o) != nil {
		return ""
	}
	return o.State
}

// runAppearsLive reports whether the runner that owns this run state
// may still be alive: the ops journal records the worker pid on every
// step, and state.json keeps being rewritten — a fresh mtime with no
// journal entry means a run still in its pre-launch window.
func runAppearsLive(vmdir string, st *runState) (bool, string) {
	if st.OpID != "" && safeJournalID(st.OpID) {
		b, err := os.ReadFile(filepath.Join(vmdir, "ops", st.OpID+".json"))
		if err == nil {
			var o struct {
				WorkerPID int    `json:"workerPid"`
				State     string `json:"state"`
			}
			if json.Unmarshal(b, &o) == nil && o.WorkerPID > 0 &&
				o.State != "completed" && o.State != "failed" &&
				o.State != "cancelled" {
				if quickprovisionPidAlive(o.WorkerPID) {
					return true, fmt.Sprintf("worker pid %d", o.WorkerPID)
				}
			}
		}
	}
	// state.json's own workerPid is the runner's pid — the authoritative
	// liveness signal, immune to the quiet-wait problem that plagues
	// file mtimes (a live run in a long wait writes neither state.json
	// nor necessarily events.jsonl, but its process is still alive).
	// quickprovisionPidAlive guards against pid reuse.
	if st.WorkerPID > 0 && quickprovisionPidAlive(st.WorkerPID) {
		return true, fmt.Sprintf("state worker pid %d", st.WorkerPID)
	}
	// No usable journal/pid verdict — fall back to artifact freshness.
	// A run killed mid-step leaves state.json at "running" forever,
	// but its mtime stops moving; only a live runner keeps writing.
	if st.Status == "running" {
		matches, _ := filepath.Glob(filepath.Join(vmdir,
			".quickprovision", "*", "state.json"))
		for _, m := range matches {
			var probe runState
			if b, err := os.ReadFile(m); err == nil &&
				json.Unmarshal(b, &probe) == nil &&
				probe.RunID == st.RunID {
				// state.json is a step-boundary checkpoint, NOT a
				// heartbeat — a live run parked in a multi-hour wait
				// (await-install, wait-ssh, provision) leaves it
				// stale and would read as dead. events.jsonl IS the
				// heartbeat: progress emits on every poll during the
				// waits, so take the freshest artifact mtime.
				freshest := time.Time{}
				for _, f := range []string{m,
					filepath.Join(filepath.Dir(m), "events.jsonl")} {
					if fi, err := os.Stat(f); err == nil &&
						fi.ModTime().After(freshest) {
						freshest = fi.ModTime()
					}
				}
				if !freshest.IsZero() &&
					time.Since(freshest) < 2*time.Minute {
					return true, "run artifacts updated <2m ago"
				}
			}
		}
	}
	return false, ""
}

// quickprovisionPidAlive reports whether pid is a live quickprovision
// process — pids recycle, so a bare kill-0 could bless an unrelated
// process and block resume forever. Linux uses /proc cmdline; other
// Unix hosts use the portable kernel command name.
func quickprovisionPidAlive(pid int) bool {
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		return err == nil && strings.Contains(string(b), "quickprovision")
	}
	comm, ok := qelib.ProcComm(pid)
	return ok && strings.Contains(comm, "quickprovision")
}

// cmdProfile generates a ready-to-run zero-config profile for an OS
// triple — the user-facing answer to "what do I even put in the TOML".
// Everything the loader/provider can default stays out; the generated
// file carries the system triple plus an identity with a per-profile
// random password (never needed interactively — autologin + the
// ephemeral run key cover access — but sudo inside the guest wants
// it, so the file documents it in place). Provider support is
// validated at generation time: an OS without an automation provider
// fails here, not twenty minutes into a download.
func cmdProfile(args []string) int {
	var pos []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
		}
	}
	if len(pos) < 2 || len(pos) > 3 {
		emitErr("BAD_ARGS", "usage: quickprovision profile <os> <release> [edition]")
		return 1
	}
	p := &Profile{}
	p.System.OS = pos[0]
	p.System.Release = pos[1]
	if len(pos) == 3 {
		p.System.Edition = pos[2]
	}
	p.System.Arch = "amd64"
	p.Profile.Name = strings.Trim(p.System.OS+"-"+p.System.Release, "-")
	if p.System.Edition != "" {
		p.Profile.Name += "-" + strings.ToLower(p.System.Edition)
	}
	p.Identity.Hostname = p.Profile.Name
	p.Identity.Username = "quickemu"
	p.Identity.Password = ephemeralProfilePassword()
	// The loader normally fills this in — cmdProfile builds the struct
	// by hand, so run the same inference before probing support.
	p.Automation.Provider = inferProvider(p)
	if _, err := pickProvider(p); err != nil {
		emitErr("NO_PROVIDER", err.Error())
		return 1
	}
	// Minimal TOML — the loader defaults everything else (locale,
	// desktop autologin/visual_check, machine sizing). Comments carry
	// the two facts the user needs: edit freely, false means greeter.
	var b strings.Builder
	b.WriteString("# quickprovision profile — generated; every line is\n")
	b.WriteString("# overridable, nothing else is required. Run with:\n")
	b.WriteString("#   quickprovision run --profile <this-file> --dir <vm-dir>\n")
	b.WriteString("[system]\n")
	fmt.Fprintf(&b, "os = %q\n", p.System.OS)
	fmt.Fprintf(&b, "release = %q\n", p.System.Release)
	if p.System.Edition != "" {
		fmt.Fprintf(&b, "edition = %q\n", p.System.Edition)
	}
	fmt.Fprintf(&b, "arch = %q\n\n", p.System.Arch)
	b.WriteString("[identity]\n")
	fmt.Fprintf(&b, "hostname = %q\n", p.Identity.Hostname)
	fmt.Fprintf(&b, "username = %q\n", p.Identity.Username)
	fmt.Fprintf(&b, "password = %q\n", p.Identity.Password)
	fmt.Fprintf(&b, "\n# inferred automation provider: %s\n", p.Automation.Provider)
	if desktopExpected(p.System.OS, p.System.Edition) {
		b.WriteString("\n# desktop edition: autologin + visual verification default ON;\n")
		b.WriteString("# autologin = false under [identity] keeps the greeter instead.\n")
	}
	fmt.Print(b.String())
	return 0
}

// ephemeralProfilePassword mints a per-profile random password —
// printable, shell-safe (no quotes/spaces/backticks — the same
// charset the answerfile renderers survive unescaped), long enough
// that a leaked artifact is not a brute-force gift.
func ephemeralProfilePassword() string {
	const alphabet = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789"
	buf := make([]byte, 16)
	raw := make([]byte, 16)
	if _, err := crand.Read(raw); err != nil {
		// crypto/rand failure is a host defect — fall back to a
		// time-seeded shape rather than emitting a constant password.
		return fmt.Sprintf("qp%x", time.Now().UnixNano())
	}
	for i, r := range raw {
		buf[i] = alphabet[int(r)%len(alphabet)]
	}
	return string(buf)
}
