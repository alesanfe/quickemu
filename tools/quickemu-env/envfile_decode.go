package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// envfile_decode.go: tDoc → Env decoding — per-section decoders
// and forward-spec parsing.

// ---------- decode ----------

// decodeEnv converts a parsed tDoc into an Env, accumulating every
// diagnostic instead of stopping at the first one.
func decodeEnv(file, dir string, d *tDoc) (*Env, envErrs) {
	var errs envErrs
	e := &Env{File: file, Dir: dir, Vars: map[string]string{}}

	// Top-level keys have no home in the schema.
	for k := range d.globals.vals {
		p := d.globals.pos[k]
		errs = append(errs, envErr{p[0], p[1], k + ": unknown top-level key (belongs inside a section)"})
	}

	// [env]
	if tab, ok := d.singles["env"]; ok {
		known := map[string]bool{"name": true, "version": true}
		for k := range tab.vals {
			if !known[k] {
				p := tab.pos[k]
				errs = append(errs, envErr{p[0], p[1], "env." + k + ": unknown key"})
			}
		}
		name, e0 := vstring(tab, "env", "name")
		ver, e1 := vint(tab, "env", "version")
		if e0 != nil {
			errs = append(errs, *e0)
		}
		if e1 != nil {
			errs = append(errs, *e1)
		}
		e.Name = name
		if ver != 0 && ver != 1 {
			p := tab.pos["version"]
			errs = append(errs, envErr{p[0], p[1],
				fmt.Sprintf("env.version %d is unsupported (this tool understands 1)", ver)})
		}
	}
	if e.Name == "" {
		e.Name = "env"
	}

	// [vars] — values may be strings or ints (ints render via Itoa).
	if tab, ok := d.singles["vars"]; ok {
		for k, v := range tab.vals {
			switch v.kind {
			case tString:
				e.Vars[k] = v.s
			case tInt:
				e.Vars[k] = strconv.FormatInt(v.i, 10)
			case tBool:
				e.Vars[k] = strconv.FormatBool(v.b)
			default:
				errs = append(errs, envErr{v.line, v.col,
					"vars." + k + " must be a string, integer or boolean"})
			}
		}
	}

	// Substitution into string fields happens per-section below.

	errs = decodeVMs(e, d, errs)

	errs = decodeNets(e, d, errs)

	errs = decodeShares(e, d, errs)

	errs = decodeHealth(e, d, errs)
	return e, errs
}

// parseFwd parses "host:guest" or "vm:host:guest" forward specs.
func decodeHealth(e *Env, d *tDoc, errs envErrs) envErrs {
	// [[healthcheck]]
	hcKeys := map[string]bool{
		"vm": true, "type": true, "target": true,
		"timeout": true, "retries": true, "interval": true,
	}
	for _, tab := range d.arrays["healthcheck"] {
		h := &Health{Type: "tcp", Timeout: 5 * time.Second, Retries: 30, Interval: time.Second}
		for k := range tab.vals {
			if !hcKeys[k] {
				p := tab.pos[k]
				errs = append(errs, envErr{p[0], p[1], "healthcheck." + k + ": unknown key"})
			}
		}
		if s, e0 := vstring(tab, "healthcheck", "vm"); e0 != nil {
			errs = append(errs, *e0)
		} else {
			h.VM = s
		}
		if p, ok := tab.pos["vm"]; ok {
			h.line = p[0]
		}
		if s, e0 := vstring(tab, "healthcheck", "type"); e0 != nil {
			errs = append(errs, *e0)
		} else if s != "" {
			h.Type = s
		}
		if v, ok := tab.vals["target"]; ok {
			s, e1 := vstring(tab, "healthcheck", "target")
			if e1 != nil {
				errs = append(errs, *e1)
			} else {
				h.Target = subst(s, e.Vars, v.line, v.col, &errs)
			}
		}
		for _, dk := range []struct {
			key string
			dst *time.Duration
		}{{"timeout", &h.Timeout}, {"interval", &h.Interval}} {
			v, ok := tab.vals[dk.key]
			if !ok {
				continue
			}
			switch v.kind {
			case tString:
				d, err := time.ParseDuration(v.s)
				if err != nil {
					errs = append(errs, envErr{v.line, v.col,
						fmt.Sprintf("healthcheck.%s: %v", dk.key, err)})
				} else {
					*dk.dst = d
				}
			case tInt:
				*dk.dst = time.Duration(v.i) * time.Second
			default:
				errs = append(errs, envErr{v.line, v.col,
					fmt.Sprintf("healthcheck.%s must be a duration string or seconds", dk.key)})
			}
		}
		if v, ok := tab.vals["retries"]; ok {
			if v.kind != tInt {
				errs = append(errs, envErr{v.line, v.col,
					fmt.Sprintf("healthcheck.retries must be an integer, got %s", v.kindName())})
			} else {
				h.Retries = int(v.i)
			}
		}
		e.Health = append(e.Health, h)
	}
	return errs
}

