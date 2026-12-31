package main

import (
	"strings"
	"testing"
)

// QE-264: the host:guest[/proto] grammar — backwards-compatible
// default both, per-rule protocol selection, strict validation.
func TestParseFwdRule(t *testing.T) {
	cases := []struct {
		in        string
		wantErr   bool
		h, g      int
		proto     string
		canonical string
	}{
		{"8080:80", false, 8080, 80, "both", "8080:80"},
		{"8080:80/tcp", false, 8080, 80, "tcp", "8080:80/tcp"},
		{"5353:53/udp", false, 5353, 53, "udp", "5353:53/udp"},
		{"5353:53/UDP", false, 5353, 53, "udp", "5353:53/udp"},
		// Canonical round-trip: /both collapses away.
		{"8080:80", false, 8080, 80, "both", "8080:80"},
		// Errors.
		{"8080", true, 0, 0, "", ""},
		{"8080:", true, 0, 0, "", ""},
		{":80", true, 0, 0, "", ""},
		{"abc:80", true, 0, 0, "", ""},
		{"8080:xyz", true, 0, 0, "", ""},
		{"0:80", true, 0, 0, "", ""},
		{"8080:0", true, 0, 0, "", ""},
		{"65536:80", true, 0, 0, "", ""},
		{"8080:80/sctp", true, 0, 0, "", ""},
		{"8080:80/", true, 0, 0, "", ""},
		// Injection-shaped operands can never parse as numbers.
		{"80:8080,ro=on", true, 0, 0, "", ""},
	}
	for _, c := range cases {
		r, err := parseFwdRule(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseFwdRule(%q) should fail, got %+v", c.in, r)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseFwdRule(%q) unexpected error: %v", c.in, err)
			continue
		}
		if r.Host != c.h || r.Guest != c.g || r.Proto != c.proto {
			t.Errorf("parseFwdRule(%q) = %+v, want %d:%d/%s", c.in, r, c.h, c.g, c.proto)
		}
		if r.String() != c.canonical {
			t.Errorf("String() = %q, want %q", r.String(), c.canonical)
		}
	}
}

func TestFwdRuleFragments(t *testing.T) {
	both := hostfwdFragments(fwdRule{Host: 8080, Guest: 80, Proto: "both"})
	if !strings.Contains(both, "hostfwd=tcp::8080-:80") || !strings.Contains(both, "hostfwd=udp::8080-:80") {
		t.Fatalf("both must emit tcp+udp: %s", both)
	}
	tcp := hostfwdFragments(fwdRule{Host: 8080, Guest: 80, Proto: "tcp"})
	if !strings.Contains(tcp, "hostfwd=tcp") || strings.Contains(tcp, "hostfwd=udp") {
		t.Fatalf("tcp-only must not emit udp: %s", tcp)
	}
	udp := hostfwdFragments(fwdRule{Host: 5353, Guest: 53, Proto: "udp"})
	if strings.Contains(udp, "hostfwd=tcp") || !strings.Contains(udp, "hostfwd=udp::5353-:53") {
		t.Fatalf("udp-only must not emit tcp: %s", udp)
	}
}

func TestParseFwdList(t *testing.T) {
	rules, err := parseFwdList("8080:80 5353:53/udp\t9000:9000/tcp")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rules) != 3 || rules[1].Proto != "udp" || rules[2].Proto != "tcp" {
		t.Fatalf("rules = %+v", rules)
	}
	if _, err := parseFwdList("8080:80 bad"); err == nil {
		t.Fatal("one bad token must fail the list")
	}
}
