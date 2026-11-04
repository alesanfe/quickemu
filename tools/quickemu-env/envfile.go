// envfile.go: the env.toml schema (QE-070) — decode the parsed tDoc
// into typed structs, substitute [vars] ${name} references and run
// every semantic check validate reports.
//
//	[env]   name="demo"  version=1
//	[vars]  base="./vms"
//	[[vm]]  name  conf | os/release/edition | ram cpu profile
//	        depends_on=[names]  nets=[net names]
//	[[net]] name  kind=user|socket|mcast  vms=[attached]  forwards
//	[[share]] name  path  attach=[vms]  mode=ro|rw
//	[[healthcheck]] vm  type=tcp|ssh|qga-ping  target  timeout  retries
package main

import (
	"fmt"
	"strconv"
	"strings"
)

// envErr is one validation diagnostic; line/col 0 means "file-level"
// (no position available — validate still prints file: msg).
type envErr struct {
	line, col int
	msg       string
}

func (e envErr) Error() string { return e.msg }

type envErrs []envErr

func (es envErrs) Error() string {
	var b strings.Builder
	for i, e := range es {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(e.msg)
	}
	return b.String()
}

// ---------- semantic validation ----------

// semantic runs the cross-reference checks that need the whole
// document: unique names, resolvable references, cycle detection.
func (e *Env) semantic() envErrs {
	var errs envErrs
	// vm.nets back-references merge into net.Attach BEFORE the checks
	// below count members (a socket net joined only via vm.nets still
	// needs its >=2 members). Declaration order, deduped.
	e.mergeNetAttach()

	errs = append(errs, e.checkVMs()...)

	errs = append(errs, e.checkNets()...)

	errs = append(errs, e.checkShares()...)
	errs = append(errs, e.checkHealth()...)

	// forwards without a target fan out to every attached VM — legal
	// only when the net has exactly one member.
	for _, n := range e.Nets {
		for _, f := range n.Forwards {
			if f.VM == "" && len(n.Attach) > 1 {
				errs = append(errs, envErr{n.line, 1,
					fmt.Sprintf("net %q forward %d:%d needs a vm prefix — %d vms attached",
						n.Name, f.Host, f.Guest, len(n.Attach))})
			}
		}
	}

	if cyc := e.cycle(); cyc != nil {
		errs = append(errs, envErr{0, 0,
			"dependency cycle: " + strings.Join(cyc, " -> ")})
	}
	return errs
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// parseMcast validates "addr:port" multicast groups.
func parseMcast(s string) (string, int, string) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return "", 0, fmt.Sprintf("mcast %q must be addr:port", s)
	}
	p, err := strconv.Atoi(s[i+1:])
	if err != nil || p < 1 || p > 65535 {
		return "", 0, fmt.Sprintf("mcast %q has a bad port", s)
	}
	addr := s[:i]
	parts := strings.Split(addr, ".")
	if len(parts) != 4 {
		return "", 0, fmt.Sprintf("mcast %q is not an IPv4 group", s)
	}
	first, _ := strconv.Atoi(parts[0])
	if first < 224 || first > 239 {
		return "", 0, fmt.Sprintf("mcast %q is outside 224.0.0.0/4", s)
	}
	return addr, p, ""
}

// loadEnv reads + parses + validates an env.toml.
func loadEnv(file string) (*Env, envErrs) {
	b, err := readFile(file)
	if err != nil {
		return nil, envErrs{{0, 0, err.Error()}}
	}
	abs := file
	if a, err2 := absPath(file); err2 == nil {
		abs = a
	}
	d, err := parseTOML(file, string(b))
	if err != nil {
		if pe, ok := err.(*parseErr); ok {
			return nil, envErrs{{pe.line, pe.col, pe.msg}}
		}
		return nil, envErrs{{0, 0, err.Error()}}
	}
	e, errs := decodeEnv(abs, dirOf(abs), d)
	errs = append(errs, e.semantic()...)
	return e, errs
}