func decodeShares(e *Env, d *tDoc, errs envErrs) envErrs {
	// [[share]]
	shKeys := map[string]bool{"name": true, "path": true, "attach": true, "mode": true}
	for _, tab := range d.arrays["share"] {
		sh := &Share{Mode: "rw"}
		for k := range tab.vals {
			if !shKeys[k] {
				p := tab.pos[k]
				errs = append(errs, envErr{p[0], p[1], "share." + k + ": unknown key"})
			}
		}
		if s, e0 := vstring(tab, "share", "name"); e0 != nil {
			errs = append(errs, *e0)
		} else {
			sh.Name = s
		}
		if p, ok := tab.pos["name"]; ok {
			sh.line = p[0]
		}
		if v, ok := tab.vals["path"]; ok {
			s, e1 := vstring(tab, "share", "path")
			if e1 != nil {
				errs = append(errs, *e1)
			} else {
				sh.Path = subst(s, e.Vars, v.line, v.col, &errs)
			}
		}
		if l, e2 := vlist(tab, "share", "attach"); e2 != nil {
			errs = append(errs, *e2)
		} else {
			sh.Attach = l
		}
		if s, e3 := vstring(tab, "share", "mode"); e3 != nil {
			errs = append(errs, *e3)
		} else if s != "" {
			sh.Mode = s
		}
		e.Shares = append(e.Shares, sh)
	}
	return errs
}

func decodeNets(e *Env, d *tDoc, errs envErrs) envErrs {
	// [[net]]
	netKeys := map[string]bool{
		"name": true, "kind": true, "vms": true, "forwards": true,
		"port": true, "mcast": true,
	}
	for _, tab := range d.arrays["net"] {
		n := &Net{Kind: "user"}
		for k := range tab.vals {
			if !netKeys[k] {
				p := tab.pos[k]
				errs = append(errs, envErr{p[0], p[1], "net." + k + ": unknown key"})
			}
		}
		if s, e0 := vstring(tab, "net", "name"); e0 != nil {
			errs = append(errs, *e0)
		} else {
			n.Name = s
		}
		if p, ok := tab.pos["name"]; ok {
			n.line = p[0]
		}
		if s, e0 := vstring(tab, "net", "kind"); e0 != nil {
			errs = append(errs, *e0)
		} else if s != "" {
			n.Kind = s
		}
		if s, e0 := vstring(tab, "net", "mcast"); e0 != nil {
			errs = append(errs, *e0)
		} else if s != "" {
			n.Mcast = subst(s, e.Vars, tab.vals["mcast"].line, tab.vals["mcast"].col, &errs)
		}
		if l, e1 := vlist(tab, "net", "vms"); e1 != nil {
			errs = append(errs, *e1)
		} else {
			n.Attach = l
		}
		if l, e2 := vlist(tab, "net", "forwards"); e2 != nil {
			errs = append(errs, *e2)
		} else {
			v := tab.vals["forwards"]
			for _, f := range l {
				f = subst(f, e.Vars, v.line, v.col, &errs)
				fw, ferr := parseFwd(f)
				if ferr != "" {
					errs = append(errs, envErr{v.line, v.col, ferr})
					continue
				}
				n.Forwards = append(n.Forwards, fw)
			}
		}
		if p, e3 := vint(tab, "net", "port"); e3 != nil {
			errs = append(errs, *e3)
		} else {
			n.Port = int(p)
		}
		e.Nets = append(e.Nets, n)
	}
	return errs
}

