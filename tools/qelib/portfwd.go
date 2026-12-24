package qelib

// portfwd.go — the port_forwards grammar (QE-264), shared between
// quickemu-launch (renders hostfwd fragments) and quickemu-cli
// (management verbs validate before persisting). Lives here because
// the module boundary rules make qelib the only sanctioned shared
// dependency: two tools validating the same conf key must not drift.
//
// Syntax — backwards compatible:
//
//	8080:80        both protocols (historical behaviour)
//	8080:80/tcp    tcp only
//	5353:53/udp    udp only

import (
	"fmt"
	"strconv"
	"strings"
)

// FwdRule is one parsed port_forwards entry.
type FwdRule struct {
	Host  int    // host-side port
	Guest int    // guest-side port
	Proto string // "both" | "tcp" | "udp"
}

// ParseFwdRule parses one host:guest[/proto] token.
func ParseFwdRule(tok string) (FwdRule, error) {
	var r FwdRule
	proto := "both"
	base := tok
	if i := strings.LastIndex(tok, "/"); i >= 0 {
		base, proto = tok[:i], strings.ToLower(tok[i+1:])
		if proto != "tcp" && proto != "udp" {
			return r, fmt.Errorf("%q: protocol must be /tcp or /udp", tok)
		}
	}
	kv := strings.SplitN(base, ":", 2)
	if len(kv) != 2 {
		return r, fmt.Errorf("%q: expected host:guest[/proto]", tok)
	}
	h, herr := strconv.Atoi(kv[0])
	g, gerr := strconv.Atoi(kv[1])
	if herr != nil || gerr != nil {
		return r, fmt.Errorf("%q: ports must be numeric", tok)
	}
	if h < 1 || h > 65535 || g < 1 || g > 65535 {
		return r, fmt.Errorf("%q: ports must be in 1-65535", tok)
	}
	r = FwdRule{Host: h, Guest: g, Proto: proto}
	return r, nil
}

// ParseFwdList parses the whitespace-separated port_forwards value;
// the first error wins.
func ParseFwdList(v string) ([]FwdRule, error) {
	var out []FwdRule
	for _, tok := range strings.Fields(v) {
		r, err := ParseFwdRule(tok)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// String renders the canonical conf form — /both is omitted so the
// historical spelling round-trips byte-identically.
func (r FwdRule) String() string {
	base := fmt.Sprintf("%d:%d", r.Host, r.Guest)
	if r.Proto == "both" {
		return base
	}
	return base + "/" + r.Proto
}
