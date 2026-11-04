package main

import (
	"fmt"
	"regexp"
	"time"
)

// envfile_types.go: decoded env schema + typed field readers + ${var} substitution.

// ---------- decoded schema ----------

// VM is one [[vm]] element: either a conf= path or an inline spec the
// up path materialises through quickget/mkconf.
type VM struct {
	Name     string
	Conf     string // env-relative or absolute path to a .conf
	OS       string
	Release  string
	Edition  string
	RAM      string // "4G", "512M" — passed through to the conf
	CPU      int    // cpu_cores
	Profile  string // quickemu profile preset name
	DiskSize string // optional disk_size conf key for mkconf specs
	Nets     []string
	Deps     []string
	line     int // line of its name= key (diagnostics)
}

// Net is one [[net]] element. Attach is the merged set of member VMs
// (net.vms + every vm.nets back-reference), in declaration order.
type Net struct {
	Name     string
	Kind     string // user|socket|mcast
	Attach   []string
	Forwards []Fwd
	Port     int // explicit listen/mcast port; 0 = allocate
	Mcast    string
	line     int
}

// Fwd is one port forward: Host port on the host side, Guest port in
// the VM. VM targets one member; "" means every member (only legal
// when the net has exactly one attached VM).
type Fwd struct {
	VM          string
	Host, Guest int
}

// Share is one [[share]] element — a host path exported into guests.
type Share struct {
	Name   string
	Path   string
	Attach []string
	Mode   string // ro|rw
	line   int
}

// Health is one [[healthcheck]] element.
type Health struct {
	VM       string
	Type     string // tcp|ssh|qga-ping
	Target   string // host:port or bare port; "" derives the SSH forward
	Timeout  time.Duration
	Retries  int
	Interval time.Duration
	line     int
}

// Env is a fully-decoded env.toml.
type Env struct {
	File   string // absolute path of env.toml
	Dir    string // env working dir (dirname of File)
	Name   string
	Vars   map[string]string
	VMs    []*VM
	Nets   []*Net
	Shares []*Share
	Health []*Health
}

func (e *Env) vm(name string) *VM {
	for _, v := range e.VMs {
		if v.Name == name {
			return v
		}
	}
	return nil
}

func (e *Env) net(name string) *Net {
	for _, n := range e.Nets {
		if n.Name == name {
			return n
		}
	}
	return nil
}

// ---------- field readers (type-checked, positioned) ----------

// field returns the value for key in tab — the error message uses the
// section name for context ("vm.name").
func vstring(tab tTable, sec, key string) (string, *envErr) {
	v, ok := tab.vals[key]
	if !ok {
		return "", nil
	}
	if v.kind != tString {
		return "", &envErr{v.line, v.col,
			fmt.Sprintf("%s.%s must be a string, got %s", sec, key, v.kindName())}
	}
	return v.s, nil
}

func vint(tab tTable, sec, key string) (int64, *envErr) {
	v, ok := tab.vals[key]
	if !ok {
		return 0, nil
	}
	if v.kind != tInt {
		return 0, &envErr{v.line, v.col,
			fmt.Sprintf("%s.%s must be an integer, got %s", sec, key, v.kindName())}
	}
	return v.i, nil
}

func vlist(tab tTable, sec, key string) ([]string, *envErr) {
	v, ok := tab.vals[key]
	if !ok {
		return nil, nil
	}
	out, err := v.strs()
	if err != nil {
		return nil, &envErr{v.line, v.col, fmt.Sprintf("%s.%s: %s", sec, key, err)}
	}
	return out, nil
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ---------- var substitution ----------

var varRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_.-]*)\}`)

// subst expands ${var} references in s from vars; an unknown reference
// is an error positioned at the value that used it.
func subst(s string, vars map[string]string, line, col int, errs *envErrs) string {
	bad := false
	out := varRef.ReplaceAllStringFunc(s, func(m string) string {
		name := m[2 : len(m)-1]
		v, ok := vars[name]
		if !ok {
			bad = true
			return m
		}
		return v
	})
	if bad {
		*errs = append(*errs, envErr{line, col,
			fmt.Sprintf("undefined variable in %q", s)})
	}
	return out
}