func decodeVMs(e *Env, d *tDoc, errs envErrs) envErrs {
	// [[vm]]
	vmKeys := map[string]bool{
		"name": true, "conf": true, "os": true, "release": true,
		"edition": true, "ram": true, "cpu": true, "profile": true,
		"disk_size": true, "depends_on": true, "nets": true,
	}
	for _, tab := range d.arrays["vm"] {
		vm := &VM{}
		for k := range tab.vals {
			if !vmKeys[k] {
				p := tab.pos[k]
				errs = append(errs, envErr{p[0], p[1], "vm." + k + ": unknown key"})
			}
		}
		get := func(key string) (string, bool) {
			v, ok := tab.vals[key]
			if !ok {
				return "", false
			}
			if v.kind != tString {
				errs = append(errs, envErr{v.line, v.col,
					fmt.Sprintf("vm.%s must be a string, got %s", key, v.kindName())})
				return "", false
			}
			return v.s, true
		}
		vm.Name, _ = get("name")
		if p, ok := tab.pos["name"]; ok {
			vm.line = p[0]
		}
		if s, ok := get("conf"); ok {
			vm.Conf = subst(s, e.Vars, tab.vals["conf"].line, tab.vals["conf"].col, &errs)
		}
		if s, ok := get("os"); ok {
			vm.OS = subst(s, e.Vars, tab.vals["os"].line, tab.vals["os"].col, &errs)
		}
		if s, ok := get("release"); ok {
			vm.Release = subst(s, e.Vars, tab.vals["release"].line, tab.vals["release"].col, &errs)
		}
		vm.Edition, _ = get("edition")
		vm.RAM, _ = get("ram")
		vm.Profile, _ = get("profile")
		vm.DiskSize, _ = get("disk_size")
		if n, e2 := vint(tab, "vm", "cpu"); e2 != nil {
			errs = append(errs, *e2)
		} else {
			vm.CPU = int(n)
		}
		if l, e3 := vlist(tab, "vm", "depends_on"); e3 != nil {
			errs = append(errs, *e3)
		} else {
			vm.Deps = l
		}
		if l, e4 := vlist(tab, "vm", "nets"); e4 != nil {
			errs = append(errs, *e4)
		} else {
			vm.Nets = l
		}
		e.VMs = append(e.VMs, vm)
	}
	return errs
}

func parseFwd(s string) (Fwd, string) {
	parts := strings.Split(s, ":")
	f := Fwd{}
	switch len(parts) {
	case 2:
		h, err1 := strconv.Atoi(parts[0])
		g, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil {
			return f, fmt.Sprintf("forwards entry %q must be host:guest port numbers", s)
		}
		f.Host, f.Guest = h, g
	case 3:
		f.VM = parts[0]
		h, err1 := strconv.Atoi(parts[1])
		g, err2 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil {
			return f, fmt.Sprintf("forwards entry %q must be vm:host:guest port numbers", s)
		}
		f.Host, f.Guest = h, g
	default:
		return f, fmt.Sprintf("forwards entry %q must be host:guest or vm:host:guest", s)
	}
	if f.Host < 1 || f.Host > 65535 || f.Guest < 1 || f.Guest > 65535 {
		return f, fmt.Sprintf("forwards entry %q has a port outside 1-65535", s)
	}
	return f, ""
}
