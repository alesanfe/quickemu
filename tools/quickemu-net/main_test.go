//go:build linux

package main

// Unit tests for the CLI-side validation and helpers — no userns
// required. Live netns behaviour lives in qenut_test.go.

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func isolateNetsDir(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
}

func TestValidNetName(t *testing.T) {
	good := []string{"default", "lab-net_1", "a", "A9_-z", strings.Repeat("n", 64)}
	for _, n := range good {
		if !validNetName(n) {
			t.Errorf("validNetName(%q) = false, want true", n)
		}
	}
	bad := []string{"", ".", "..", "../x", "a/b", `a\b`, "a b", "a.b", "a$b",
		strings.Repeat("n", 65), "net\x00name", "net\nname"}
	for _, n := range bad {
		if validNetName(n) {
			t.Errorf("validNetName(%q) = true, want false", n)
		}
	}
}

func TestValidSubnet(t *testing.T) {
	cases := []struct {
		in, wantGW, wantCanon string
	}{
		{"10.99.0.0/24", "10.99.0.1/24", "10.99.0.0/24"},
		{"10.0.0.0/16", "10.0.0.1/16", "10.0.0.0/16"},
		{"10.1.16.0/20", "10.1.16.1/20", "10.1.16.0/20"},
		{"172.16.0.0/12", "172.16.0.1/12", "172.16.0.0/12"},
		{"10.0.0.0/8", "10.0.0.1/8", "10.0.0.0/8"},
		// Host bits are dropped — two spellings of one network must
		// canonicalize identically so the collision check sees them.
		{"10.99.0.7/24", "10.99.0.1/24", "10.99.0.0/24"},
	}
	for _, c := range cases {
		gw, canon, err := validSubnet(c.in)
		if err != nil {
			t.Errorf("validSubnet(%q): %v", c.in, err)
			continue
		}
		if gw != c.wantGW || canon != c.wantCanon {
			t.Errorf("validSubnet(%q) = (%q,%q), want (%q,%q)",
				c.in, gw, canon, c.wantGW, c.wantCanon)
		}
	}
	for _, bad := range []string{
		"10.0.0.0/25", "10.0.0.0/33", "10.0.0.0/7", "0.0.0.0/0",
		"fd00::/64", "garbage", "10.0.0.0", "10.0.0.0/24/extra",
	} {
		if _, _, err := validSubnet(bad); err == nil {
			t.Errorf("validSubnet(%q) accepted, want error", bad)
		}
	}
}

// Regression: `expose NAME --port P --to` (4 args) used to index
// args[4] and panic; a second unchecked readState could nil-deref.
// Every malformed shape must now exit 64 (usage) or 1 (no such net).
func TestCmdExposeRejectsBadArgs(t *testing.T) {
	isolateNetsDir(t)
	cases := [][]string{
		{"n", "--port", "80", "--to"},                 // the panic case
		{"n", "--port", "80"},                         // missing --to
		{"n", "--port", "80", "--to", "h:1", "extra"}, // too many
		{"n", "--port", "abc", "--to", "h:1"},         // non-numeric port
		{"n", "--port", "0", "--to", "h:1"},           // port 0
		{"n", "--port", "65536", "--to", "h:1"},       // port too big
		{"n", "--port", "080", "--to", "h:1"},         // non-canonical
		{"n", "--port", "+80", "--to", "h:1"},         // non-canonical
		{"n", "--port", "../../x", "--to", "h:1"},     // traversal attempt
		{"../evil", "--port", "80", "--to", "h:1"},    // bad net name
		{"n", "--port", "80", "--to", "no-port-here"}, // bad target
		{"n", "--port", "80", "--to", "h:notaport"},   // bad target port
		{"n", "--port", "80", "--to", "h:99999"},      // target port range
		{"n", "--port", "80", "--to", "h:0"},          // target port 0
	}
	for _, a := range cases {
		if rc := cmdExpose(a); rc != 64 {
			t.Errorf("cmdExpose(%q) = %d, want 64", a, rc)
		}
	}
	// Well-formed but unknown net → clean error, no fwdserv spawned.
	if rc := cmdExpose([]string{"ghost", "--port", "80", "--to", "127.0.0.1:9"}); rc != 1 {
		t.Errorf("cmdExpose(ghost) = %d, want 1", rc)
	}
}

