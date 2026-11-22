// profile.go: MachineProfile — the declarative input a run resolves
// against the catalog. TOML, matching the .conf → TOML migration; the
// cloud-init user-data it produces is YAML but that is output, not
// input.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"golang.org/x/crypto/ssh"
)

// Profile is the apiVersion-1 machine automation profile. Field names
// mirror the MachineProfile kind in the design doc; only the subset
// the engine actually consumes is modelled — unknown keys are ignored
// so profiles can grow ahead of the engine.
type Profile struct {
	sourcePath string // file the profile was loaded from (resume needs it)
	Profile    struct {
		Name        string `toml:"name"`
		Description string `toml:"description"`
	} `toml:"profile"`
	System struct {
		OS      string `toml:"os"`
		Release string `toml:"release"`
		Edition string `toml:"edition"`
		Arch    string `toml:"arch"`
		// DebianSuite is runtime-only (toml:"-"): debianPreseed.prepare
		// stamps the codename read off the ISO's own /dists/ tree when
		// a respin rebased d-i onto a newer Debian than the release
		// pin implies (OMV 8.3.1 ships trixie; earlier 8.x were
		// bookworm). renderPreseed prefers it over the static pins.
		DebianSuite string `toml:"-"`
		// DebianDiskDev is runtime-only (toml:"-"): debianPreseed.
		// prepare stamps the guest block device of the system disk
		// (derived from the conf's storage= key) so the preseed can
		// answer partman-auto/disk and grub-installer/bootdev —
		// both prompts otherwise stall the install on a device
		// question even fully unattended.
		DebianDiskDev string `toml:"-"`
	} `toml:"system"`
	Machine struct {
		CPUs     int    `toml:"cpus"`
		RAM      string `toml:"ram"`
		DiskSize string `toml:"disk_size"`
		SSHPort  int    `toml:"ssh_port"`
		Boot     string `toml:"boot"` // efi|legacy|secure — empty keeps the conf default
	} `toml:"machine"`
	Identity struct {
		Hostname          string   `toml:"hostname"`
		Username          string   `toml:"username"`
		Password          string   `toml:"password"`
		PasswordEnv       string   `toml:"password_env"`
		SSHKeyFile        string   `toml:"ssh_key_file"`
		SSHAuthorizedKeys []string `toml:"ssh_authorized_keys"`
		AllowPwAuth       bool     `toml:"allow_pw_auth"`
		// Autologin signs the identity user straight into a graphical
		// session at boot — the detected display manager (gdm/sddm/
		// lightdm/lxdm/nodm/greetd on Linux, Winlogon on Windows,
		// autoLoginUser on macOS) is configured during provision so
		// the VM opens on a desktop, not a login screen. Linux DMs
		// autologin fine without a password; Windows also needs
		// identity.password to seed DefaultPassword.
		Autologin bool `toml:"autologin"`
	} `toml:"identity"`
	Locale struct {
		Lang     string `toml:"lang"`
		Keyboard string `toml:"keyboard"`
		Timezone string `toml:"timezone"`
	} `toml:"locale"`
	Automation struct {
		Provider           string `toml:"provider"`
		InstallTimeoutMin  int    `toml:"install_timeout_min"`
		SSHTimeoutMin      int    `toml:"ssh_timeout_min"`
		AllowVisualInstall bool   `toml:"allow_visual_install"`
		// RecheckIntervalMin schedules periodic re-verification —
		// consumers (quickgui) re-run `quickprovision reconfigure`
		// on the running VM at this cadence to detect environment
		// degradation. 0 = verify once and done.
		RecheckIntervalMin int `toml:"recheck_interval_min"`
		// RepairApprove pre-approves gated repair levels —
		// "safe-confirm", "privileged-confirm" or "all". A repair
		// whose level isn't approved emits verify.repair
		// pending-approval and leaves the check failed;
		// "manual-only" repairs are never auto-run.
		RepairApprove []string `toml:"repair_approve"`
	} `toml:"automation"`
	Provision struct {
		Packages []string `toml:"packages"`
		Services []string `toml:"services"`
		// Env lists host environment variables exported into every
		// provision command over SSH — the declared-name opt-in that
		// carries secrets (API keys, tokens) to guest config without
		// writing them into the TOML. Values resolve at run time; an
		// unset or empty var is simply not exported.
		Env []string `toml:"env"`
		// Users creates extra accounts beyond the profile identity —
		// each gets a home dir, optional groups/shell/sudoers and its
		// own authorized_keys.
		Users []ProvUser `toml:"users"`
		// Sysctl writes each key=value into /etc/sysctl.d/ and applies
		// it with sysctl --system.
		Sysctl map[string]string `toml:"sysctl"`
		Files  []struct {
			Source      string `toml:"source"`
			Destination string `toml:"destination"`
			Mode        string `toml:"mode"`
			Owner       string `toml:"owner"`
		} `toml:"files"`
		Commands []ProvCommand `toml:"commands"`
		// Purposes names development-environment roles ("flutter",
		// "python", "docker"…) — each splices its packages,
		// install-if-absent toolchain commands, resource floors and
		// smoke-test verify checks into the profile at load time.
		// See purposes.go for the catalogue.
		Purposes []string `toml:"purposes"`
	} `toml:"provision"`
	Verify   []VerifyCheck `toml:"verify"`
	Finalize struct {
		Shutdown bool   `toml:"shutdown"`
		Snapshot string `toml:"snapshot"`
		// Scrub wipes guest-unique state after verify and before
		// shutdown (virt-sysprep style): machine-id, SSH host keys
		// (with a first-boot regen unit), package cache, logs, tmp
		// and shell history. Opt-in: sealing a golden image wants
		// it, a personalised VM may not.
		Scrub bool `toml:"scrub"`
	} `toml:"finalize"`
}

// VerifyCheck is one post-installation check run over SSH. Type is
// "command" today — the fields below already express the typed model
// (severity, timeout, retry, dependencies) the UI check catalogue
// consumes.
// ProvUser is one [[provision.users]] entry — an extra account with
// its own home, optional groups/shell/sudo and authorized_keys line.
// The guest-side creator dispatches on whatever user tooling the guest
// ships (useradd, busybox adduser, BSD pw, macOS dscl).
type ProvUser struct {
	Name   string   `toml:"name"`
	Shell  string   `toml:"shell"`
	Groups []string `toml:"groups"`
	Sudo   bool     `toml:"sudo"`
	Key    string   `toml:"key"` // authorized_keys line
}

// ProvCommand is one [[provision.commands]] entry — a named guest
// command, optionally as another user, optionally followed by a
// reboot when the change only takes effect on boot.
type ProvCommand struct {
	Name string `toml:"name"`
	Run  string `toml:"run"`
	As   string `toml:"as"`
	// Platforms gates the command to guest families (same vocabulary
	// as verify.platforms) — a mismatched guest emits notApplicable
	// and skips, so bash can never reach a Windows/RouterOS shell.
	Platforms []string `toml:"platforms"`
	// Reboot reboots the guest after this command succeeds and
	// re-dials SSH before the next command — kernel or init
	// changes that only take effect on boot.
	Reboot bool `toml:"reboot"`
}

type VerifyCheck struct {
	Name string `toml:"name"`
	// Type is "command" (default — run/expect) or a typed check the
	// engine compiles to a guest command: "service" (init state),
	// "file" (exists/contains/mode/owner/group/sha256/kind),
	// "port" (TCP probe), "http" (curl with status/body/header
	// expectations), "dns" (resolution + record type), or a
	// host-side probe: "tcp", "banner" (protocol banner grab),
	// "tls" (certificate inspection), "qmp", "qmp-probe", "proc",
	// "snapshot", "manifest".
	Type   string `toml:"type"`
	Run    string `toml:"run"`
	Expect string `toml:"expect"`
	// Typed parameters — only meaningful for their type.
	Package string `toml:"package"` // package name (type package)
	Process string `toml:"process"` // pgrep -f pattern (type process)
	// Bin is the executable a "binary" check probes (`command -v`)
	// — the atomic presence atom. repair_packages defaults to it
	// when unset, so "is it there" installs it when it isn't.
	Bin string `toml:"bin"`
	// Derive names a check archetype the loader expands into its
	// atomic stack — "tool" (X-installed + X-runnable), "service"
	// (X-running + X-enabled + X-no-restart-loop), "daemon" (both).
	// The marker's name is the target; bin/package/service fields
	// override the binary/package/unit names when they differ.
	Derive string `toml:"derive"`
	// Host-side checks (no SSH needed): tcp dials host:port from the
	// runner (port=0 → the run's sshPort), qmp sends guest-ping over
	// the VM's QMP socket, proc checks the QEMU pid is alive.
	Service  string `toml:"service"`
	State    string `toml:"state"`    // active|enabled|failed|inactive (service)
	Path     string `toml:"path"`     // file
	Contains string `toml:"contains"` // file content grep
	Mode     string `toml:"mode"`     // file octal mode, e.g. "600"
	Host     string `toml:"host"`     // port/http/tls/banner (default 127.0.0.1)
	Port     int    `toml:"port"`
	URL      string `toml:"url"`
	// file depth: kind narrows the existence probe (file|dir|
	// symlink|any, default file), absent inverts it (! -e), owner/
	// group pin the stat owner name, sha256 pins the content digest.
	Kind   string `toml:"kind"`
	Absent bool   `toml:"absent"`
	Owner  string `toml:"owner"`
	Group  string `toml:"group"`
	SHA256 string `toml:"sha256"`
	// http depth: expect_status pins the HTTP status code,
	// expect_body/expect_header grep the response body/header dump —
	// any of them switches the probe to a curl-only path that can
	// actually verify them (the plain fallback chain can't). insecure
	// maps to curl -k for self-signed lab certs.
	ExpectStatus int    `toml:"expect_status"`
	ExpectBody   string `toml:"expect_body"`
	ExpectHeader string `toml:"expect_header"`
	// tls (host-side): SNI server name for the handshake — defaults
	// to host. value is the minimum days-to-expiry gate (0 = off);
	// expect substring-matches the cert summary line.
	TLSServerName string `toml:"servername"`
	Insecure      bool   `toml:"insecure"`
	// dns depth: record selects the DNS record type for dig/drill
	// probes (A|AAAA|PTR|TXT|…; empty = address lookup); expect
	// substring-matches the resolved answer.
	Record string `toml:"record"`
	// Metric checks compare a numeric guest reading against a
	// threshold — metric names the reading (cpu-count, mem-total-mb,
	// mem-avail-mb, disk-free-pct, inode-free-pct, load1), op the
	// comparison (< <= > >= == !=) and value the threshold.
	Metric string  `toml:"metric"`
	Op     string  `toml:"op"`
	Value  float64 `toml:"value"`
	// phase gates WHEN the check runs: "" / "install" (default) runs
	// in the main verify pass; "post-reboot" runs only after the
	// guest-reboot → ssh-return cycle the runner inserts when such
	// checks exist — persistence proofs (config survives reboot).
	Phase string `toml:"phase"`
	// platforms restricts the check to guest OS families
	// (linux|windows|macos); a check that doesn't match resolves to
	// "notApplicable" without executing.
	Platforms []string `toml:"platforms"`
	// severity drives run outcome: "required" (default) fails the
	// run, "warning" and "info" are reported but never fail it.
	Severity string `toml:"severity"`
	// timeout_sec bounds the remote command (default 60 — an
	// unbounded check could wedge the run); retries re-attempts a
	// failed check before it's declared failed/timedOut.
	TimeoutSec int `toml:"timeout_sec"`
	Retries    int `toml:"retries"`
	// needs names earlier checks that must pass before this one
	// runs — a failed/blocked dependency marks it "blocked", so a
	// dead ssh-alive doesn't report ten phantom failures.
	Needs []string `toml:"needs"`
	// capability groups the check under a named VM capability
	// (e.g. "compile-dotnet", "isolation") — the readiness rollup
	// and the UI group results by it; purposes fill it with the
	// purpose id automatically.
	Capability string `toml:"capability"`
	// repair runs a corrective guest command after the check's
	// final failure, then re-runs the check once — the verdict
	// reports whether the repair fixed it (repaired: true). The
	// command is profile-declared, so it never hides what it did.
	Repair string `toml:"repair"`
	// repair_packages lists canonical package names the repair
	// installs before re-checking — "not just check it's installed,
	// install it". Names go through the same pkgTranslate aliases as
	// provision.packages, and installs always run privileged (the
	// privilege prefix), independent of repair_as.
	RepairPkgs []string `toml:"repair_packages"`
	// repair_as: "" runs the repair as the SSH login user, "root"
	// runs it through the privilege prefix (sudo -n) — most repairs
	// (group changes, service restarts) need it.
	RepairAs string `toml:"repair_as"`
	// repair_level gates auto-execution of the repair action:
	// "safe-auto" (the default — runs on failure), "safe-confirm"
	// and "privileged-confirm" run only when the run approves the
	// level (automation.repair_approve or --repair-approve), and
	// "manual-only" never auto-runs — the repair is reported for an
	// operator to apply. A gated repair leaves the check failed and
	// sets repairPending on the verdict.
	RepairLevel string `toml:"repair_level"`
	// repair_id is the repair's stable identifier — consumers diff
	// and dedupe actions across runs; empty defaults to the check
	// name.
	RepairID string `toml:"repair_id"`
	// repair_risk labels the action's blast radius — low|medium|
	// high — metadata the UI shows next to the approval prompt.
	RepairRisk string `toml:"repair_risk"`
	// repair_flags declares side effects — requires-reboot,
	// creates-snapshot, changes-network, changes-permissions — so
	// consumers can warn or schedule before approving. requires-
	// reboot additionally marks a still-failing re-check with
	// rebootRequired (the fix may only apply after a fresh boot).
	RepairFlags []string `toml:"repair_flags"`
	// repair_rollback declares the undo command — emitted with the
	// repair events, never auto-executed.
	RepairRollback string `toml:"repair_rollback"`
	// post_repair_checks names earlier checks re-verified once this
	// repair succeeds — probes that failed on the same root cause
	// without declaring a needs edge get a fresh verdict, and
	// dependents deferred as blocked re-evaluate against it.
	RepairPost []string `toml:"post_repair_checks"`
	// steps declares the sub-checks of a type="chain" marker —
	// [[verify.steps]] entries, each itself a check (any non-marker
	// type). The marker expands into <name>-<step> atoms, each needs-
	// chained to the previous step so a failed setup blocks the rest
	// of the scenario instead of emitting phantom failures.
	Steps []VerifyCheck `toml:"steps"`
}

