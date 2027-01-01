// profile.go: MachineProfile — the declarative input a run resolves
// against the catalog. TOML, matching the .conf → TOML migration; the
// cloud-init user-data it produces is YAML but that is output, not
// input.
package main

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
		// WindowsEval is runtime-only (toml:"-"): windowsAutounattend.
		// prepare stamps it when the downloaded ISO is Enterprise-eval
		// media (quickget's static fallback lands there when the
		// Sentinel-gated connector API blocks the retail flow). Eval
		// media is single-edition and pre-licensed — an explicit Pro
		// KMS key mismatches the image and aborts setup, so the
		// unattend omits product keys entirely on eval media, the
		// same philosophy the server evals already use.
		WindowsEval bool `toml:"-"`
	} `toml:"system"`
	Machine struct {
		CPUs     int    `toml:"cpus"`
		RAM      string `toml:"ram"`
		DiskSize string `toml:"disk_size"`
		SSHPort  int    `toml:"ssh_port"`
		Boot     string `toml:"boot"` // efi|legacy|secure — empty keeps the conf default
		// SecureBoot maps to conf secureboot="on" — OVMF with enrolled
		// MS keys; the guest's signed shim/grub chain must boot under
		// real Secure Boot (sb-state evidence, not a tolerance).
		SecureBoot bool `toml:"secureboot"`
		// Devices declares passthrough hardware the host attaches —
		// usb|gpu|tpm|sriov — which then MUST materialise inside the
		// guest: each declared kind becomes a hard envCheck
		// (declared-but-absent fails, nothing skips honestly).
		Devices []string `toml:"devices"`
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
		// Benchmark opts into the perf battery (bench-cpu/mem/
		// disk/net) — measurement probes judged against
		// degradation floors whose numbers ride
		// guest-evidence.json `out`.
		Benchmark bool `toml:"benchmark"`
		// SoakMinutes extends validation past the point-in-time
		// battery: a light health sampler (load/mem/zombies/
		// services/dmesg) re-runs every 30s until the duration
		// ends and guest-evidence.json `soak` records samples,
		// failures and memory drift. 0 = off.
		SoakMinutes int `toml:"soak_minutes"`
		// BootTrials reboots the guest N times after the battery
		// and re-checks steady state each boot — the empirical
		// detector for boot races a single pass can't see.
		// Capped at 5; 0 = off.
		BootTrials int `toml:"boot_trials"`
		// VisualCheck screendumps the QEMU framebuffer at seal
		// and asserts pixels actually arrived — non-flat frame,
		// not pure black, text or a rich palette — landing the
		// frame itself as screen-final.ppm in the artifacts.
		// NOTE the frame is the guest's literal screen: anything
		// visible on it (secrets included) lands in artifacts.
		VisualCheck bool `toml:"visual_check"`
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
	// MatchExact pins the expectation to exact equality against the
	// trimmed output instead of the default substring semantics —
	// substring is right for noisy probe lines but wrong for identity
	// values: expect "void" substring-matches a guest still running
	// as "void-live" and the verification greenlights a wrong system.
	MatchExact bool `toml:"match_exact"`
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
