package main

import (
	"fmt"
	"strconv"
	"strings"
)

// envfile_check.go: semantic validation — health/shares/nets/VM
// cross-checks and net-attach merge.

func (e *Env) checkHealth() envErrs {
	var errs envErrs
	for _, h := range e.Health {
		if h.VM == "" {
			errs = append(errs, envErr{h.line, 1, "healthcheck.vm is required"})
		} else if e.vm(h.VM) == nil {
			errs = append(errs, envErr{h.line, 1,
				fmt.Sprintf("healthcheck targets unknown vm %q", h.VM)})
		}
		switch h.Type {
		case "tcp", "ssh", "qga-ping":
		default:
			errs = append(errs, envErr{h.line, 1,
				fmt.Sprintf("healthcheck %q type %q must be tcp|ssh|qga-ping", h.VM, h.Type)})
		}
		if h.Retries < 0 {
			errs = append(errs, envErr{h.line, 1, "healthcheck retries must be >= 0"})
		}
	}
	return errs
}

func (e *Env) checkShares() envErrs {
	var errs envErrs
	shSeen := map[string]bool{}
	for _, s := range e.Shares {
		if s.Name == "" {
			errs = append(errs, envErr{s.line, 1, "share.name is required"})
			continue
		}
		if shSeen[s.Name] {
			errs = append(errs, envErr{s.line, 1, "duplicate share " + strconv.Quote(s.Name)})
		}
		shSeen[s.Name] = true
		if s.Path == "" {
			errs = append(errs, envErr{s.line, 1, "share " + strconv.Quote(s.Name) + ".path is required"})
		}
		if s.Mode != "ro" && s.Mode != "rw" {
			errs = append(errs, envErr{s.line, 1,
				fmt.Sprintf("share %q mode %q must be ro|rw", s.Name, s.Mode)})
		}
		if strings.ContainsAny(s.Path, " \t\n") {
			errs = append(errs, envErr{s.line, 1,
				fmt.Sprintf("share %q path contains whitespace (extra_args cannot carry it)", s.Name)})
		}
		for _, a := range s.Attach {
			if e.vm(a) == nil {
				errs = append(errs, envErr{s.line, 1,
					fmt.Sprintf("share %q attaches unknown vm %q", s.Name, a)})
			}
		}
	}
	return errs
}

func (e *Env) checkNets() envErrs {
	var errs envErrs
	netSeen := map[string]bool{}
	for _, n := range e.Nets {
		if n.Name == "" {
			errs = append(errs, envErr{n.line, 1, "net.name is required"})
			continue
		}
		if !nameRe.MatchString(n.Name) {
			errs = append(errs, envErr{n.line, 1,
				fmt.Sprintf("net.name %q must match %s", n.Name, nameRe)})
		}
		if netSeen[n.Name] {
			errs = append(errs, envErr{n.line, 1, "duplicate net " + strconv.Quote(n.Name)})
		}
		netSeen[n.Name] = true
		switch n.Kind {
		case "user", "socket", "mcast":
		default:
			errs = append(errs, envErr{n.line, 1,
				fmt.Sprintf("net %q kind %q must be user|socket|mcast", n.Name, n.Kind)})
		}
		errs = append(errs, e.checkNetAttach(n)...)
		errs = append(errs, e.checkNetForwards(n)...)
	}
	return errs
}

func (e *Env) checkVMs() envErrs {
	var errs envErrs
	seen := map[string]*VM{}
	for _, v := range e.VMs {
		if v.Name == "" {
			errs = append(errs, envErr{v.line, 1, "vm.name is required"})
			continue
		}
		if !nameRe.MatchString(v.Name) {
			errs = append(errs, envErr{v.line, 1,
				fmt.Sprintf("vm.name %q must match %s", v.Name, nameRe)})
		}
		if prev, dup := seen[v.Name]; dup {
			errs = append(errs, envErr{v.line, 1,
				fmt.Sprintf("duplicate vm %q (first defined at line %d)", v.Name, prev.line)})
		}
		seen[v.Name] = v
		// conf XOR inline spec
		errs = append(errs, checkVMSpec(v)...)
		errs = append(errs, e.checkVMRefs(v)...)
	}
	return errs
}