// loadProfile reads + validates a TOML profile, applying defaults for
// anything omitted. Validation only rejects what would make a run
// nonsensical — capability checks (does this OS support the provider)
// happen at plan time when the catalog is consulted.
func loadProfile(path string) (*Profile, error) {
	return loadProfileMode(path, false)
}

// loadProfileForAttach loads a profile for --attach: the guest is
// already installed, so system.os/system.release stop being required
// (there is no install to describe). system.os still serves as an
// expectation — attach compares its family against the conf's
// guest_os and warns on mismatch; when absent it is derived from the
// conf instead.
func loadProfileForAttach(path string) (*Profile, error) {
	return loadProfileMode(path, true)
}

func loadProfileMode(path string, attach bool) (*Profile, error) {
	p, err := parseProfileMode(path, attach)
	if err != nil {
		return nil, err
	}
	if err := validateProfile(p); err != nil {
		return nil, err
	}
	return p, nil
}

func parseProfileMode(path string, attach bool) (*Profile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p Profile
	if err := toml.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if abs, err := filepath.Abs(path); err == nil {
		p.sourcePath = abs
	}
	if p.System.OS == "" && !attach {
		return nil, fmt.Errorf("system.os is required")
	}
	if p.System.Release == "" && !attach {
		return nil, fmt.Errorf("system.release is required")
	}
	if p.System.Arch == "" {
		p.System.Arch = "amd64"
	}
	if p.Profile.Name == "" {
		p.Profile.Name = strings.Trim(p.System.OS+"-"+p.System.Release, "-")
	}
	// Attach runs never default the hostname into the VM's name —
	// an undeclared identity.hostname must NOT rename a foreign guest.
	if p.Identity.Hostname == "" && !attach {
		p.Identity.Hostname = p.Profile.Name
	}
	// Always scrub — an explicit hostname= in the TOML reaches shell
	// (proxmox firstboot), Nix (nixos config) and XML renderers;
	// safeHostname keeps only DNS-safe chars so "a; rm -rf /" or a
	// quote/backtick can't inject into the guest.
	p.Identity.Hostname = safeHostname(p.Identity.Hostname)
	if p.Identity.Username == "" {
		p.Identity.Username = "quickemu"
	}
	// Same rule as the hostname: the name lands unquoted in shell
	// (useradd, preseed late_command), Nix attrnames, sudoers paths
	// and JSON — keep only the POSIX-login subset everywhere.
	p.Identity.Username = safeUsername(p.Identity.Username)
	// Locale fields reach shell (zoneinfo ln -sf), YAML answer files,
	// Nix strings, kickstart and the quickemu conf — all unquoted.
	// Restrict each to its real-world charset (QP-SEC-004/005).
	p.Locale.Lang = safeLocale(p.Locale.Lang)
	p.Locale.Keyboard = safeKeymap(p.Locale.Keyboard)
	p.Locale.Timezone = safeZone(p.Locale.Timezone)
	p.Machine.RAM = safeAlnum(p.Machine.RAM)
	p.Machine.DiskSize = safeAlnum(p.Machine.DiskSize)
	p.Machine.Boot = safeAlnum(p.Machine.Boot)
	// A password is typed verbatim into serial dialogs (vyos,
	// routeros) — CR/LF would inject extra answers into the
	// conversation. No legitimate password needs them here.
	p.Identity.Password = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, p.Identity.Password)
	// authorized_keys lines support leading OPTIONS (command=, env=,
	// from=) — a crafted "key" could smuggle `command="…"` into every
	// guest's authorized_keys. Keep only the strict
	// "type base64 [comment]" shape (QP-SEC-004).
	p.Identity.SSHAuthorizedKeys = cleanSSHKeys(p.Identity.SSHAuthorizedKeys)
	// ssh_key_file is the host-side credential the runner connects
	// with — but nothing wrote its public half into the guest's
	// authorized_keys, so the declared identity lost SSH access as
	// soon as the ephemeral run key disappeared (seen live on
	// NetBSD: dev ended with only the run key). Derive the pubkey
	// here so every renderer converges it without per-provider
	// wiring; a missing/unparseable file stays non-fatal — the
	// credential check at run start reports it.
	if p.Identity.SSHKeyFile != "" {
		kf := p.Identity.SSHKeyFile
		if !filepath.IsAbs(kf) {
			kf = filepath.Join(filepath.Dir(path), kf)
		}
		if b, err := os.ReadFile(kf); err == nil {
			if signer, err := ssh.ParsePrivateKey(b); err == nil {
				pub := strings.TrimSpace(
					string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
				if !slices.Contains(p.Identity.SSHAuthorizedKeys, pub) {
					p.Identity.SSHAuthorizedKeys = append(
						p.Identity.SSHAuthorizedKeys, pub)
				}
			}
		}
	}
	// GUEST-06: password_env keeps secrets out of the TOML — the
	// value is resolved from the process environment at load time so
	// answer-file rendering stays unchanged.
	if p.Identity.Password == "" && p.Identity.PasswordEnv != "" {
		p.Identity.Password = os.Getenv(p.Identity.PasswordEnv)
	}
	if p.Machine.CPUs <= 0 {
		p.Machine.CPUs = 2
	}
	if p.Machine.RAM == "" {
		p.Machine.RAM = "4G"
	}
	if p.Automation.Provider == "" || p.Automation.Provider == "auto" {
		p.Automation.Provider = inferProvider(&p)
	}
	if p.Automation.InstallTimeoutMin <= 0 {
		p.Automation.InstallTimeoutMin = 45
	}
	if p.Automation.SSHTimeoutMin <= 0 {
		p.Automation.SSHTimeoutMin = 15
	}
	if p.Automation.RecheckIntervalMin < 0 {
		return nil, fmt.Errorf("automation.recheck_interval_min %d is negative",
			p.Automation.RecheckIntervalMin)
	}
	// Purpose roles splice their packages/commands/checks first so
	// presets and declared checks validate against the concrete list;
	// preset markers expand second — names and needs resolve against
	// real entries, never against the marker.
	expandPurposes(&p)
	expandVerifyPresets(&p)
	return &p, nil
}