// Name rejection happens in run() before any handler builds a path —
// including the destructive `destroy` sweep.
func TestRunRejectsBadNetNames(t *testing.T) {
	isolateNetsDir(t)
	for _, argv := range [][]string{
		{"qenet", "status", "../evil"},
		{"qenet", "destroy", ".."},
		{"qenet", "create", "a/b"},
		{"qenet", "exec", "a.b", "--", "id"},
		{"qenet", "expose", "..", "--port", "1", "--to", "h:1"},
		{"qenet", "agent", "../x", "10.0.0.0/24", "10.0.0.1/24"},
	} {
		if rc := run(argv); rc != 64 {
			t.Errorf("run(%q) = %d, want 64", argv, rc)
		}
	}
}

// An agent that exits during startup must fail fast — the old
// ProcessState check never fired without Wait, burning the full
// 5 s poll budget every time.
func TestSpawnAgentEarlyExit(t *testing.T) {
	isolateNetsDir(t)
	t.Setenv("QENET_EXE", "/bin/false")
	start := time.Now()
	if rc := spawnAgent("ea", "10.94.0.0/24", "10.94.0.1/24", false); rc != 1 {
		t.Fatalf("spawnAgent = %d, want 1", rc)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("early agent exit took %v — startup failure not detected promptly", elapsed)
	}
}

func TestDHCPArgs(t *testing.T) {
	isolateNetsDir(t)
	args, dir, err := dhcpArgs("dn", "10.99.0.1/24")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(netsDir(), "dn.leases"); dir != want {
		t.Fatalf("lease dir = %q, want %q", dir, want)
	}
	joined := strings.Join(args, " ")
	// The router option must carry a bare IP — the CIDR suffix is
	// for ip(8) on the bridge, not for DHCP options.
	if strings.Contains(joined, "router,10.99.0.1/") {
		t.Fatalf("router option carries CIDR prefix: %q", joined)
	}
	if !strings.Contains(joined, "--dhcp-option=option:router,10.99.0.1") {
		t.Fatalf("router option missing/wrong: %q", joined)
	}
	if !strings.Contains(joined, "--dhcp-range=10.99.0.100,10.99.0.200,12h") {
		t.Fatalf("dhcp range wrong: %q", joined)
	}
	// Non-/24 gateway: pool stays derived from the network base and
	// the router option strips the real prefix.
	args, _, err = dhcpArgs("dn", "10.0.0.1/16")
	if err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(args, " ")
	if strings.Contains(joined, "router,10.0.0.1/") {
		t.Fatalf("router option carries CIDR prefix for /16: %q", joined)
	}
	if !strings.Contains(joined, "--dhcp-option=option:router,10.0.0.1") {
		t.Fatalf("router option missing/wrong for /16: %q", joined)
	}
	if !strings.Contains(joined, "--dhcp-range=10.0.0.100,10.0.0.200,12h") {
		t.Fatalf("dhcp range wrong for /16: %q", joined)
	}
	if _, _, err = dhcpArgs("dn", "garbage"); err == nil {
		t.Fatal("dhcpArgs accepted a bad gateway")
	}
}

// Regression: replies/requests are single unixgrams — a payload over
// the old 1 KiB buffer was truncated silently (an `exec` output cut
// mid-stream, or a long command executed truncated).
func TestRecvOneLargeMessage(t *testing.T) {
	srv, cli, caddr := sockPair(t)
	payload := strings.Repeat("x", 5000)
	if err := sendReply(srv, caddr, payload, -1); err != nil {
		t.Fatalf("sendReply: %v", err)
	}
	rep, fd, _, err := recvOne(cli)
	if err != nil {
		t.Fatalf("recvOne: %v", err)
	}
	if fd != -1 {
		t.Fatalf("fd = %d, want -1", fd)
	}
	if rep != payload {
		t.Fatalf("payload truncated: got %d bytes, want %d", len(rep), len(payload))
	}
}
