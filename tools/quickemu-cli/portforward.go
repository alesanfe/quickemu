package main

// portforward.go — QE-258: persistent port-forward management. The
// port_forwards conf key always was the persistence mechanism, but
// the only way to touch it was hand-editing the conf — no validation,
// no duplicate detection, no discovery. These verbs validate against
// the shared qelib grammar (same parser the launcher uses, so a rule
// the CLI accepts is a rule the launcher renders), mutate the conf
// atomically and preserve the file's style.
//
// Live hotplug (hostfwd_add over the monitor) is deliberately out of
// scope: forwards are boot-time user-netdev state, and a half-applied
// runtime mutation that the next boot silently drops is exactly the
// persistence confusion this feature exists to end.

import (
	"fmt"
	"os"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// fwdRows parses the conf's port_forwards into rows for output —
// malformed tokens are reported, not silently dropped, because a
// token the user wrote and the launcher ignores is a broken rule.
func fwdRows(conf map[string]string) (rules []qelib.FwdRule, malformed []string) {
	rules = []qelib.FwdRule{}
	malformed = []string{}
	for _, tok := range strings.Fields(conf["port_forwards"]) {
		r, err := qelib.ParseFwdRule(tok)
		if err != nil {
			malformed = append(malformed, tok)
			continue
		}
		rules = append(rules, r)
	}
	return rules, malformed
}

// protoOverlap: two rules collide when they claim the same host port
// and their protocols intersect — tcp/both overlaps tcp/both on the
// tcp side, likewise udp. Pure for testing.
func protoOverlap(a, b qelib.FwdRule) bool {
	if a.Host != b.Host {
		return false
	}
	tcpClash := (a.Proto != "udp") && (b.Proto != "udp")
	udpClash := (a.Proto != "tcp") && (b.Proto != "tcp")
	return tcpClash || udpClash
}

// fwdListText renders the rows for human output.
func fwdListText(rules []qelib.FwdRule, malformed []string) []string {
	if len(rules) == 0 && len(malformed) == 0 {
		return []string{" - No port forwards configured."}
	}
	var lines []string
	for _, r := range rules {
		proto := "tcp+udp"
		if r.Proto != "both" {
			proto = r.Proto
		}
		lines = append(lines, fmt.Sprintf(" - %d => %d (%s)", r.Host, r.Guest, proto))
	}
	for _, m := range malformed {
		lines = append(lines, fmt.Sprintf(" - WARNING! malformed rule %q in conf — the launcher ignores it", m))
	}
	return lines
}

func actPortForwardList() int {
	conf := confKV()
	rules, malformed := fwdRows(conf)
	if cli.outFmt == "json" {
		rs := make([]map[string]any, 0, len(rules))
		for _, r := range rules {
			rs = append(rs, map[string]any{"host": r.Host, "guest": r.Guest, "proto": r.Proto, "rule": r.String()})
		}
		emitOK("vm.port-forward-list", map[string]any{
			"conf": cli.vmConf, "rules": rs, "malformed": malformed,
		})
		return 0
	}
	for _, l := range fwdListText(rules, malformed) {
		fmt.Println(l)
	}
	return 0
}

// rewritePortForwards rewrites the port_forwards value in the conf
// body — updating the existing line in place (quote style preserved)
// or appending the key when absent. Returns the new body. Pure for
// testing.
func rewritePortForwards(body, value string) string {
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	done := false
	for i, l := range lines {
		k := strings.TrimSpace(strings.SplitN(l, "=", 2)[0])
		if k != "port_forwards" {
			continue
		}
		// Preserve the quote style the file already uses — and any
		// trailing comment after the closing quote.
		trailing := ""
		if eq := strings.Index(l, "="); eq >= 0 {
			rest := l[eq+1:]
			if q := strings.IndexAny(rest, `"'`); q >= 0 {
				quote := rest[q]
				if end := strings.IndexByte(rest[q+1:], quote); end >= 0 {
					trailing = rest[q+1+end+1:]
				}
			}
		}
		if strings.Contains(l, `'`) && !strings.Contains(l, `"`) {
			lines[i] = "port_forwards='" + value + "'" + trailing
		} else {
			lines[i] = `port_forwards="` + value + `"` + trailing
		}
		done = true
		break
	}
	if !done {
		lines = append(lines, `port_forwards="`+value+`"`)
	}
	return strings.Join(lines, "\n") + "\n"
}

// fwdListToValue canonicalizes rules back into the conf value.
func fwdListToValue(rules []qelib.FwdRule) string {
	var toks []string
	for _, r := range rules {
		toks = append(toks, r.String())
	}
	return strings.Join(toks, " ")
}

// mutatePortForwards shares the validate-mutate-write flow of
// add/remove; mutate returns the new rule list or a user-facing error.
func mutatePortForwards(spec string, mutate func([]qelib.FwdRule, qelib.FwdRule) ([]qelib.FwdRule, string), op, envelope string) int {
	rule, err := qelib.ParseFwdRule(spec)
	if err != nil {
		if cli.outFmt == "json" {
			emitFail(envelope, "INVALID_ARGS", err.Error())
		} else {
			fmt.Println("ERROR! " + err.Error())
		}
		return 1
	}
	conf := confKV()
	rules, malformed := fwdRows(conf)
	if len(malformed) > 0 {
		msg := "conf carries malformed rule(s) " + strings.Join(malformed, ", ") + " — remove them by hand before managing forwards"
		if cli.outFmt == "json" {
			emitFail(envelope, "MALFORMED_RULES", msg)
		} else {
			fmt.Println("ERROR! " + msg)
		}
		return 1
	}
	next, userErr := mutate(rules, rule)
	if userErr != "" {
		if cli.outFmt == "json" {
			emitFail(envelope, "RULE_CONFLICT", userErr)
		} else {
			fmt.Println("ERROR! " + userErr)
		}
		return 1
	}
	value := fwdListToValue(next)
	if cli.dryRunFlag {
		if cli.outFmt == "json" {
			emitOK(envelope, map[string]any{
				"conf": cli.vmConf, "dryRun": true, "op": op,
				"rule": rule.String(), "resulting": value,
			})
		} else {
			fmt.Printf("DRY-RUN — would %s %s in %s; resulting port_forwards=%q\n",
				op, rule.String(), cli.vmConf, value)
		}
		return 0
	}
	b, err := os.ReadFile(cli.vmConf)
	if err != nil {
		if cli.outFmt == "json" {
			emitFail(envelope, "not_found", cli.vmConf+" not found.")
		} else {
			fmt.Println("ERROR! " + cli.vmConf + " not found.")
		}
		return 1
	}
	body := rewritePortForwards(string(b), value)
	if err := qelib.AtomicWriteFile(cli.vmConf, []byte(body), 0o644); err != nil {
		if cli.outFmt == "json" {
			emitFail(envelope, "write_failed", err.Error())
		} else {
			fmt.Println("ERROR! could not write " + cli.vmConf + ": " + err.Error())
		}
		return 1
	}
	if cli.outFmt == "json" {
		emitOK(envelope, map[string]any{
			"conf": cli.vmConf, "op": op, "rule": rule.String(), "resulting": value,
		})
	} else {
		verb := map[string]string{"add": "added", "remove": "removed"}[op]
		fmt.Printf(" - forward %s %s in %s — applies at next boot (port_forwards=%q)\n",
			verb, rule.String(), cli.vmConf, value)
	}
	return 0
}

func actPortForwardAdd() int {
	spec := cli.extra["port-forward-add"]
	return mutatePortForwards(spec, func(rules []qelib.FwdRule, rule qelib.FwdRule) ([]qelib.FwdRule, string) {
		for _, ex := range rules {
			if protoOverlap(ex, rule) {
				return nil, fmt.Sprintf("host port %d already forwarded (%s) — overlapping protocols collide at launch", ex.Host, ex.String())
			}
		}
		return append(rules, rule), ""
	}, "add", "vm.port-forward-add")
}

func actPortForwardRemove() int {
	spec := cli.extra["port-forward-remove"]
	return mutatePortForwards(spec, func(rules []qelib.FwdRule, rule qelib.FwdRule) ([]qelib.FwdRule, string) {
		out := make([]qelib.FwdRule, 0, len(rules))
		found := false
		for _, ex := range rules {
			if ex.String() == rule.String() {
				found = true
				continue
			}
			out = append(out, ex)
		}
		if !found {
			return nil, "no forward " + rule.String() + " in " + cli.vmConf
		}
		return out, ""
	}, "remove", "vm.port-forward-remove")
}