// validateProfile enforces the semantic contract AUT-TOML-004 asks
// for — syntax-level problems the TOML parser can't see. Sanitization
// above already ran, so values here are canonical.
func validateProfile(p *Profile) error {
	// machine.boot is a closed enum; anything else would silently keep
	// the conf default and surprise the user who asked for legacy.
	switch p.Machine.Boot {
	case "", "efi", "legacy", "secure":
	default:
		return fmt.Errorf("machine.boot must be efi, legacy or secure (got %q)",
			p.Machine.Boot)
	}
	if p.Machine.SSHPort < 0 || p.Machine.SSHPort > 65535 {
		return fmt.Errorf("machine.ssh_port must be 0 (auto) or 1-65535 (got %d)",
			p.Machine.SSHPort)
	}
	// automation.repair_approve is a closed enum — a typo would
	// silently leave every gated repair pending.
	for _, lvl := range p.Automation.RepairApprove {
		switch lvl {
		case "safe-confirm", "privileged-confirm", "all":
		default:
			return fmt.Errorf("automation.repair_approve entry %q — "+
				"expected safe-confirm|privileged-confirm|all", lvl)
		}
	}
	// password_env names an environment variable — anything outside
	// the POSIX identifier set can never resolve.
	if p.Identity.PasswordEnv != "" &&
		!regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(p.Identity.PasswordEnv) {
		return fmt.Errorf("identity.password_env %q is not a valid variable name",
			p.Identity.PasswordEnv)
	}
	// provision.env entries are shell variable names — same POSIX
	// identifier rule as password_env, applied to each element.
	envNameRe := regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	for i, name := range p.Provision.Env {
		if !envNameRe.MatchString(name) {
			return fmt.Errorf("provision.env[%d] %q is not a valid variable name",
				i, name)
		}
	}
	// provision.files: destination is a guest-absolute path, mode an
	// octal permission, and no two entries may claim the same target.
	seenDest := map[string]bool{}
	modeRe := regexp.MustCompile(`^[0-7]{3,4}$`)
	for i, f := range p.Provision.Files {
		if f.Source == "" {
			return fmt.Errorf("provision.files[%d].source is required", i)
		}
		if !strings.HasPrefix(f.Destination, "/") {
			return fmt.Errorf("provision.files[%d].destination %q must be an absolute guest path",
				i, f.Destination)
		}
		if f.Destination == "/" {
			return fmt.Errorf("provision.files[%d].destination refuses to target /", i)
		}
		if seenDest[f.Destination] {
			return fmt.Errorf("provision.files[%d].destination %q is declared twice",
				i, f.Destination)
		}
		seenDest[f.Destination] = true
		if f.Mode != "" && !modeRe.MatchString(f.Mode) {
			return fmt.Errorf("provision.files[%d].mode %q must be octal (e.g. 0644)",
				i, f.Mode)
		}
		// owner lands inside `chown <owner> <dest>` on the guest —
		// user[:group] with POSIX name chars only, nothing shell-ish.
		if f.Owner != "" &&
			!regexp.MustCompile(`^[A-Za-z0-9_.-]+(:[A-Za-z0-9_.-]+)?$`).
				MatchString(f.Owner) {
			return fmt.Errorf("provision.files[%d].owner %q must be user[:group]",
				i, f.Owner)
		}
	}
	// provision.purposes: every role must exist in the catalogue —
	// a typo would silently provision nothing.
	for _, name := range p.Provision.Purposes {
		if _, ok := purposes[name]; !ok {
			return fmt.Errorf("provision.purposes: unknown purpose %q (catalogue: %s)",
				name, purposeNames())
		}
	}
	// provision.commands: name is the event/log identity — required
	// and unique; run is the payload — empty commands are dead weight.
	seenCmd := map[string]bool{}
	for i, c := range p.Provision.Commands {
		if strings.TrimSpace(c.Name) == "" {
			return fmt.Errorf("provision.commands[%d].name is required", i)
		}
		if seenCmd[c.Name] {
			return fmt.Errorf("provision.commands[%d].name %q is declared twice",
				i, c.Name)
		}
		seenCmd[c.Name] = true
		if strings.TrimSpace(c.Run) == "" {
			return fmt.Errorf("provision.commands[%d] (%s) has an empty run",
				i, c.Name)
		}
		// `as` becomes `sudo -u <as>` — a bare account name, never a
		// flag or expression.
		if c.As != "" &&
			!regexp.MustCompile(`^[A-Za-z0-9_.-]+$`).MatchString(c.As) {
			return fmt.Errorf("provision.commands[%d] (%s) as %q is not a valid account name",
				i, c.Name, c.As)
		}
		for _, pl := range c.Platforms {
			if !guestPlatforms[pl] {
				return fmt.Errorf("provision.commands[%d] (%s) unknown "+
					"platform %q — linux|windows|macos|freebsd|openbsd|"+
					"netbsd|dragonflybsd|routeros|illumos|haiku",
					i, c.Name, pl)
			}
		}
	}
	// provision.users: name is a bare POSIX account (it lands in
	// useradd/sudoers.d); shell must be absolute; the key must be a
	// strict authorized_keys line.
	userRe := regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
	for i, u := range p.Provision.Users {
		if !userRe.MatchString(u.Name) {
			return fmt.Errorf("provision.users[%d].name %q is not a valid account name",
				i, u.Name)
		}
		if u.Shell != "" && !strings.HasPrefix(u.Shell, "/") {
			return fmt.Errorf("provision.users[%d] (%s) shell %q must be an absolute path",
				i, u.Name, u.Shell)
		}
		if u.Key != "" && !sshKeyShapeRe.MatchString(strings.TrimSpace(u.Key)) {
			return fmt.Errorf("provision.users[%d] (%s) key is not a valid authorized_keys line",
				i, u.Name)
		}
	}
	// provision.sysctl: keys are dotted sysctl names; values are
	// written verbatim into sysctl.d — reject newlines so the file
	// can't be split into extra directives.
	sysctlRe := regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.\-]*$`)
	for k, v := range p.Provision.Sysctl {
		if !sysctlRe.MatchString(k) {
			return fmt.Errorf("provision.sysctl key %q is not a valid sysctl name", k)
		}
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("provision.sysctl[%q] value must not contain newlines", k)
		}
	}
	// verify: a check without a name can't be reported; expect is a
	// substring match (documented), so only emptiness of `run` matters.
	seenChk := map[string]bool{}
	// postRebootNames collects phase="post-reboot" checks up front —
	// install-phase checks must never needs-depend on them: the dep
	// would never produce a status during the install pass and the
	// dependent would wedge as blocked.
	postRebootNames := map[string]bool{}
	for _, v := range p.Verify {
		if verifyPhaseLabel(v.Phase) == "post-reboot" {
			postRebootNames[v.Name] = true
		}
	}
	for i, v := range p.Verify {
		if strings.TrimSpace(v.Name) == "" {
			return fmt.Errorf("verify[%d].name is required", i)
		}
		if seenChk[v.Name] {
			return fmt.Errorf("verify[%d].name %q is declared twice", i, v.Name)
		}
		// NOTE: the name joins seenChk only AFTER the needs/
		// post_repair_checks validation at the bottom of the loop —
		// those fields must name an EARLIER check, and marking the
		// name up front would let a check depend on itself.
		switch v.Type {
		case "", "command":
			if strings.TrimSpace(v.Run) == "" {
				return fmt.Errorf("verify[%d] (%s) has an empty run", i, v.Name)
			}
		case "manual":
			// Human review point — never executed, never fails; run
			// may carry instructions for the operator.
		case "metric":
			if metricCmd(v.Metric) == "" {
				return fmt.Errorf("verify[%d] (%s) unknown metric %q — cpu-count|mem-total-mb|mem-avail-mb|disk-free-pct|inode-free-pct|disk-free-mb|load1|load5|load15|mem-psi",
					i, v.Name, v.Metric)
			}
			switch v.Op {
			case "<", "<=", ">", ">=", "==", "!=":
			default:
				return fmt.Errorf("verify[%d] (%s) metric needs op < <= > >= == !=", i, v.Name)
			}
			if v.Value == 0 && v.Op != "!=" {
				return fmt.Errorf("verify[%d] (%s) metric needs a nonzero value= threshold", i, v.Name)
			}
		case "service":
			if v.Service == "" || (v.State != "" && v.State != "active" &&
				v.State != "enabled" && v.State != "failed" && v.State != "inactive") {
				return fmt.Errorf("verify[%d] (%s) type service needs service= and state active|enabled|failed|inactive", i, v.Name)
			}
		case "file":
			if v.Path == "" {
				return fmt.Errorf("verify[%d] (%s) type file needs path=", i, v.Name)
			}
			switch v.Kind {
			case "", "file", "dir", "symlink", "any":
			default:
				return fmt.Errorf("verify[%d] (%s) file kind must be file|dir|symlink|any", i, v.Name)
			}
		case "port":
			if v.Port <= 0 || v.Port > 65535 {
				return fmt.Errorf("verify[%d] (%s) type port needs port= 1-65535", i, v.Name)
			}
		case "http":
			if v.URL == "" && v.Port <= 0 {
				return fmt.Errorf("verify[%d] (%s) type http needs url= or port=", i, v.Name)
			}
		case "package":
			if v.Package == "" {
				return fmt.Errorf("verify[%d] (%s) type package needs package=", i, v.Name)
			}
		case "process":
			if v.Process == "" {
				return fmt.Errorf("verify[%d] (%s) type process needs process=", i, v.Name)
			}
		case "tcp":
			if v.Port < 0 || v.Port > 65535 {
				return fmt.Errorf("verify[%d] (%s) type tcp needs port= 0-65535 (0 = run ssh port)", i, v.Name)
			}
		case "banner":
			if v.Port < 0 || v.Port > 65535 {
				return fmt.Errorf("verify[%d] (%s) type banner needs port= 0-65535 (0 = 22)", i, v.Name)
			}
		case "tls":
			if v.Port < 0 || v.Port > 65535 {
				return fmt.Errorf("verify[%d] (%s) type tls needs port= 0-65535 (0 = 443)", i, v.Name)
			}
			if v.Value < 0 {
				return fmt.Errorf("verify[%d] (%s) tls value= (min days to expiry) can't be negative", i, v.Name)
			}
		case "binary":
			if v.Bin == "" {
				return fmt.Errorf("verify[%d] (%s) type binary needs bin=", i, v.Name)
			}
		case "mount", "sysctl":
			if v.Path == "" {
				return fmt.Errorf("verify[%d] (%s) type %s needs path=",
					i, v.Name, v.Type)
			}
		case "listener":
			if v.Port <= 0 || v.Port > 65535 {
				return fmt.Errorf("verify[%d] (%s) type listener needs port= 1-65535",
					i, v.Name)
			}
		case "dns":
			if v.Host == "" {
				return fmt.Errorf("verify[%d] (%s) type dns needs host=", i, v.Name)
			}
		case "version":
			if v.Bin == "" || v.Expect == "" {
				return fmt.Errorf("verify[%d] (%s) type version needs "+
					"bin= and expect=<version>", i, v.Name)
			}
			switch v.Op {
			case "<", "<=", ">", ">=", "==", "!=":
			default:
				return fmt.Errorf("verify[%d] (%s) version needs op < <= > >= == !=",
					i, v.Name)
			}
		case "log":
			// service (unit), state (severity) and value (window
			// seconds) are all optional — the bare atom asserts "no
			// error entries in the last 10 minutes".
		case "derive":
			switch v.Derive {
			case "tool", "service", "daemon", "web-service", "mount":
			default:
				return fmt.Errorf("verify[%d] (%s) unknown archetype %q — "+
					"tool|service|daemon|web-service|mount", i, v.Name, v.Derive)
			}
			if v.Derive == "mount" && v.Path == "" {
				return fmt.Errorf("verify[%d] (%s) derive mount needs "+
					"path= (the mountpoint)", i, v.Name)
			}
		case "chain", "group":
			// A surviving chain/group marker has no steps — expansion
			// kept it only so validation could name it.
			return fmt.Errorf("verify[%d] (%s) type %s needs at "+
				"least one [[verify.steps]] step", i, v.Name, v.Type)
		case "qmp", "qmp-probe", "proc", "snapshot", "manifest":
			// Host-side checks — no fields, no SSH channel needed.
		case "preset":
			switch v.Name {
			case "basic", "full", "production", "smoke", "certify":
			default:
				return fmt.Errorf("verify[%d] unknown preset %q — smoke|basic|full|production|certify", i, v.Name)
			}
		default:
			return fmt.Errorf("verify[%d] (%s) unknown type %q — command|service|file|port|http|manual|metric|package|process|binary|mount|listener|dns|version|log|sysctl|tcp|banner|tls|qmp|qmp-probe|proc|snapshot|manifest|derive|preset|chain|group",
				i, v.Name, v.Type)
		}
		for _, pl := range v.Platforms {
			if !guestPlatforms[pl] {
				return fmt.Errorf("verify[%d] (%s) unknown platform %q — "+
					"linux|windows|macos|freebsd|openbsd|netbsd|"+
					"dragonflybsd|routeros|illumos|haiku",
					i, v.Name, pl)
			}
		}
		// expect is an output-substring match — on POSIX/Windows the
		// silent types (rc-only probes) can never satisfy it, so an
		// expect there is a guaranteed-failure footgun. RouterOS
		// compiles those same types to :put-emitting commands, so a
		// routeros-only gate keeps expect usable where it has output
		// to match. The rule lives in expectForbidden — shared with
		// the coded-issue validator.
		if expectForbidden(v) {
			return fmt.Errorf("verify[%d] (%s) type %s emits no "+
				"output on POSIX/Windows — expect %q can never "+
				"match (gate platforms to routeros, which emits "+
				"verdicts, or drop expect)", i, v.Name, v.Type, v.Expect)
		}
		switch verifyPhaseLabel(v.Phase) {
		case "", "post-reboot":
		default:
			return fmt.Errorf("verify[%d] (%s) phase %q — only \"\"|install|post-reboot",
				i, v.Name, v.Phase)
		}
		switch v.Severity {
		case "", "required", "warning", "info":
		default:
			return fmt.Errorf("verify[%d] (%s) severity %q is not required|warning|info",
				i, v.Name, v.Severity)
		}
		if v.TimeoutSec < 0 {
			return fmt.Errorf("verify[%d] (%s) timeout_sec %d is negative", i, v.Name, v.TimeoutSec)
		}
		if v.Retries < 0 {
			return fmt.Errorf("verify[%d] (%s) retries %d is negative", i, v.Name, v.Retries)
		}
		switch v.RepairAs {
		case "", "root":
		default:
			return fmt.Errorf("verify[%d] (%s) repair_as %q — only \"\" or \"root\"",
				i, v.Name, v.RepairAs)
		}
		if v.RepairAs == "root" && v.Repair == "" {
			return fmt.Errorf("verify[%d] (%s) repair_as without repair", i, v.Name)
		}
		for _, pkg := range v.RepairPkgs {
			if pkg == "" {
				return fmt.Errorf("verify[%d] (%s) repair_packages has an empty entry",
					i, v.Name)
			}
		}
		// A repair action exists when a command, package list or a
		// binary self-repair is declared — the level/metadata fields
		// describe that action and are meaningless without one.
		hasRepair := v.Repair != "" || len(v.RepairPkgs) > 0 ||
			(v.Type == "binary" && v.Bin != "")
		switch v.RepairLevel {
		case "", "safe-auto", "safe-confirm", "privileged-confirm", "manual-only":
		default:
			return fmt.Errorf("verify[%d] (%s) repair_level %q — expected "+
				"safe-auto|safe-confirm|privileged-confirm|manual-only",
				i, v.Name, v.RepairLevel)
		}
		if v.RepairLevel != "" && !hasRepair {
			return fmt.Errorf("verify[%d] (%s) repair_level without a repair "+
				"action (repair, repair_packages or a binary self-repair)",
				i, v.Name)
		}
		switch v.RepairRisk {
		case "", "low", "medium", "high":
		default:
			return fmt.Errorf("verify[%d] (%s) repair_risk %q — expected "+
				"low|medium|high", i, v.Name, v.RepairRisk)
		}
		for _, f := range v.RepairFlags {
			switch f {
			case "requires-reboot", "creates-snapshot",
				"changes-network", "changes-permissions":
			default:
				return fmt.Errorf("verify[%d] (%s) repair_flags entry %q — "+
					"expected requires-reboot|creates-snapshot|"+
					"changes-network|changes-permissions", i, v.Name, f)
			}
		}
		if v.RepairRollback != "" && !hasRepair {
			return fmt.Errorf("verify[%d] (%s) repair_rollback without a "+
				"repair action", i, v.Name)
		}
		for _, dep := range v.RepairPost {
			if !seenChk[dep] {
				return fmt.Errorf("verify[%d] (%s) post_repair_checks %q — "+
					"must name an earlier check", i, v.Name, dep)
			}
		}
		// Deps must name an EARLIER check — that makes the profile
		// order already topological, so verify() can walk it linearly
		// and cycles are impossible by construction.
		for _, dep := range v.Needs {
			if !seenChk[dep] {
				return fmt.Errorf("verify[%d] (%s) needs %q — must name an earlier check",
					i, v.Name, dep)
			}
			if verifyPhaseLabel(v.Phase) != "post-reboot" && postRebootNames[dep] {
				return fmt.Errorf("verify[%d] (%s) install-phase check needs %q — a post-reboot check can't gate the install pass",
					i, v.Name, dep)
			}
		}
		seenChk[v.Name] = true
	}
	return nil
}

// inferProvider picks the install strategy for the OS when the
// profile does not pin one: the mainstream unattended-install paths
// first (edition-aware — only Fedora's Server ISO runs anaconda, the
// desktop spins are live images), then the catalog image_type —
// pre-imaged disks boot straight into a seeded system, everything
// else falls back to the "manual" error telling the user to pick a
// provider by hand.
func inferProvider(p *Profile) string {
	if provider, ok := gatedProvider(p); ok {
		return provider
	}
	if provider, ok := staticProviders[p.System.OS]; ok {
		return provider
	}
	if provider, ok := derivativeProviders[p.System.OS]; ok {
		return provider
	}
	// Pre-imaged disks only get nocloud when they actually boot
	// cloud-init: the *-cloud entries plus a small whitelist. Other
	// raw/qcow2 images (fedora-coreos Ignition, dietpi, openwrt,
	// appliances…) would silently produce an unreachable VM.
	os := p.System.OS
	if strings.HasSuffix(os, "-cloud") || os == "amazonlinux" || os == "cirros" {
		return "nocloud-image"
	}
	// Pre-imaged appliances: the download IS the installed system —
	// the run acquires, builds the conf and launches; it completes at
	// first boot, no installer to drive.
	switch catalogImageType(os) {
	case "raw", "qcow2", "ova", "vmdk":
		return "appliance-image"
	}
	// Everything else in the catalog is still useful: obtain the
	// image, build the conf and launch it for a visual install —
	// honest automation for calamares/live distros and self-booting
	// appliances alike. "manual" stays selectable for a hard stop.
	return "visual"
}

// derivativeProviders maps distros that ship a base family's installer
// unchanged to that family's provider — the same mechanism applies
// verbatim, only the branding differs. An entry is only safe when the
// distro literally runs the parent installer: calamares/own-installer
// derivatives must NOT inherit (a wrong preseed/kickstart is worse
// than an honest visual launch).
var derivativeProviders = map[string]string{
	// KDE neon is Ubuntu LTS + packages and still ships ubiquity —
	// the same installer the ubiquity-preseed provider drives.
	"kdeneon": "ubiquity-preseed",
	// LXLE respins Lubuntu 18.04 LTS — ubiquity era.
	"lxle": "ubiquity-preseed",
	// Ubuntu CE stays on the ubiquity-based 22.04 flavour stack.
	"ubuntuce": "ubiquity-preseed",
	// Funtoo is Gentoo by another name — the install is the same
	// stage3 tarball + chroot workflow the gentoo provider drives.
	"funtoo": "gentoo-stage3",
	// XCP-ng documents anaconda answerfile installs (the XenServer
	// kickstart format) — same mechanism as the RHEL family.
	"xcp-ng": "anaconda-kickstart",
}

// staticProviders maps OSes whose install strategy is unconditional
// to their provider. Release/edition-dependent OSes live in
// gatedProvider below so the mapping stays visible at a glance.
var staticProviders = map[string]string{
	"ubuntu-server": "ubuntu-autoinstall",
	// Flavours on the shared flutter/subiquity installer take the
	// same autoinstall path; calamares flavours (kubuntu ≥24.04,
	// lubuntu, ubuntudde, unity) take casper-clone instead.
	"ubuntu":   "ubuntu-desktop-autoinstall",
	"edubuntu": "ubuntu-desktop-autoinstall",
	// Still on ubiquity — Cinnamon held back from the flutter
	// migration; mint, zorin, bodhi and the Ubuntu/Mint-derived
	// respins never shipped the new one.
	"linuxmint":      "ubiquity-preseed",
	"zorin":          "ubiquity-preseed",
	"bodhi":          "ubiquity-preseed",
	"ubuntucinnamon": "ubiquity-preseed",
	// mythbuntu is Ubuntu 16.04-era ubiquity — its live-CD-installer
	// service never completes headless (verified live: the systemd
	// job spins >1h waiting on a display ubiquity can't get on
	// serial). Clone the casper squashfs like the Calamares
	// flavours instead; the provider's firmware-aware bootloader
	// covers its BIOS-only media.
	"mythbuntu": "casper-clone",
	// Photon OS ships photon-os-installer, which reads a JSON
	// kickstart off the ks= kernel parameter — the same seed-boot
	// mechanism as anaconda's inst.ks=.
	"photonos": "photon-kickstart",
	// Solus only ships Calamares live media — clone the dracut
	// dmsquash-live rootfs exactly like the turnkey/casper lanes
	// instead of driving a GUI installer.
	"solus":    "solus-clone",
	"backbox":  "ubiquity-preseed",
	"hamonikr": "ubiquity-preseed",
	// Linux Lite 7.x ships Calamares on casper live media — the
	// automatic-ubiquity args are dead text there (the real lane
	// reached a getty and stalled). Same clone path lubuntu takes.
	"linuxlite": "casper-clone",
	// All ship a Debian-Installer ISO. OMV/Yunohost's own media
	// bakes their preseed in — ours installs the Debian base and
	// the appliance layer belongs to the provision stage.
	"kali":       "debian-preseed",
	"debian-edu": "debian-preseed",
	// Parrot's ISO is a Debian-live image with Calamares — no
	// unattended mode exists, so the provider clones the live
	// squashfs onto the target disk over serial instead.
	"parrotsec":      "parrot-live",
	"canaima":        "debian-preseed",
	"bosslinux":      "debian-preseed",
	"openmediavault": "debian-preseed",
	"yunohost":       "debian-preseed",
	// Calamares flavours on casper live media — no unattended mode, so
	// the provider clones the live squashfs over serial instead. The
	// same mechanism turnkey-clone/parrot-live proved on Debian-live.
	"lubuntu":        "casper-clone",
	"ubuntu-unity":   "casper-clone",
	"ubuntudde":      "casper-clone",
	"ubuntusway":     "casper-clone",
	"turnkey":        "turnkey-live",
	"turnkeylinux":   "turnkey-live",
	"windows":        "windows-autounattend",
	"windows-server": "windows-autounattend",
	// The Qubes installer is anaconda with documented kickstart
	// support.
	"qubes": "anaconda-kickstart",
	// The whole RHEL-family tree runs anaconda — kickstart is
	// distro-agnostic, only the ISO layout is shared. Ultramarine's
	// resolver prefers the -anaconda ISO variant over readymade.
	// Fedora Core 1-6 predates the family but runs the same
	// installer; Security Onion ships an Oracle-Linux anaconda.
	"alma":          "anaconda-kickstart",
	"centos":        "anaconda-kickstart",
	"centos-stream": "anaconda-kickstart",
	"rockylinux":    "anaconda-kickstart",
	"oraclelinux":   "anaconda-kickstart",
	"tencentos":     "anaconda-kickstart",
	"anolis":        "anaconda-kickstart",
	"eurolinux":     "anaconda-kickstart",
	"opencloudos":   "anaconda-kickstart",
	"openeuler":     "anaconda-kickstart",
	"springdale":    "anaconda-kickstart",
	"nethserver":    "anaconda-kickstart",
	"ovirt-node":    "anaconda-kickstart",
	"koozali":       "anaconda-kickstart",
	"ultramarine":   "ultramarine-live",
	"risios":        "ultramarine-live",
	"securityonion": "anaconda-kickstart",
	"freepbx":       "anaconda-kickstart",
	"elastix":       "anaconda-kickstart",
	"issabel":       "anaconda-kickstart",
	"fedoracore":    "anaconda-kickstart",
	// OpenStack-Cloud qcow2 — the only MicroOS variant with
	// cloud-init (NoCloud datasource included). The kvm-and-xen
	// combustion path was implemented but firstboot.target does
	// not fire on the current image (verified via fw_cfg and
	// config-drive boots: straight to login, no dev user).
	"opensuse-microos":           "nocloud-image",
	"proxmox-ve":                 "proxmox-autoinstall",
	"proxmox-backup-server":      "proxmox-autoinstall",
	"proxmox-mail-gateway":       "proxmox-autoinstall",
	"proxmox-datacenter-manager": "proxmox-autoinstall",
	"openbsd":                    "openbsd-autoinstall",
	// HardenedBSD's bsdinstall scriptedpart segfaults and its
	// bsddialog menus eat serial arrow keys — the loader's single-user
	// entry gives a root shell where gpart/tar do the install.
	"freebsd":     "freebsd-shell",
	"hardenedbsd": "hardenedbsd-shell",
	"void":        "void-xbps",
	"gentoo":      "gentoo-stage3",
	"flatcar":     "flatcar-ignition",
	// qcow2 + ignition via -fw_cfg — no install boot at all.
	// (fedoracore is legacy Fedora Core 1-6 — anaconda, handled
	// with the RHEL family above.)
	"fedora-coreos": "coreos-ignition",
	// Elemental install ISO — config_url datasource carries a cloud
	// config with install.auto; the agent AutoInstalls unattended.
	"kairos": "kairos-configurl",
	// Same elemental datasource chain — mode=install writes only the
	// hypervisor (no VIP/cluster), root gets the run key.
	"harvester": "harvester-configurl",
	// Live root shell — serial-driven nixos-install.
	"nixos": "nixos-serial",
	// No answer file exists — serial-driven pacstrap instead.
	// Parabola's ISO is an archiso twin whose pacstrap pulls its
	// own libre repos.
	"archlinux": "arch-pacstrap",
	"parabola":  "arch-pacstrap",
	// Root shell on the install media + installpkg — serial.
	"slackware": "slackware-live",
	// basestrap is pacstrap's artix twin — serial.
	"artixlinux":      "artix-basestrap",
	"calculate-linux": "calculate-clinstall",
	// Same class as NixOS: declarative `guix system init` driven
	// over the serial root shell — kernel/initrd live under
	// /gnu/store paths parsed out of the ISO's grub.cfg.
	"guix": "guix-serial",
	// Serial sysinst on the boot-com companion ISO → shell →
	// manual set extraction (the documented headless path).
	"netbsd": "netbsd-sets",
	// `install image` is a fixed question sequence — the live
	// config (dhcp+ssh+key) is copied into the installed image.
	"vyos": "vyos-live",
	// Raw image, already-installed — serial console gives a root
	// shell; first-boot config (dropbear+dhcp) is driven there.
	"openwrt": "openwrt-serial",
	// recoveryOS has no serial console — the HMP monitor drives the
	// OpenCore picker, recovery Terminal (eraseDisk+startosinstall),
	// the install reboots and a second recovery pass that writes the
	// user/SSH/.AppleSetupDone payload before first boot.
	"macos": "macos-recovery",
	// Pre-imaged SSH-ready golden qcow2 (cocoon-macos) — no install at
	// all; a password bootstrap bridges the run key, then the normal
	// provision/verify/seal pipeline runs.
	"macos-golden": "macos-golden",
	// CHR ships serial console — the first-login dialog is fixed;
	// ssh key + dhcp + identity land via a fetched .rsc.
	"mikrotik-chr": "routeros-chr",
	// ----------------------------------------------------------------
	// live-clone: Linux live media whose installer (calamares/miso/
	// alterator/own) has no unattended mode — the live rootfs IS the
	// installed system, so the provider clones it onto the target
	// disk over serial. NOT mapped: non-Linux systems (haiku,
	// kolibrios, reactos, redoxos, openindiana, ghostbsd, furybsd,
	// android/lineageos/remixos — no POSIX userspace for wait-ssh),
	// amnesic-by-design tails, frugal tinycore, ostree media
	// (endless, bazzite, fedora atomic spins — a cloned rootfs
	// cannot boot the rpm-ostree chain), appliance daphile,
	// meta-distro t2sde and the supergrub2 rescue tool — those stay
	// visual as an honest gap, documented in docs/provisioning.md.
	// archiso-family (merged-root clone via autologin shell):
	"manjaro":        "live-clone",
	"garuda":         "live-clone",
	"cachyos":        "live-clone",
	"archman":        "live-clone",
	"arch-linux-gui": "live-clone",
	"antergos":       "live-clone",
	"biglinux":       "live-clone",
	"eznixos":        "live-clone",
	"nemesis":        "live-clone",
	"nyarch":         "live-clone",
	"hefftorlinux":   "live-clone",
	"justbrowsing":   "live-clone",
	// debian-live family (boot=live + init=/bin/sh):
	"deepin":       "live-clone",
	"openkylin":    "live-clone",
	"pardus":       "live-clone",
	"pureos":       "live-clone",
	"siduction":    "live-clone",
	"solydxk":      "live-clone",
	"sparkylinux":  "live-clone",
	"spirallinux":  "live-clone",
	"syslinuxos":   "live-clone",
	"emmabuntus":   "live-clone",
	"lliurex":      "live-clone",
	"loc-os":       "live-clone",
	"lmde":         "live-clone",
	"minios":       "live-clone",
	"q4os":         "live-clone",
	"predator-os":  "live-clone",
	"peppermint":   "live-clone",
	"peppermintos": "live-clone",
	"lernstick":    "live-clone",
	"grml":         "live-clone",
	"finnix":       "live-clone",
	"abora":        "live-clone",
	"robolinux":    "live-clone",
	// dracut/dmsquash family (init=/bin/sh into the live rootfs):
	"nobara":       "live-clone",
	"openmandriva": "live-clone",
	"rosa":         "live-clone",
	"rosalinux":    "live-clone",
	"pclinuxos":    "live-clone",
	"mageia":       "live-clone",
	"fuduntu":      "live-clone",
	// openSUSE-kiwi live family:
	"geckolinux": "live-clone",
	"kamarada":   "live-clone",
	"regataos":   "live-clone",
	"vicibox":    "live-clone",
	"grommunio":  "live-clone",
	// antiX/modular slackware + misc linux lives:
	"antix":        "live-clone",
	"mxlinux":      "live-clone",
	"slackel":      "live-clone",
	"slax":         "live-clone",
	"porteus":      "live-clone",
	"adelie":       "live-clone",
	"chimeralinux": "live-clone",
	"mocaccinoos":  "live-clone",
	"pentoo":       "live-clone",
	"altlinux":     "live-clone",
	"pisilinux":    "live-clone",
	"clearndr":     "live-clone",
	"armbian":      "live-clone",
	// historic ubuntu/debian respins — same clone contract, kept
	// because an archived ISO can still provision.
	"gnulinex":      "live-clone",
	"guadalinex":    "live-clone",
	"guadalinexedu": "live-clone",
	"hannahmontana": "live-clone",
	"kurumin":       "live-clone",
	"molinux":       "live-clone",
	"minino":        "live-clone",
	"nova":          "live-clone",
	"cuerdos":       "live-clone",
	// casper-clone: Ubuntu casper live media (same contract as
	// lubuntu/ubuntu-unity — the clone path already proven there).
	"popos":       "casper-clone",
	"rhino-linux": "casper-clone",
	"rescuezilla": "casper-clone",
	"galliumos":   "casper-clone",
	"gecos":       "casper-clone",
	"pinguy":      "casper-clone",
	"caelinux":    "casper-clone",
	"caine":       "casper-clone",
}

// gatedProvider resolves providers for OSes whose strategy depends
// on the release or edition; ok=false falls through to the static
// map and the pre-imaged/visual fallbacks.
func gatedProvider(p *Profile) (provider string, ok bool) {
	if provider, hit := ubuntuFlavourProvider(p.System.OS, p.System.Release); hit {
		return provider, true
	}
	switch p.System.OS {
	case "debian":
		// Only the installer ISOs run d-i; the DE editions are
		// calamares live images — clone the live rootfs instead.
		switch p.System.Edition {
		case "", "netinst", "standard":
			return "debian-preseed", true
		default:
			return "live-clone", true
		}
	case "devuan":
		// Only the netinstall ISO runs d-i; the desktop-live the
		// catalog defaults to is refractainstaller on a live rootfs.
		if p.System.Edition == "netinst" {
			return "debian-preseed", true
		}
		return "live-clone", true
	case "trisquel":
		// Only the netinst ISO runs d-i; the DE editions are live.
		if p.System.Edition == "netinst" {
			return "debian-preseed", true
		}
		return "live-clone", true
	case "fedora":
		// Spins/Workstation resolve to live media — only installer
		// ISOs run anaconda unattended: the Server DVD or the
		// Everything netinst. The atomic spins (Silverblue/Kinoite/
		// *-Atomic) are ostree images — cloning their live rootfs
		// yields a system with no working rpm-ostree boot chain.
		switch p.System.Edition {
		case "Server", "Everything":
			return "anaconda-kickstart", true
		case "Silverblue", "Kinoite", "Onyx", "Sericea", "COSMIC-Atomic",
			"Budgie-Atomic", "Sway-Atomic", "KDE_Mobile":
			return "visual", true
		default:
			return "live-clone", true
		}
	case "mageia":
		// Only the classic DVD runs drakx auto_inst; the Live media
		// is a dracut live rootfs the clone lane handles.
		if p.System.Edition == "DVD" {
			return "mageia-autoinst", true
		}
		return "live-clone", true
	case "gentoo":
		// The livegui DVD is a full live rootfs — clone it; minimal/""
		// fall through to the static gentoo-stage3 mapping.
		if p.System.Edition == "livegui" {
			return "live-clone", true
		}
	case "voyager":
		// The Debian edition is a debian-live medium; the LTS tracks
		// Xubuntu's casper layout.
		if p.System.Edition == "debian" {
			return "live-clone", true
		}
		return "casper-clone", true
	case "altlinux":
		// ALT's server ISO is an alterator installer-only image —
		// no live rootfs to clone. Workstation/simply/kworkstation/
		// education ship live media.
		if p.System.Edition == "server" {
			return "visual", true
		}
	case "rosa":
		// ROSA server is an anaconda installer; the desktop editions
		// are dracut live media.
		if p.System.Edition == "server" {
			return "anaconda-kickstart", true
		}
	case "opensuse", "opensuse-slowroll":
		// MicroOS needs combustion, a different mechanism.
		if p.System.Release != "microos" {
			return "opensuse-autoyast", true
		}
	case "alpine":
		// The unattended ssh_key URL param needs mkinitfs ≥ ~3.19.
		if alpineReleaseOK(p.System.Release) {
			return "alpine-unattended", true
		}
	case "turnkey", "turnkeylinux":
		// ≤18.x ships di-live — debconf-driven, no unattended mode —
		// so the provider clones the live squashfs like parrot-live.
		// 19+ has tkl-installer --unattended → static turnkey-live.
		// Unknown tags ("latest", "") count as current → 19 path.
		if !releaseAtLeast(p.System.Release, 19, 0) {
			return "turnkey-clone", true
		}
	case "freepbx":
		// PBX17 moved to Sangoma's Debian (SNGDEB) media — d-i takes
		// our preseed; 15/16 are still CentOS anaconda.
		if p.System.Release == "17" {
			return "debian-preseed", true
		}
	case "elastix":
		// Elastix's current download IS debian-amd64-netinst renamed —
		// anaconda can never run on it; the elastix stack itself is a
		// post-install package layer.
		return "debian-preseed", true
	}
	return "", false
}

// ubuntuFlavourProvider resolves the *buntu desktop flavours, whose
// installer changed mid-stream between ubiquity, Calamares and the
// flutter/subiquity autoinstaller.
func ubuntuFlavourProvider(os, release string) (provider string, ok bool) {
	switch os {
	case "ubuntu-budgie", "xubuntu", "ubuntu-mate", "ubuntukylin":
		// These flavours switched installer mid-stream: ubiquity up to
		// 23.04, the flutter/subiquity installer from 23.10.
		if releaseAtLeast(release, 23, 10) {
			return "ubuntu-desktop-autoinstall", true
		}
		return "ubiquity-preseed", true
	case "ubuntustudio":
		// Studio ran Calamares (KDE era, 20.10–23.04) between the
		// Xfce-era Ubiquity and the flutter installer — that window
		// is not automatable.
		if releaseAtLeast(release, 23, 10) {
			return "ubuntu-desktop-autoinstall", true
		}
		if releaseAtLeast(release, 20, 10) {
			// Calamares window — casper live media, clone the squashfs.
			return "casper-clone", true
		}
		return "ubiquity-preseed", true
	case "kubuntu":
		// Ubiquity through 23.10, Calamares from 24.04 — never the
		// flutter installer.
		if releaseAtLeast(release, 24, 4) {
			return "casper-clone", true
		}
		return "ubiquity-preseed", true
	}
	return "", false
}

// alpineReleaseOK gates the unattended provider to the verified
// range. Lower bound: mkinitfs ≥ v3.19 for the apkovl flow. Upper
// bound: v3.23+ BREAKS inside setup-alpine — apk trigger scripts
// die with "fchdir: Not a directory"/error 127 on real KVM runs
// (v3.22 installs cleanly end-to-end, v3.23 and v3.24 both rc=1).
// Until upstream is re-verified, newer releases fall back to visual
// rather than burn a download on a guaranteed failure.
func alpineReleaseOK(release string) bool {
	r := strings.TrimPrefix(release, "v")
	parts := strings.SplitN(r, ".", 3)
	if len(parts) < 2 {
		return release == "" || release == "latest"
	}
	minor, err := strconv.Atoi(parts[1])
	return parts[0] == "3" && err == nil && minor >= 19 && minor <= 22
}

// releaseAtLeast parses the leading "N.N[.P]" of a release tag and
// reports whether it is ≥ major.minor — used to gate flavours that
// swapped installers mid-history. Unknown tags ("latest", "") count
// as current, i.e. the newest installer.
func releaseAtLeast(release string, major, minor int) bool {
	parts := strings.SplitN(release, ".", 3)
	if len(parts) < 2 {
		return true
	}
	a, errA := strconv.Atoi(parts[0])
	b, errB := strconv.Atoi(parts[1])
	if errA != nil || errB != nil {
		return true
	}
	return a > major || (a == major && b >= minor)
}

// catalogImageType resolves the entry's declared image_type from the
// shipped catalog — DataFile walks dev-tree and packaged layouts.
func catalogImageType(osName string) string {
	type entry struct {
		OS        string `json:"os"`
		ImageType string `json:"image_type"`
	}
	var cat struct {
		Entries []entry `json:"entries"`
	}
	b, err := os.ReadFile(dataFile("catalog", "data", "catalog.json"))
	if err != nil {
		return ""
	}
	if jsonUnmarshal(b, &cat) != nil {
		return ""
	}
	for _, e := range cat.Entries {
		if e.OS == osName {
			return e.ImageType
		}
	}
	return ""
}

// safeHostname mirrors quickget-vm's hostname scrubbing: hostnames
// must be DNS-safe or cloud-init/subiquity reject them.
func safeHostname(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == '_', r == ' ', r == '.':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// safeUsername keeps the POSIX login-name subset [a-z_][a-z0-9_-]{0,31}
// — the only charset that is simultaneously safe unquoted in shell
// words, Nix identifiers, sudoers filenames and JSON strings. A digit
// first char gets an "u" prefix; separators map to '-' like
// safeHostname; anything else is dropped. Empty collapses to "user".
func safeUsername(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '.':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "user"
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "u" + out
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

// safeAlnum keeps only [A-Za-z0-9] — for values like machine.ram
// ("4G") that land inside quickemu's key="value" conf lines where a
// quote, backslash or newline would corrupt the file.
func safeAlnum(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if out := b.String(); len(out) > 32 {
		return out[:32]
	} else {
		return out
	}
}

// safeZone keeps the zoneinfo charset [A-Za-z0-9_+./-] — "UTC",
// "Europe/Madrid", "Etc/GMT+3" all survive; shell/YAML metachars die.
func safeZone(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '+' ||
			r == '.' || r == '/' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// safeKeymap keeps [a-z0-9_-] — console keymaps are lowercase
// ("us", "es", "de-latin1-nodeadkeys").
func safeKeymap(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// safeLocale keeps [A-Za-z0-9_.@-] — covers "en_US.UTF-8", "C",
// "POSIX" and modifiers like "ca_ES.UTF-8@valencia" while stripping
// quotes/newlines that would break YAML/Nix/shell contexts.
func safeLocale(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '.' ||
			r == '@' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sshKeyShapeRe is the only authorized_keys form quickprovision
// emits: "<type> <base64> [comment]" — no leading options, no
// whitespace tricks, single line. The comment charset excludes every
// shell/perl/XML metachar (quotes, $, `, \, ;, &, <>) because renderers
// re-interpolate the key into double-quoted shell, perl single-quoted
// and XML contexts — "user@host" and "deploy key (prod)" pass, a
// quote or $ in the comment drops the whole line.
var sshKeyShapeRe = regexp.MustCompile(
	`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp256|ecdsa-sha2-nistp384|` +
		`ecdsa-sha2-nistp521|sk-ssh-ed25519@openssh.com|` +
		`sk-ecdsa-sha2-nistp256@openssh.com) [A-Za-z0-9+/=]+` +
		`( [A-Za-z0-9 ._@:+/()=-]+)?$`)

