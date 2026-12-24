package main

// checkports.go — QE-265: broken port-forward diagnosis. Before this
// verb the failure modes were all silent or late: forwards configured
// on a network mode that never renders them (bridge/passt/none — the
// launcher's user-netdev path returns early), malformed tokens the
// parser drops, two VMs claiming the same host port (the second boot
// fails deep inside qemu with a multiplexing error), or a foreign
// host process squatting the port. One read-only verb reports every
// row with severity and remediation; rc 1 when errors exist.

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

type portFinding struct {
	Severity string `json:"severity"` // error | warn
	Kind     string `json:"kind"`     // inert-network | malformed | self-collision | cross-vm-collision | host-occupied
	Rule     string `json:"rule,omitempty"`
	Detail   string `json:"detail"`
	Remedy   string `json:"remedy"`
}

// netModeRendersForwards mirrors the launcher's planPorts gate:
// user-netdev forwards only exist for the default/restrict/slirp
// modes — everything else silently drops port_forwards. Pure.
func netModeRendersForwards(conf map[string]string) bool {
	net := conf["network"]
	if b := conf["bridge"]; b != "" {
		net = b
	}
	return net == "" || net == "restrict" || net == "slirp"
}

// diagnoseFwdConf classifies every conf-local problem. Pure for
// testing — collision and occupation checks inject their facts.
func diagnoseFwdConf(conf map[string]string, foreignBinds map[int]string) []portFinding {
	var out []portFinding
	raw := conf["port_forwards"]
	if raw == "" {
		return nil
	}
	if !netModeRendersForwards(conf) {
		mode := conf["network"]
		if b := conf["bridge"]; b != "" {
			mode = "bridge=" + b
		}
		out = append(out, portFinding{
			Severity: "error", Kind: "inert-network",
			Detail: fmt.Sprintf("port_forwards is set but network mode %q never renders hostfwd — the rules do nothing", mode),
			Remedy:   "remove port_forwards or switch to the default user network; bridged guests are reached directly by IP",
		})
	}
	var rules []qelib.FwdRule
	for _, tok := range strings.Fields(raw) {
		r, err := qelib.ParseFwdRule(tok)
		if err != nil {
			out = append(out, portFinding{
				Severity: "error", Kind: "malformed", Rule: tok,
				Detail: err.Error(),
				Remedy: "fix or remove the token — the launcher skips it with a warning",
			})
			continue
		}
		rules = append(rules, r)
	}
	// Self-collision inside this conf.
	for i := 0; i < len(rules); i++ {
		for j := i + 1; j < len(rules); j++ {
			if protoOverlap(rules[i], rules[j]) {
				out = append(out, portFinding{
					Severity: "error", Kind: "self-collision",
					Rule:   rules[j].String(),
					Detail: fmt.Sprintf("%s and %s both claim host port %d with overlapping protocols", rules[i], rules[j], rules[i].Host),
					Remedy: "remove one rule or move it to a different host port",
				})
			}
		}
	}
	// Foreign occupation: host port already bound by something that
	// is not this VM (the probe can never tell what — the detail says
	// "another process" honestly).
	for _, r := range rules {
		if owner, taken := foreignBinds[r.Host]; taken {
			out = append(out, portFinding{
				Severity: "error", Kind: "host-occupied", Rule: r.String(),
				Detail: fmt.Sprintf("host port %d is already bound — %s", r.Host, owner),
				Remedy: "free the port or pick another host port",
			})
		}
	}
	return out
}

// crossVMCollision compares this conf's rules against every other
// conf's — two stopped VMs may collide later when both boot. Pure.
func crossVMCollision(vmName string, rules []qelib.FwdRule, others map[string][]qelib.FwdRule) []portFinding {
	var out []portFinding
	names := make([]string, 0, len(others))
	for n := range others {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, other := range names {
		if other == vmName {
			continue
		}
		for _, r := range rules {
			for _, or := range others[other] {
				if protoOverlap(r, or) {
					out = append(out, portFinding{
						Severity: "warn", Kind: "cross-vm-collision", Rule: r.String(),
						Detail: fmt.Sprintf("host port %d also forwarded by %s (%s) — both VMs cannot run it at once", r.Host, other, or.String()),
						Remedy: "pick distinct host ports per VM",
					})
				}
			}
		}
	}
	return out
}

// probeHostBinds attempts a listen on every forwarded host port —
// the port is "occupied" when the bind fails. Ports this VM itself
// would bind are indistinguishable from foreign ones when the VM is
// running, so a running VM's forwards are not occupation findings.
func probeHostBinds(rules []qelib.FwdRule) map[int]string {
	out := map[int]string{}
	seen := map[int]bool{}
	for _, r := range rules {
		if seen[r.Host] {
			continue
		}
		seen[r.Host] = true
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", r.Host))
		if err != nil {
			out[r.Host] = "another process (or a running VM) holds the tcp bind"
			continue
		}
		ln.Close()
	}
	return out
}

// siblingFwdRules scans the other confs in the directory for their
// forwards — same discovery pattern as the VM list. Malformed sibling
// rules are ignored here (their own check-ports reports them).
func siblingFwdRules(selfConf string) map[string][]qelib.FwdRule {
	out := map[string][]qelib.FwdRule{}
	self := filepath.Base(selfConf)
	for _, pat := range []string{"*.conf", "*/*.conf"} {
		for _, f := range glob(pat) {
			if filepath.Base(f) == self {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			kv := map[string]string{}
			for _, l := range strings.Split(string(b), "\n") {
				if parts := strings.SplitN(l, "=", 2); len(parts) == 2 {
					kv[strings.TrimSpace(parts[0])] = strings.Trim(strings.TrimSpace(parts[1]), `"'`)
				}
			}
			if kv["port_forwards"] == "" {
				continue
			}
			if rs, err := qelib.ParseFwdList(kv["port_forwards"]); err == nil {
				name := strings.TrimSuffix(filepath.Base(f), ".conf")
				out[name] = rs
			}
		}
	}
	return out
}

func actCheckPorts() int {
	conf := confKV()
	vm := strings.TrimSuffix(filepath.Base(cli.vmConf), ".conf")
	rules, _ := fwdRows(conf) // malformed tokens are reported by diagnoseFwdConf itself

	st, _ := state()
	foreign := map[int]string{}
	if st != "running" && st != "paused" {
		// A running VM legitimately holds its own binds — probing
		// would report every healthy rule as occupied.
		foreign = probeHostBinds(rules)
	}
	findings := diagnoseFwdConf(conf, foreign)
	findings = append(findings, crossVMCollision(vm, rules, siblingFwdRules(cli.vmConf))...)

	rc := 0
	for _, f := range findings {
		if f.Severity == "error" {
			rc = 1
		}
	}
	if cli.outFmt == "json" {
		fs := make([]map[string]any, 0, len(findings))
		for _, f := range findings {
			fs = append(fs, map[string]any{
				"severity": f.Severity, "kind": f.Kind, "rule": f.Rule,
				"detail": f.Detail, "remedy": f.Remedy,
			})
		}
		emitOK("vm.check-ports", map[string]any{
			"conf": cli.vmConf, "findings": fs,
			"clean": rc == 0,
		})
		return rc
	}
	if len(findings) == 0 {
		fmt.Println(" - Port forwards healthy.")
		return 0
	}
	for _, f := range findings {
		fmt.Printf(" - %s [%s] %s — %s\n", strings.ToUpper(f.Severity), f.Kind, f.Detail, f.Remedy)
	}
	return rc
}
