package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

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
			Expect: p.Identity.Hostname, MatchExact: true, Needs: []string{"ssh-alive"},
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
			Expect: p.Identity.Hostname, MatchExact: true, Needs: []string{"ssh-alive"},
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
			Expect: p.Identity.Hostname, MatchExact: true, Phase: "post-reboot",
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
