package main

// portfwd.go — launcher-side rendering of the shared port_forwards
// grammar (QE-264). Parsing/validation lives in qelib so the CLI
// management verbs and the launcher cannot drift on what a valid
// rule is; this file only adds the qemu hostfwd rendering, which
// needs the launcher-local qemuOptEsc.

import (
	"fmt"

	"github.com/alesanfe/quickemu/tools/qelib"
)

type fwdRule = qelib.FwdRule

func parseFwdRule(tok string) (fwdRule, error) { return qelib.ParseFwdRule(tok) }
func parseFwdList(v string) ([]fwdRule, error) { return qelib.ParseFwdList(v) }

// hostfwdFragments renders the qemu hostfwd pieces for one rule —
// both emits the tcp+udp pair exactly like the historical behaviour.
func hostfwdFragments(r fwdRule) string {
	esc := func(n int) string { return qemuOptEsc(fmt.Sprint(n)) }
	fwd := ""
	if r.Proto == "both" || r.Proto == "tcp" {
		fwd += ",hostfwd=tcp::" + esc(r.Host) + "-:" + esc(r.Guest)
	}
	if r.Proto == "both" || r.Proto == "udp" {
		fwd += ",hostfwd=udp::" + esc(r.Host) + "-:" + esc(r.Guest)
	}
	return fwd
}
