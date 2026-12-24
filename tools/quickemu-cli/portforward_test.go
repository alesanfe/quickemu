package main

import (
	"strings"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// QE-258: persistent forward management — overlap matrix, conf
// rewrite style preservation and row parsing.

func TestProtoOverlap(t *testing.T) {
	mk := func(host int, proto string) qelib.FwdRule {
		return qelib.FwdRule{Host: host, Guest: 80, Proto: proto}
	}
	cases := []struct {
		a, b qelib.FwdRule
		want bool
	}{
		{mk(8080, "both"), mk(8080, "both"), true},
		{mk(8080, "both"), mk(8080, "tcp"), true},
		{mk(8080, "both"), mk(8080, "udp"), true},
		{mk(8080, "tcp"), mk(8080, "udp"), false}, // the valid coexistence
		{mk(8080, "tcp"), mk(8080, "tcp"), true},
		{mk(8080, "udp"), mk(8080, "udp"), true},
		{mk(8080, "tcp"), mk(8081, "both"), false}, // different ports
	}
	for _, c := range cases {
		if got := protoOverlap(c.a, c.b); got != c.want {
			t.Errorf("protoOverlap(%v,%v) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestRewritePortForwards(t *testing.T) {
	// Existing double-quoted key updated in place, order preserved.
	body := "#!quickemu --vm\nguest_os=\"linux\"\nport_forwards=\"8080:80\"\ndisk_img=\"d.qcow2\"\n"
	got := rewritePortForwards(body, "8080:80 5353:53/udp")
	if !strings.Contains(got, `port_forwards="8080:80 5353:53/udp"`) {
		t.Fatalf("update: %s", got)
	}
	if strings.Index(got, "guest_os") > strings.Index(got, "port_forwards") {
		t.Fatal("key order must be preserved")
	}
	// Single-quoted style preserved.
	body = "port_forwards='8080:80'\n"
	got = rewritePortForwards(body, "1:1")
	if !strings.Contains(got, "port_forwards='1:1'") {
		t.Fatalf("quote style: %s", got)
	}
	// Absent key appended at the end.
	body = "#!quickemu --vm\nguest_os=\"linux\"\n"
	got = rewritePortForwards(body, "8080:80")
	if !strings.HasSuffix(got, "port_forwards=\"8080:80\"\n") {
		t.Fatalf("append: %q", got)
	}
	// Comments survive — including a trailing comment on the key line.
	body = "# comment\nport_forwards=\"1:1\" # trailing\nguest_os=\"linux\"\n"
	got = rewritePortForwards(body, "2:2")
	if !strings.Contains(got, "# comment") {
		t.Fatalf("comments lost: %s", got)
	}
	if !strings.Contains(got, `port_forwards="2:2" # trailing`) {
		t.Fatalf("trailing comment lost: %s", got)
	}
}

func TestFwdRowsMalformedSurfaced(t *testing.T) {
	conf := map[string]string{"port_forwards": "8080:80 garbage 53:53/udp"}
	rules, malformed := fwdRows(conf)
	if len(rules) != 2 || len(malformed) != 1 || malformed[0] != "garbage" {
		t.Fatalf("rules=%v malformed=%v", rules, malformed)
	}
	// Empty conf — empty slices, never nil-shaped output.
	rules, malformed = fwdRows(map[string]string{})
	if len(rules) != 0 || len(malformed) != 0 {
		t.Fatal("empty conf must yield empty rows")
	}
}

func TestFwdListToValueRoundtrip(t *testing.T) {
	in := "8080:80 5353:53/udp 9000:9000/tcp"
	rules, err := qelib.ParseFwdList(in)
	if err != nil {
		t.Fatal(err)
	}
	if got := fwdListToValue(rules); got != in {
		t.Fatalf("roundtrip = %q, want %q", got, in)
	}
}