// cleanSSHKeys drops any authorized_keys line that isn't the strict
// key shape — option prefixes (command=, environment=, from=) and
// embedded newlines are rejected outright (QP-SEC-004).
func cleanSSHKeys(keys []string) []string {
	out := keys[:0]
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if sshKeyShapeRe.MatchString(k) {
			out = append(out, k)
		}
	}
	return out
}

// expandVerifyPresets splices named check sets into p.Verify where
// type="preset" markers sit, and expands type="derive" archetype
// markers into their atomic stacks — the profile's own checks keep
// their position, generated entries land in dependency order (host
// probes first, SSH checks behind them; presence before runnable
// before lifecycle).
func expandVerifyPresets(p *Profile) {
	// Iterate to a fixpoint: a chain step may itself carry a marker
	// type (derive/preset/chain) — each pass expands every marker
	// still present, so nested stacks unfold one level per pass.
	// Markers that can't expand (unknown archetype/preset, empty
	// chain) stay put for the validator to name.
	for pass := 0; ; pass++ {
		var out []VerifyCheck
		spliced := false
		// Marker name → the checks it generated this pass. After a
		// marker splices away, dependents naming it in needs or
		// post_repair_checks are rewritten to wait on the whole
		// generated stack — that's what makes markers composable
		// (needs = ["docker"] on a derive means "the daemon stack
		// finished", not a dangling name).
		alias := map[string][]string{}
		for _, v := range p.Verify {
			var gen []VerifyCheck
			switch v.Type {
			case "preset":
				if v.Name == "basic" || v.Name == "full" || v.Name == "production" {
					gen = verifyPreset(v.Name, p)
				}
			case "derive":
				if deriveArchetype(v.Derive) {
					gen = deriveChecks(v)
				}
			case "chain":
				if len(v.Steps) > 0 {
					gen = chainChecks(v)
				}
			case "group":
				if len(v.Steps) > 0 {
					gen = groupChecks(v)
				}
			}
			if gen == nil {
				// Unexpandable marker stays put so validateProfile
				// can name it (bad preset/archetype, empty chain).
				out = append(out, v)
				continue
			}
			for _, g := range gen {
				alias[v.Name] = append(alias[v.Name], g.Name)
			}
			out = append(out, gen...)
			spliced = true
		}
		for i := range out {
			out[i].Needs = rewriteDepNames(out[i].Needs, alias)
			out[i].RepairPost = rewriteDepNames(out[i].RepairPost, alias)
		}
		p.Verify = out
		if !spliced {
			return
		}
	}
}