// checkVMSpec validates one VM's conf-XOR-inline-spec shape and
// scalar gates (os before release/edition, positive cpu).
func checkVMSpec(v *VM) envErrs {
	var errs envErrs
	hasSpec := v.OS != "" || v.Release != "" || v.Edition != "" ||
		v.RAM != "" || v.CPU != 0 || v.Profile != "" || v.DiskSize != ""
	if v.Conf != "" && hasSpec {
		errs = append(errs, envErr{v.line, 1,
			fmt.Sprintf("vm %q sets conf and an inline spec — pick one", v.Name)})
	}
	if v.Conf == "" && !hasSpec {
		errs = append(errs, envErr{v.line, 1,
			fmt.Sprintf("vm %q needs conf or an inline spec (os/release/...)", v.Name)})
	}
	if v.OS == "" && (v.Release != "" || v.Edition != "") {
		errs = append(errs, envErr{v.line, 1,
			fmt.Sprintf("vm %q sets release/edition without os", v.Name)})
	}
	if v.CPU < 0 {
		errs = append(errs, envErr{v.line, 1,
			fmt.Sprintf("vm %q cpu must be positive", v.Name)})
	}
	return errs
}

// checkVMRefs validates a VM's deps/nets references resolve.
func (e *Env) checkVMRefs(v *VM) envErrs {
	var errs envErrs
	for _, d := range v.Deps {
		if d == v.Name {
			errs = append(errs, envErr{v.line, 1,
				fmt.Sprintf("vm %q depends on itself", v.Name)})
		} else if e.vm(d) == nil {
			errs = append(errs, envErr{v.line, 1,
				fmt.Sprintf("vm %q depends on unknown vm %q", v.Name, d)})
		}
	}
	for _, n := range v.Nets {
		if e.net(n) == nil {
			errs = append(errs, envErr{v.line, 1,
				fmt.Sprintf("vm %q references unknown net %q", v.Name, n)})
		}
	}
	return errs
}

// checkNetAttach validates attach targets, socket arity, port and
// mcast address for one net.
func (e *Env) checkNetAttach(n *Net) envErrs {
	var errs envErrs
	for _, a := range n.Attach {
		if e.vm(a) == nil {
			errs = append(errs, envErr{n.line, 1,
				fmt.Sprintf("net %q attaches unknown vm %q", n.Name, a)})
		}
	}
	if n.Kind == "socket" && len(n.Attach) > 0 && len(n.Attach) < 2 {
		errs = append(errs, envErr{n.line, 1,
			fmt.Sprintf("net %q (socket) attaches %d vm — point-to-point needs 2 or more", n.Name, len(n.Attach))})
	}
	if n.Port != 0 && (n.Port < 1 || n.Port > 65535) {
		errs = append(errs, envErr{n.line, 1,
			fmt.Sprintf("net %q port %d outside 1-65535", n.Name, n.Port)})
	}
	if n.Mcast != "" {
		if _, _, err := parseMcast(n.Mcast); err != "" {
			errs = append(errs, envErr{n.line, 1, "net " + n.Name + " mcast: " + err})
		}
	}
	return errs
}

// checkNetForwards validates forward targets exist and are attached.
func (e *Env) checkNetForwards(n *Net) envErrs {
	var errs envErrs
	for _, f := range n.Forwards {
		if f.VM != "" && e.vm(f.VM) == nil {
			errs = append(errs, envErr{n.line, 1,
				fmt.Sprintf("net %q forwards targets unknown vm %q", n.Name, f.VM)})
		}
		if f.VM != "" && len(n.Attach) > 0 && !contains(n.Attach, f.VM) {
			errs = append(errs, envErr{n.line, 1,
				fmt.Sprintf("net %q forwards targets %q which is not attached", n.Name, f.VM)})
		}
	}
	return errs
}

func (e *Env) mergeNetAttach() {
	for _, v := range e.VMs {
		for _, nname := range v.Nets {
			if n := e.net(nname); n != nil && !contains(n.Attach, v.Name) {
				n.Attach = append(n.Attach, v.Name)
			}
		}
	}
}
