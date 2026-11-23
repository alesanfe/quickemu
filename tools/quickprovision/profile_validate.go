package main

import (
	"fmt"
	"regexp"
	"strings"
)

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
	// provision.services names land unquoted inside guest init
	// commands (rc.d file paths, PowerShell -Name 'x') — the safe
	// set is the intersection of systemd unit names, sysv scripts,
	// launchd labels and SMF instance names. ".." is refused even
	// though '.' is legal, so rc.d paths can't walk out of /etc/rc.d.
	svcNameRe := regexp.MustCompile(`^[A-Za-z0-9._@:/-]+$`)
	for i, s := range p.Provision.Services {
		if !svcNameRe.MatchString(s) || strings.Contains(s, "..") {
			return fmt.Errorf("provision.services[%d] %q is not a valid service name",
				i, s)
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
		if err := validateVerifyCheck(i, v, seenChk, postRebootNames); err != nil {
			return err
		}
	}
	return nil
}

// validateVerifyCheck validates one [[verify]] entry. seenChk and
// postRebootNames are shared across the pass: deps may only name an
// EARLIER check, which makes profile order topological — cycles are
// impossible by construction.
func validateVerifyCheck(i int, v VerifyCheck, seenChk, postRebootNames map[string]bool) error {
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
	if err := validateCheckType(i, v); err != nil {
		return err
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
	if err := validateCheckEnvelope(i, v); err != nil {
		return err
	}
	if err := validateCheckRepair(i, v); err != nil {
		return err
	}
	if err := validateCheckDeps(i, v, seenChk, postRebootNames); err != nil {
		return err
	}
	seenChk[v.Name] = true
	return nil
}

// validateCheckType gates the type-specific required fields.
func validateCheckType(i int, v VerifyCheck) error {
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
	return nil
}

// validateCheckEnvelope validates the scheduling/reporting fields every
// check shares (phase, severity, timeout, retries).
func validateCheckEnvelope(i int, v VerifyCheck) error {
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
	return nil
}

// validateCheckRepair validates the repair action fields and the
// metadata that only makes sense when an action exists.
func validateCheckRepair(i int, v VerifyCheck) error {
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
	return nil
}

// validateCheckDeps validates needs/post_repair_checks references.
func validateCheckDeps(i int, v VerifyCheck, seenChk, postRebootNames map[string]bool) error {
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
	return nil
}