// rewriteDepNames swaps marker names in a dependency list for the
// checks those markers generated, deduping while preserving order.
func rewriteDepNames(deps []string, alias map[string][]string) []string {
	if len(deps) == 0 || len(alias) == 0 {
		return deps
	}
	var out []string
	seen := map[string]bool{}
	changed := false
	for _, d := range deps {
		names, ok := alias[d]
		if !ok {
			names = []string{d}
		} else {
			changed = true
		}
		for _, n := range names {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	if !changed {
		return deps
	}
	return out
}

// deriveArchetype reports whether name is a known check archetype.
func deriveArchetype(name string) bool {
	switch name {
	case "tool", "service", "daemon", "web-service", "mount":
		return true
	}
	return false
}

// chainChecks expands one `type="chain"` marker: every step becomes
// <name>-<step.name> (unnamed steps get step-N), needs-chained to the
// previous step — a failed setup step blocks the rest of the scenario
// instead of reporting phantom failures downstream. The marker's
// needs seed the first step; severity/platforms/timeout/capability
// propagate to steps that leave them unset. Steps are full checks —
// they may themselves be markers (unfolded by the fixpoint pass).
func chainChecks(v VerifyCheck) []VerifyCheck {
	steps := stepChecks(v)
	// Needs-chain each step to its predecessor — a failed setup step
	// blocks the rest of the scenario instead of reporting phantom
	// failures downstream. The marker's needs seed the first step.
	prev := ""
	for i := range steps {
		if prev != "" {
			steps[i].Needs = append([]string{prev}, steps[i].Needs...)
		} else {
			steps[i].Needs = append(append([]string{}, v.Needs...),
				steps[i].Needs...)
		}
		prev = steps[i].Name
	}
	return steps
}

// groupChecks expands one `type="group"` marker: every step becomes
// <name>-<step.name> sharing the marker's needs — members are
// independent and may run concurrently, the group name exists only
// to prefix and to be depended on (dependents wait on every member,
// via the marker-alias rewrite). Propagation matches chainChecks.
func groupChecks(v VerifyCheck) []VerifyCheck {
	steps := stepChecks(v)
	for i := range steps {
		steps[i].Needs = append(append([]string{}, v.Needs...),
			steps[i].Needs...)
	}
	return steps
}

// stepChecks renames each marker step to <name>-<step> (unnamed steps
// get step-N) and propagates unset severity/platforms/timeout/
// capability from the marker. Needs wiring is the caller's job —
// chain links steps sequentially, group shares the marker's needs.
func stepChecks(v VerifyCheck) []VerifyCheck {
	out := make([]VerifyCheck, 0, len(v.Steps))
	for i, s := range v.Steps {
		if s.Name == "" {
			s.Name = fmt.Sprintf("step-%d", i+1)
		}
		s.Name = v.Name + "-" + s.Name
		if s.Severity == "" {
			s.Severity = v.Severity
		}
		if s.Platforms == nil {
			s.Platforms = v.Platforms
		}
		if s.TimeoutSec == 0 {
			s.TimeoutSec = v.TimeoutSec
		}
		if s.Capability == "" {
			s.Capability = v.Capability
		}
		out = append(out, s)
	}
	return out
}

// deriveChecks expands one `type="derive"` marker into the archetype's
// atomic check stack. The marker is the parameter block: Name is the
// tool/service the stack is about, Bin/Package/Service override the
// probed binary, installed package and unit name (default: Name), and
// the marker's Severity/Platforms/TimeoutSec propagate to the atoms.
//
//	[[verify]] name="docker" type="derive" derive="daemon"
//	  → docker-installed (binary, repair_packages=[docker])
//	  → docker-runnable   (docker version)
//	  → docker-running    (service active, repair: start it)
//	  → docker-enabled    (service enabled)
//	  → docker-no-restart-loop (NRestarts == 0)
func deriveChecks(v VerifyCheck) []VerifyCheck {
	bin := v.Bin
	if bin == "" {
		bin = v.Name
	}
	pkg := v.Package
	if pkg == "" {
		pkg = v.Name
	}
	svc := v.Service
	if svc == "" {
		svc = v.Name
	}
	base := VerifyCheck{
		Severity:   v.Severity,
		Platforms:  v.Platforms,
		TimeoutSec: v.TimeoutSec,
		Capability: v.Capability,
	}
	with := func(c VerifyCheck) VerifyCheck {
		if base.Severity != "" {
			c.Severity = base.Severity
		}
		if c.Platforms == nil {
			c.Platforms = base.Platforms
		}
		if c.TimeoutSec == 0 {
			c.TimeoutSec = base.TimeoutSec
		}
		if c.Capability == "" {
			c.Capability = base.Capability
		}
		return c
	}
	tool := []VerifyCheck{
		with(VerifyCheck{
			Name: v.Name + "-installed", Type: "binary", Bin: bin,
			Severity: "required", RepairPkgs: []string{pkg},
			Needs: v.Needs}),
		with(VerifyCheck{
			Name: v.Name + "-runnable", Type: "command",
			Run:   bin + " --version",
			Needs: append([]string{v.Name + "-installed"}, v.Needs...)}),
	}
	svcAtoms := []VerifyCheck{
		with(VerifyCheck{
			Name: v.Name + "-running", Type: "service",
			Service: svc, State: "active", Severity: "required",
			// Same start-daemon repair the catalogue services
			// carry — privileged, multi-init.
			Repair: "sudo -n systemctl start " + svc +
				" 2>/dev/null || sudo -n service " + svc +
				" start 2>/dev/null || sudo -n /etc/init.d/" + svc + " start",
			RepairAs:    "root",
			RepairLevel: "privileged-confirm", RepairRisk: "low",
			Needs: v.Needs}),
		with(VerifyCheck{
			Name: v.Name + "-enabled", Type: "service",
			Service: svc, State: "enabled", Severity: "warning",
			Needs: v.Needs}),
		with(VerifyCheck{
			Name: v.Name + "-no-restart-loop", Type: "command",
			Run:    "systemctl show " + svc + " -p NRestarts --value 2>/dev/null || echo 0",
			Expect: "0", Severity: "warning",
			Needs:     append([]string{v.Name + "-running"}, v.Needs...),
			Platforms: []string{"linux"}}),
	}
	switch v.Derive {
	case "tool":
		return tool
	case "service":
		return svcAtoms
	case "web-service":
		// The service stack plus the "actually serving" proof: a
		// local listener on the port and an HTTP response. port=
		// defaults to 80, url= overrides the probed endpoint.
		port := v.Port
		if port == 0 {
			port = 80
		}
		url := v.URL
		if url == "" {
			url = fmt.Sprintf("http://127.0.0.1:%d/", port)
		}
		return append(svcAtoms,
			with(VerifyCheck{
				Name: v.Name + "-listening", Type: "listener",
				Port: port, Severity: "required",
				Needs: append([]string{v.Name + "-running"}, v.Needs...)}),
			with(VerifyCheck{
				Name: v.Name + "-responds", Type: "http",
				URL: url, Severity: "required",
				Needs: append([]string{v.Name + "-listening"}, v.Needs...)}))
	case "mount":
		// mounted-at-path plus a writable probe — an fstab entry
		// that never mounted fails the first atom, not the second.
		return []VerifyCheck{
			with(VerifyCheck{
				Name: v.Name + "-mounted", Type: "mount",
				Path: v.Path, Severity: "required",
				Needs: v.Needs}),
			with(VerifyCheck{
				Name: v.Name + "-writable", Type: "command",
				Run: "touch " + v.Path + "/.quickprovision-wtest " +
					"&& rm " + v.Path + "/.quickprovision-wtest",
				Severity: "warning",
				Needs:    append([]string{v.Name + "-mounted"}, v.Needs...)}),
		}
	default: // daemon
		return append(tool, svcAtoms...)
	}
}

// verifyPreset returns the concrete check set for a preset name —
// "basic" is the catalogue's recommended minimum plus the host-side
// probes the graph hangs off; "full" adds the complete-profile extras.
// Platforms matter: unrestricted Linux-only commands (/etc/os-release,
// getent, systemctl…) would be guaranteed required failures on a macOS
// or Windows guest — restricted ones degrade to notApplicable, and the
// checks depending on them to blocked, neither of which fails the run.
func verifyPreset(name string, p *Profile) []VerifyCheck {
	linuxOnly := []string{"linux"}
	// POSIX-generic shell builtins/coreutils + manager-agnostic
	// probes — safe on any unix guest that speaks sh, BSDs and
	// illumos included. apt/ip/systemctl/proc-paths stay linuxOnly.
	posixish := []string{"linux", "macos", "freebsd", "openbsd",
		"netbsd", "dragonflybsd", "illumos"}
	// failed-services only repairs when the profile declares services
	// to restart — an empty repair must not carry repair_as.
	svcRepair := svcRestartCmd(p.Provision.Services)
	svcRepairAs := ""
	svcRepairLevel := ""
	svcRepairRisk := ""
	if svcRepair != "" {
		svcRepairAs = "root"
		svcRepairLevel = "privileged-confirm"
		svcRepairRisk = "low"
	}
	basic := []VerifyCheck{
		{Name: "vm-running", Type: "proc", Severity: "required"},
		{Name: "ssh-port-open", Type: "tcp", Severity: "required"},
		{Name: "ssh-alive", Type: "command", Run: "true",
			Severity: "required", Needs: []string{"ssh-port-open"},
			Platforms: posixish},
		{Name: "hostname", Type: "command", Run: "uname -n",
			Expect: p.Identity.Hostname, Needs: []string{"ssh-alive"},
			Platforms: posixish},
		{Name: "os-detected", Type: "file", Path: "/etc/os-release",
			Needs: []string{"ssh-alive"}, Platforms: linuxOnly},
		{Name: "architecture", Type: "command", Run: "uname -m",
			Needs: []string{"ssh-alive"}, Platforms: posixish},
		{Name: "network-interface-up", Type: "command",
			Run:    `ip -br link | awk '$2=="UP" && $1!="lo"' | grep -q . && echo up`,
			Expect: "up", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		{Name: "default-route", Type: "command",
			Run:    `ip route show default | grep -q '^default' && echo route`,
			Expect: "route", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		{Name: "network-dns", Type: "command",
			Run:    `getent hosts example.com | head -1`,
			Expect: "example.com", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		{Name: "clock-synchronized", Type: "command",
			Run:    `timedatectl show -p NTPSynchronized --value 2>/dev/null || echo no`,
			Expect: "yes", Severity: "warning", Retries: 5,
			TimeoutSec: 20, Needs: []string{"network-dns"},
			Platforms:   linuxOnly,
			Repair:      `sudo -n systemctl restart systemd-timesyncd 2>/dev/null || sudo -n systemctl restart chronyd 2>/dev/null || sudo -n service ntpd restart 2>/dev/null || true`,
			RepairAs:    "root",
			RepairLevel: "privileged-confirm", RepairRisk: "low"},
		{Name: "disk-space", Type: "metric", Metric: "disk-free-pct",
			Op: ">", Value: 5, Needs: []string{"ssh-alive"},
			Platforms:   posixish,
			Repair:      `apt-get clean 2>/dev/null || dnf clean all 2>/dev/null || pacman -Sc --noconfirm 2>/dev/null; journalctl --vacuum-size=64M 2>/dev/null || true`,
			RepairAs:    "root",
			RepairLevel: "privileged-confirm", RepairRisk: "medium"},
		{Name: "root-filesystem-writable", Type: "command",
			Run:    `touch /tmp/.wtest && rm /tmp/.wtest && echo writable`,
			Expect: "writable", Needs: []string{"ssh-alive"},
			Platforms: posixish},
		{Name: "failed-services", Type: "command",
			Run:      `systemctl --failed --no-legend 2>/dev/null | wc -l`,
			Expect:   "0",
			Severity: "warning", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly,
			// Only the profile's own services are restarted — blindly
			// restarting failed third-party units could mask real breakage.
			Repair:      svcRepair,
			RepairAs:    svcRepairAs,
			RepairLevel: svcRepairLevel, RepairRisk: svcRepairRisk},
		{Name: "machine-id", Type: "file", Path: "/etc/machine-id",
			Needs: []string{"ssh-alive"}, Platforms: linuxOnly,
			// Clone fix: regenerate machine-id AND ssh host keys —
			// an image cloned without scrub shares both.
			Repair:      `rm -f /etc/machine-id /var/lib/dbus/machine-id && systemd-machine-id-setup && rm -f /etc/ssh/ssh_host_*_key* && ssh-keygen -A`,
			RepairAs:    "root",
			RepairLevel: "privileged-confirm", RepairRisk: "high"},
		{Name: "guest-agent-alive", Type: "qmp", Severity: "warning",
			Repair:      `command -v qemu-ga >/dev/null 2>&1 || { apt-get install -y qemu-guest-agent 2>/dev/null || dnf install -y qemu-guest-agent 2>/dev/null || pacman -S --noconfirm qemu-guest-agent 2>/dev/null; }; systemctl start qemu-guest-agent 2>/dev/null || qemu-ga -d 2>/dev/null || true`,
			RepairAs:    "root",
			RepairLevel: "privileged-confirm", RepairRisk: "low"},
	}
	if name == "basic" {
		return basic
	}
	if name == "smoke" {
		return smokeChecks(p)
	}
	full := append(slices.Clone(basic),
		VerifyCheck{Name: "fqdn", Type: "command",
			Run:   "hostname -f 2>/dev/null || hostname",
			Needs: []string{"ssh-alive"}, Platforms: posixish},
		VerifyCheck{Name: "internet-reachable", Type: "http",
			URL:      "https://example.com",
			Severity: "warning", Needs: []string{"network-dns"},
			Platforms: posixish},
		VerifyCheck{Name: "package-repository", Type: "command",
			// Conditional echo — an unconditional `echo pm-found`
			// passed on guests with NO manager at all (vacuous).
			// pkg/pkgin/pkg_add cover FreeBSD/NetBSD/OpenBSD.
			Run:      `pm=""; for x in apt-get dnf zypper pacman apk brew pkg pkgin pkg_add; do if command -v $x >/dev/null 2>&1; then pm=$x; break; fi; done; [ -n "$pm" ] && echo pm-found`,
			Expect:   "pm-found",
			Severity: "warning", Needs: []string{"network-dns"},
			Platforms:   posixish,
			Repair:      `apt-get update -qq 2>/dev/null || dnf makecache -q 2>/dev/null || zypper -n refresh 2>/dev/null || pacman -Sy --noconfirm 2>/dev/null || pkg update 2>/dev/null || pkgin update 2>/dev/null || true`,
			RepairAs:    "root",
			RepairLevel: "safe-auto", RepairRisk: "low"},
		VerifyCheck{Name: "inode-space", Type: "metric",
			Metric: "inode-free-pct", Op: ">", Value: 10,
			Needs: []string{"ssh-alive"}, Platforms: posixish},
		// sysctl hw.ncpu/hw.physmem ARE the BSD paths inside these
		// metric probes — they were meant to cover BSD, the linuxOnly
		// gate was a misclassification.
		VerifyCheck{Name: "cpu-count", Type: "metric",
			Metric: "cpu-count", Op: ">=", Value: 1,
			Needs: []string{"ssh-alive"}, Platforms: posixish},
		VerifyCheck{Name: "memory-total", Type: "metric",
			Metric: "mem-total-mb", Op: ">", Value: 512,
			Severity: "warning", Needs: []string{"ssh-alive"},
			Platforms: posixish},
		VerifyCheck{Name: "virtio-drivers", Type: "command",
			Run:      `ls /sys/bus/virtio/drivers 2>/dev/null | grep -q . && echo virtio || echo none`,
			Expect:   "virtio",
			Severity: "warning", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		VerifyCheck{Name: "journal-errors", Type: "command",
			Run:      `journalctl -p err -b --no-pager 2>/dev/null | wc -l`,
			Severity: "info", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		VerifyCheck{Name: "kernel-errors", Type: "command",
			Run:      `dmesg -l err 2>/dev/null | wc -l`,
			Severity: "info", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		VerifyCheck{Name: "updates-pending", Type: "command",
			Run:      `apt list --upgradable 2>/dev/null | tail -n +2 | wc -l`,
			Severity: "info", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		VerifyCheck{Name: "reboot-required", Type: "command",
			Run:      `test ! -f /var/run/reboot-required && echo clean || echo required`,
			Expect:   "clean",
			Severity: "info", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		VerifyCheck{Name: "unexpected-listening-ports", Type: "command",
			Run:      `ss -tlnH 2>/dev/null | wc -l`,
			Severity: "info", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		VerifyCheck{Name: "firewall-enabled", Type: "command",
			Run:      `command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q 'Status: active' && echo ufw || { command -v firewall-cmd >/dev/null && firewall-cmd --state 2>/dev/null | grep -q running && echo firewalld || echo none; }`,
			Severity: "info", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly})
	if name == "full" {
		return full
	}
	prod := append(full, productionChecks(p)...)
	if name == "certify" {
		return append(prod, certifyChecks(p)...)
	}
	return prod
}

// smokeChecks is the seconds-fast "does this VM look usable" preset —
// process, monitor handshake, ssh reachability, identity, route and
// disk. Everything a hung installer or dead network fails immediately.
func smokeChecks(p *Profile) []VerifyCheck {
	posixish := []string{"linux", "macos", "freebsd", "openbsd",
		"netbsd", "dragonflybsd", "illumos"}
	linuxOnly := []string{"linux"}
	return []VerifyCheck{
		{Name: "vm-running", Type: "proc", Severity: "required"},
		{Name: "qmp-responsive", Type: "qmp-probe",
			Severity: "warning", Needs: []string{"vm-running"}},
		{Name: "ssh-port-open", Type: "tcp", Severity: "required"},
		{Name: "ssh-alive", Type: "command", Run: "true",
			Severity: "required", Needs: []string{"ssh-port-open"},
			Platforms: posixish},
		{Name: "hostname", Type: "command", Run: "uname -n",
			Expect: p.Identity.Hostname, Needs: []string{"ssh-alive"},
			Platforms: posixish},
		{Name: "os-detected", Type: "file", Path: "/etc/os-release",
			Needs: []string{"ssh-alive"}, Platforms: linuxOnly},
		{Name: "default-route", Type: "command",
			Run:    `ip route show default | grep -q '^default' && echo route`,
			Expect: "route", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		{Name: "disk-space", Type: "metric", Metric: "disk-free-pct",
			Op: ">", Value: 5, Needs: []string{"ssh-alive"},
			Platforms: posixish},
	}
}

// certifyChecks is the certify preset's persistence layer — every
// check declares phase="post-reboot", so the runner reboots the guest
// and re-verifies them after ssh returns. A machine that only passes
// install-phase checks hasn't proven its config survives a restart.
func certifyChecks(p *Profile) []VerifyCheck {
	posixish := []string{"linux", "macos", "freebsd", "openbsd",
		"netbsd", "dragonflybsd", "illumos"}
	linuxOnly := []string{"linux"}
	return []VerifyCheck{
		{Name: "hostname-persists", Type: "command", Run: "uname -n",
			Expect: p.Identity.Hostname, Phase: "post-reboot",
			Needs: []string{"ssh-alive"}, Platforms: posixish},
		{Name: "machine-id-persists", Type: "file",
			Path: "/etc/machine-id", Phase: "post-reboot",
			Needs: []string{"ssh-alive"}, Platforms: linuxOnly},
		// Independent proof the box really restarted — uptime must be
		// small when the post pass runs, not just "ssh answered again".
		{Name: "fresh-boot-proof", Type: "command",
			Run: `u=$(cut -d. -f1 /proc/uptime 2>/dev/null); ` +
				`test -n "$u" && test "$u" -lt 1800 && echo fresh`,
			Expect: "fresh", Phase: "post-reboot",
			Needs: []string{"ssh-alive"}, Platforms: linuxOnly},
	}
}

// svcRestartCmd builds a repair that restarts only the profile's
// declared services — empty when none are declared (the check then
// has no repair, correctly).
func svcRestartCmd(svcs []string) string {
	if len(svcs) == 0 {
		return ""
	}
	return "systemctl restart " + strings.Join(svcs, " ") +
		" 2>/dev/null || " + "for s in " + strings.Join(svcs, " ") +
		"; do service $s restart 2>/dev/null; done; true"
}

// diskGiB parses machine.disk_size ("32G", "64G") into GiB for the
// expected-disk-size threshold; unparseable → 0 (check skipped).
func diskGiB(p *Profile) int {
	ds := strings.TrimSuffix(strings.ToUpper(p.Machine.DiskSize), "G")
	ds = strings.TrimSuffix(ds, "T")
	if ds == "" {
		return 0
	}
	var n int
	if _, err := fmt.Sscanf(ds, "%d", &n); err != nil {
		return 0
	}
	return n
}

// productionChecks is the transversal depth layer on top of "full":
// it stops asking "is the tool there" and asks "is the box usable" —
// SSH semantics, identity, net paths, resources, service lifecycle
// and whether the provisioning the profile declared actually landed.
// Profile-derived checks (declared services, packages, files, the
// release/timezone/disk-size expectations) generate per profile, so
// the preset measures THIS machine, not a generic one.
func productionChecks(p *Profile) []VerifyCheck {
	linuxOnly := []string{"linux"}
	unixLike := []string{"linux", "macos"}
	posixish := []string{"linux", "macos", "freebsd", "openbsd",
		"netbsd", "dragonflybsd", "illumos"}
	out := []VerifyCheck{
		// Host-side: QMP answers the handshake even when the guest
		// agent is down — "QMP up, agent absent" reads distinct from
		// a dead monitor (guest-agent-alive can't tell them apart).
		{Name: "qmp-responsive", Type: "qmp-probe",
			Severity: "warning", Needs: []string{"vm-running"}},
		// SSH depth: alive proves a socket; these prove a usable login.
		{Name: "ssh-command", Type: "command",
			Run: "echo qp-ssh-exec-ok", Expect: "qp-ssh-exec-ok",
			Severity: "required", Needs: []string{"ssh-alive"},
			Platforms: posixish},
		{Name: "sudo-access", Type: "command",
			// Root login IS escalation; doas covers sudo-less BSDs —
			// sudo-only probing false-failed both.
			Run:      `([ "$(id -u)" = 0 ] || sudo -n true 2>/dev/null || doas -n true 2>/dev/null) && echo sudo-ok`,
			Expect:   "sudo-ok",
			Severity: "required", Needs: []string{"ssh-alive"},
			Platforms: posixish},
		{Name: "ssh-key-installed", Type: "command",
			Run:    `test -s "$HOME/.ssh/authorized_keys" && echo key`,
			Expect: "key", Severity: "required",
			Needs: []string{"ssh-alive"}, Platforms: posixish},
		{Name: "ssh-key-auth", Type: "command",
			Run:    `sudo -n sshd -T 2>/dev/null | awk '/^pubkeyauthentication/{print $2; exit}'`,
			Expect: "yes", Severity: "warning",
			Needs:     []string{"sudo-access"},
			Platforms: linuxOnly},
		{Name: "ssh-service-active", Type: "command",
			Run:    `systemctl is-active sshd 2>/dev/null || systemctl is-active ssh 2>/dev/null || echo inactive`,
			Expect: "active", Severity: "warning",
			Needs:     []string{"ssh-alive"},
			Platforms: linuxOnly},
		{Name: "ssh-host-keys-present", Type: "command",
			Run:    `ls /etc/ssh/ssh_host_*_key >/dev/null 2>&1 && echo keys`,
			Expect: "keys", Severity: "warning",
			Needs:     []string{"ssh-alive"},
			Platforms: linuxOnly},
		// Identity: the box claims to be the machine the profile asked for.
		{Name: "kernel-version", Type: "command",
			Run: "uname -r", Severity: "info",
			Needs: []string{"ssh-alive"}, Platforms: posixish},
		{Name: "locale", Type: "command",
			Run:      `locale 2>/dev/null | sed -n 's/^LANG=//p' | head -1`,
			Severity: "info", Needs: []string{"ssh-alive"},
			Platforms: posixish},
		// A cloned-but-unscrubbed image carries an all-zeros or
		// shared machine-id — distinct is only provable per-box, but
		// the degenerate value is provably broken.
		{Name: "machine-id-unique", Type: "command",
			Run:    `id=$(cat /etc/machine-id 2>/dev/null); case "$id" in *[!0]*) echo distinct;; *) echo zero-or-missing;; esac`,
			Expect: "distinct", Severity: "warning",
			Needs: []string{"ssh-alive"}, Platforms: linuxOnly,
			Repair:      `rm -f /etc/machine-id /var/lib/dbus/machine-id && systemd-machine-id-setup`,
			RepairAs:    "root",
			RepairLevel: "privileged-confirm", RepairRisk: "high"},
		{Name: "ssh-host-keys-distinct", Type: "command",
			Run:    `for f in /etc/ssh/ssh_host_*_key; do ssh-keygen -lf "$f"; done 2>/dev/null | awk '{print $2}' | sort | uniq -d | grep -q . && echo duplicate || echo distinct`,
			Expect: "distinct", Severity: "info",
			Needs: []string{"ssh-alive"}, Platforms: linuxOnly},
		{Name: "cloud-init-finished", Type: "command",
			Run:      `if command -v cloud-init >/dev/null 2>&1; then cloud-init status --wait 2>/dev/null | grep -q 'status: done'; fi`,
			Severity: "warning", Needs: []string{"ssh-alive"},
			Platforms: linuxOnly},
		// Network: route exists ≠ path works.
		{Name: "network-ipv4", Type: "command",
			Run:    `ip -4 addr show scope global | grep -q 'inet ' && echo ipv4`,
			Expect: "ipv4", Severity: "required",
			Needs:     []string{"network-interface-up"},
			Platforms: linuxOnly},
		{Name: "network-ipv6", Type: "command",
			Run:    `ip -6 addr show scope global | grep -q 'inet6 ' && echo ipv6`,
			Expect: "ipv6", Severity: "info",
			Needs:     []string{"network-interface-up"},
			Platforms: linuxOnly},
		{Name: "gateway-reachable", Type: "command",
			Run:    `G=$(ip route show default | awk '{print $3; exit}'); [ -n "$G" ] && ping -c1 -W2 "$G" >/dev/null 2>&1 && echo gw`,
			Expect: "gw", Severity: "warning",
			Needs:     []string{"default-route"},
			Platforms: linuxOnly},
		{Name: "https-connectivity", Type: "command",
			Run:    `curl -fsS -o /dev/null --max-time 10 https://example.com 2>/dev/null || wget -q -O /dev/null -T 10 https://example.com 2>/dev/null || fetch -qo /dev/null -T 10 https://example.com 2>/dev/null || ftp -V -o /dev/null https://example.com 2>/dev/null && echo tls`,
			Expect: "tls", Severity: "warning",
			Needs:     []string{"network-dns"},
			Platforms: posixish},
		{Name: "dns-reverse", Type: "command",
			Run:    `getent hosts "$(hostname -I 2>/dev/null | awk '{print $1}')" >/dev/null 2>&1 && echo reverse`,
			Expect: "reverse", Severity: "info",
			Needs:     []string{"network-dns"},
			Platforms: linuxOnly},
		// Resources: totals ≠ headroom.
		{Name: "root-expanded", Type: "command",
			Run:    `R=$(df --output=size -BG / 2>/dev/null | tail -1 | tr -dc '0-9'); D=$(lsblk -bnd -o SIZE /dev/vda 2>/dev/null | head -1); D=$(( ${D:-0} / 1073741824 )); echo "root=${R:-0}G disk=${D}G"; [ "${R:-0}" -ge 8 ] && [ "$D" -eq 0 -o "$R" -ge $(( D * 7 / 10 )) ]`,
			Expect: "root=", Severity: "warning",
			Needs:     []string{"ssh-alive"},
			Platforms: linuxOnly},
		// The mem-avail-mb metric probe carries the FreeBSD/macOS
		// sysctl/vm_stat fallbacks — the raw `free -m` this replaced
		// was misclassified unixLike (BSD/macOS ship no `free`).
		{Name: "memory-available", Type: "metric",
			Metric: "mem-avail-mb", Op: ">", Value: 256,
			Severity:  "warning",
			Needs:     []string{"ssh-alive"},
			Platforms: posixish},
		{Name: "swap-present", Type: "command",
			Run:    `swapon --show=NAME --noheadings 2>/dev/null | grep -q . && echo swap`,
			Expect: "swap", Severity: "info",
			Needs:     []string{"ssh-alive"},
			Platforms: linuxOnly},
		{Name: "no-oom-events", Type: "command",
			Run:    `dmesg 2>/dev/null | grep -ciE 'oom-kill|killed process'`,
			Expect: "0", Severity: "warning",
			Needs:     []string{"ssh-alive"},
			Platforms: linuxOnly},
		// Boot + service lifecycle.
		{Name: "boot-complete", Type: "command",
			Run:    `systemctl is-system-running 2>/dev/null | head -1`,
			Expect: "running", Severity: "warning",
			Needs:     []string{"ssh-alive"},
			Platforms: linuxOnly},
		// /proc is Linux-only — was misclassified unixLike (no /proc
		// on macOS/BSD; sysctl kern.boottime is the portable path but
		// the raw probe it isn't).
		{Name: "uptime-sane", Type: "command",
			Run: `cut -d. -f1 /proc/uptime`, Severity: "info",
			Needs: []string{"ssh-alive"}, Platforms: linuxOnly},
		// Package layer hygiene.
		{Name: "package-index-refresh", Type: "command",
			Run:    `if command -v apt-get >/dev/null; then sudo -n apt-get update -qq && echo refreshed; elif command -v dnf >/dev/null; then sudo -n dnf makecache -q && echo refreshed; elif command -v zypper >/dev/null; then sudo -n zypper -n refresh && echo refreshed; elif command -v pacman >/dev/null; then sudo -n pacman -Sy --noconfirm >/dev/null && echo refreshed; else echo no-pm; fi`,
			Expect: "refreshed", Severity: "warning",
			Needs:       []string{"sudo-access"},
			Platforms:   linuxOnly,
			Repair:      `apt-get update -qq 2>/dev/null || dnf makecache -q 2>/dev/null || zypper -n refresh 2>/dev/null || pacman -Sy --noconfirm 2>/dev/null || true`,
			RepairAs:    "root",
			RepairLevel: "safe-auto", RepairRisk: "low"},
		{Name: "security-updates-pending", Type: "command",
			Run:    `command -v apt >/dev/null 2>&1 && apt list --upgradable 2>/dev/null | grep -c security || echo 0`,
			Expect: "0", Severity: "warning",
			Needs:     []string{"package-index-refresh"},
			Platforms: linuxOnly},
		{Name: "sudoers-valid", Type: "command",
			Run:    `sudo -n visudo -c >/dev/null 2>&1 && echo valid`,
			Expect: "valid", Severity: "warning",
			Needs:     []string{"sudo-access"},
			Platforms: unixLike},
		{Name: "root-ssh-locked", Type: "command",
			Run:    `sudo -n sshd -T 2>/dev/null | awk '/^permitrootlogin/{print $2; exit}' | grep -qE '^(no|prohibit-password|forced-commands-only)$' && echo locked`,
			Expect: "locked", Severity: "info",
			Needs:     []string{"sudo-access"},
			Platforms: linuxOnly},
		// A sealed manifest from a completed run proves the install
		// actually finished — on first-run verify this is honestly
		// "not yet sealed" (info never fails the run).
		{Name: "installation-manifest-valid", Type: "manifest",
			Severity: "info"},
		// The post-install review point — group/kernel/service changes
		// only prove out across a fresh boot; a machine is not ready
		// until re-verified after reboot.
		{Name: "post-reboot-verify", Type: "manual",
			Run:      "Reboot the guest and re-run reconfigure — group, kernel and boot-service changes only prove out across a fresh boot",
			Severity: "info"},
	}
	// Profile-derived expectations — only emitted when the profile
	// actually declares the value.
	if p.System.Release != "" {
		out = append(out, VerifyCheck{
			Name: "os-version", Type: "command",
			Run:    `. /etc/os-release 2>/dev/null; echo "${VERSION_ID:-unknown}"`,
			Expect: p.System.Release, Severity: "warning",
			Needs:     []string{"ssh-alive"},
			Platforms: linuxOnly})
	}
	if p.Locale.Timezone != "" {
		out = append(out, VerifyCheck{
			Name: "timezone", Type: "command",
			Run:    `timedatectl show -p Timezone --value 2>/dev/null || cat /etc/timezone 2>/dev/null || echo unknown`,
			Expect: p.Locale.Timezone, Severity: "warning",
			Needs:     []string{"ssh-alive"},
			Platforms: linuxOnly})
	}
	if g := diskGiB(p); g > 0 {
		out = append(out, VerifyCheck{
			Name: "expected-disk-size", Type: "command",
			Run:    fmt.Sprintf(`T=$(lsblk -bnd -o SIZE /dev/vda 2>/dev/null | head -1); T=$(( ${T:-0} / 1073741824 )); echo "${T}GiB"; [ "$T" -ge %d ]`, g-2),
			Expect: "GiB", Severity: "warning",
			Needs:     []string{"ssh-alive"},
			Platforms: linuxOnly})
	}
	// The declared seal snapshot actually exists in the disk image —
	// the rollback point the profile promised. First-run verify sees
	// it absent (seal runs later); reconfigure proves it landed.
	if p.Finalize.Snapshot != "" {
		out = append(out, VerifyCheck{
			Name: "snapshot-present", Type: "snapshot",
			Expect: p.Finalize.Snapshot, Severity: "info"})
	}
	// Declared services prove ENABLED + not flapping, not just "not failed".
	for _, svc := range p.Provision.Services {
		out = append(out,
			VerifyCheck{
				Name: svc + "-enabled", Type: "service",
				Service: svc, State: "enabled", Severity: "warning",
				Needs:     []string{"ssh-alive"},
				Platforms: linuxOnly},
			VerifyCheck{
				Name: svc + "-no-restart-loop", Type: "command",
				Run:    fmt.Sprintf(`systemctl show %s -p NRestarts --value 2>/dev/null || echo 0`, svc),
				Expect: "0", Severity: "warning",
				Needs:     []string{"ssh-alive"},
				Platforms: linuxOnly})
	}
	// Declared packages actually landed — query every manager shape.
	if len(p.Provision.Packages) > 0 {
		out = append(out, VerifyCheck{
			Name: "requested-packages-installed", Type: "command",
			Run: fmt.Sprintf(`miss=""; for pkg in %s; do (dpkg -s "$pkg" || rpm -q "$pkg" || pacman -Q "$pkg" || apk info -e "$pkg") >/dev/null 2>&1 || miss="$miss $pkg"; done; echo "missing:$miss"; [ -z "$miss" ]`,
				strings.Join(p.Provision.Packages, " ")),
			Expect: "missing:", Severity: "warning",
			Needs:      []string{"ssh-alive"},
			Platforms:  linuxOnly,
			RepairPkgs: p.Provision.Packages})
	}
	// Declared files landed at their destinations.
	for i, f := range p.Provision.Files {
		name := fmt.Sprintf("provisioned-file-%d", i)
		if b := filepath.Base(f.Destination); b != "" && b != "/" {
			name = "provisioned-" + b
		}
		out = append(out, VerifyCheck{
			Name: name, Type: "file", Path: f.Destination,
			Severity: "warning", Needs: []string{"ssh-alive"},
			Platforms: posixish})
	}
	return out
}
