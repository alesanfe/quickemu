// guest_base_test.go: guest-verb tests — intercept/verb parsing,
// iface filtering, the ip cache, error classification, and the act
// functions against a scripted fake agent at the real socket path.
package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib/qetest"
	qga "github.com/alesanfe/quickemu/tools/quickemu-qga"
	"github.com/alesanfe/quickemu/tools/quickemu-qga/qgatest"
)

// guestVM: a running-VM fixture — the pidfile holds a live (renamed
// sleep) pid inside vmdir so instanceVerify reports the VM running.
func guestVM(t *testing.T) (dir, name string) {
	t.Helper()
	dir = withConf(t, "")
	name = vmname()
	livePID(t, dir)
	return dir, name
}

// agentSock: bind the scripted fake agent and link it into the
// VM's real channel path (the .s/agent socket the launcher binds).
func agentSock(t *testing.T, h qgatest.Handler) *qgatest.Server {
	t.Helper()
	s := qgatest.Serve(t, h)
	link := qgaSock()
	// A dead listener's socket file can linger at the channel path —
	// the agent link always wins.
	os.MkdirAll(filepath.Dir(link), 0o700)
	os.Remove(link)
	if err := os.Symlink(s.Sock, link); err != nil {
		t.Fatalf("agent link: %v", err)
	}
	return s
}

func guestReset() {
	cli.actions = nil
	cli.guest.exec = guestExecOpts{}
	cli.guest.xfer = guestXferOpts{}
	cli.guest.power = guestPowerOpts{}
	cli.guest.freeze = guestFreezeOpts{}
	cli.guest.ip = guestIPOpts{}
}

// ---------- parse cases ----------
func TestGuestInterceptVerbs(t *testing.T) {
	guestReset()
	if !guestIntercept([]string{"guest", "ping", "--vm", "x.conf"}) {
		t.Fatal("guest ping must intercept")
	}
	if cli.actions[0] != "guest_ping" || cli.vmConf != "x.conf" {
		t.Fatalf("ping parse: %v vm=%q", cli.actions, cli.vmConf)
	}
	guestReset()
	guestIntercept([]string{"guest", "exec", "--shell", "--env", "A=1",
		"--timeout", "5s", "--max-output", "2K", "--vm", "v.conf",
		"--", "ls", "-la"})
	if cli.actions[0] != "guest_exec" || !cli.guest.exec.shell ||
		cli.guest.exec.argv[0] != "ls" ||
		cli.guest.exec.argv[1] != "-la" ||
		cli.guest.exec.env[0] != "A=1" ||
		cli.guest.exec.timeout != 5*time.Second ||
		cli.guest.exec.maxOutput != 2048 {
		t.Fatalf("exec parse: %+v", cli.guest.exec)
	}
	guestReset()
	guestIntercept([]string{"guest", "exec", "uname", "-a"})
	if cli.guest.exec.argv[0] != "uname" || cli.guest.exec.argv[1] != "-a" {
		t.Fatalf("bare argv: %v", cli.guest.exec.argv)
	}
	guestReset()
	guestIntercept([]string{"guest", "push", "/tmp/a", "/tmp/b", "--verify"})
	if cli.actions[0] != "guest_push" || cli.guest.xfer.src != "/tmp/a" ||
		cli.guest.xfer.dst != "/tmp/b" || !cli.guest.xfer.verify ||
		!cli.guest.xfer.restricted {
		t.Fatalf("push parse: %+v", cli.guest.xfer)
	}
	guestReset()
	guestIntercept([]string{"guest", "pull", "/g", "/l", "--force", "--restricted"})
	if cli.actions[0] != "guest_pull" || !cli.guest.xfer.force ||
		!cli.guest.xfer.restricted || cli.guest.xfer.maxSize <= 0 {
		t.Fatalf("pull parse: %+v", cli.guest.xfer)
	}
	guestReset()
	guestIntercept([]string{"guest", "shutdown", "--timeout", "10", "--force"})
	if cli.actions[0] != "guest_shutdown" || cli.guest.power.timeout != 10*time.Second ||
		!cli.guest.power.force {
		t.Fatalf("shutdown parse: %+v", cli.guest.power)
	}
	guestReset()
	guestIntercept([]string{"guest", "reboot"})
	if cli.actions[0] != "guest_reboot" {
		t.Fatalf("reboot: %v", cli.actions)
	}
	guestReset()
	guestIntercept([]string{"guest", "fsfreeze", "freeze", "--hold", "30s"})
	if cli.actions[0] != "guest_fsfreeze" || cli.guest.freeze.sub != "freeze" ||
		cli.guest.freeze.hold != 30*time.Second {
		t.Fatalf("freeze parse: %+v", cli.guest.freeze)
	}
	guestReset()
	guestIntercept([]string{"ip", "--iface", "eth0", "-6"})
	if cli.actions[0] != "guest_ip" || cli.guest.ip.iface != "eth0" ||
		!cli.guest.ip.v6 {
		t.Fatalf("ip parse: %+v", cli.guest.ip)
	}
}

func TestGuestInterceptSkipsForeign(t *testing.T) {
	guestReset()
	if guestIntercept([]string{"--status"}) {
		t.Fatal("non-guest argv must not intercept")
	}
	// "guest"/"ip" as flag VALUES are left for the normal scan.
	if guestIntercept([]string{"--type", "guest", "--vm", "x"}) {
		t.Fatal("--type guest is a value, not the subcommand")
	}
	if guestIntercept([]string{"--monitor-cmd", "ip link"}) {
		t.Fatal("--monitor-cmd value must not intercept")
	}
	if len(cli.actions) != 0 {
		t.Fatalf("foreign args queued cli.actions: %v", cli.actions)
	}
}

func TestGuestParseErrors(t *testing.T) {
	stubTools(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "g.conf")
	os.WriteFile(conf, nil, 0o644)
	for _, tc := range []struct {
		name string
		args []string
		rc   int
	}{
		{"no-verb", []string{"guest"}, 2},
		{"bad-verb", []string{"guest", "frobnicate"}, 1},
		{"misplaced", []string{"--vm", conf, "guest", "ping"}, 1},
		{"exec-empty", []string{"guest", "exec", "--vm", conf}, 1},
		{"xfer-arity", []string{"guest", "push", "/a", "--vm", conf}, 1},
		{"bad-dur", []string{"guest", "exec", "--timeout", "abc", "x"}, 1},
		{"bad-size", []string{"guest", "exec", "--max-output", "z", "x"}, 1},
		{"bad-flag", []string{"guest", "ping", "--bogus"}, 1},
		{"bad-format", []string{"guest", "ping", "--format", "xml"}, 1},
		{"fsfreeze-bad", []string{"guest", "fsfreeze", "melt"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, rc := runMain(t, tc.args...)
			if rc != tc.rc {
				t.Fatalf("rc=%d want %d out=%s", rc, tc.rc, out)
			}
		})
	}
}

func TestGuestHelpers(t *testing.T) {
	if d := guestDuration("90"); d != 90*time.Second {
		t.Fatalf("bare seconds: %v", d)
	}
	if s := guestSize("3M"); s != 3<<20 {
		t.Fatalf("size: %d", s)
	}
	for _, bad := range []string{"lo", "lo:1", "br0", "virbr0", "veth12",
		"docker0", "cni0", "flannel.1", "vnet3", "bridgeX"} {
		if !unusableGuestIface(bad) {
			t.Fatalf("%s must be unusable", bad)
		}
	}
	for _, good := range []string{"eth0", "ens3", "enp1s0", "wlan0", "bond0"} {
		if unusableGuestIface(good) {
			t.Fatalf("%s must be usable", good)
		}
	}
}

// ---------- ip cache ----------

func TestIPCacheLifecycle(t *testing.T) {
	dir, _ := guestVM(t)
	if ipCacheRead() != nil {
		t.Fatal("no cache initially")
	}
	ipCacheWrite([]string{"10.0.0.5"}, []string{"fd00::1"})
	c := ipCacheRead()
	if c == nil || len(c.V4) != 1 || c.V4[0] != "10.0.0.5" {
		t.Fatalf("read-back: %+v", c)
	}
	// State transition: rewrite the pidfile (new mtime) → key rolls,
	// the cached entry is stale.
	time.Sleep(20 * time.Millisecond)
	os.WriteFile(filepath.Join(dir, vmname()+".pid"),
		[]byte(itoa(readPID())), 0o600)
	// Force a different mtime in case the fs granularity hid it.
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(dir, vmname()+".pid"), old, old)
	if ipCacheRead() != nil {
		t.Fatal("state transition must invalidate the cache")
	}
	// Corrupt file → miss, never fatal.
	os.WriteFile(ipCacheFile(), []byte("{"), 0o600)
	if ipCacheRead() != nil {
		t.Fatal("corrupt cache must miss")
	}
}

// ---------- act functions against the fake agent ----------

func TestGuestPingInfo(t *testing.T) {
	guestVM(t)
	agentSock(t, qgatest.Static(map[string]any{
		"guest-info": map[string]any{"version": "9.1.0",
			"supported_commands": []any{
				map[string]any{"name": "guest-ping", "enabled": true}}},
		"guest-get-host-name": map[string]any{"host-name": "testvm"},
		"guest-get-osinfo":    map[string]any{"pretty-name": "TestOS 1", "kernel-release": "6.1", "machine": "x86_64"},
		"guest-get-time":      float64(1_700_000_000_000_000_000),
		"guest-get-fsinfo":    []any{map[string]any{"name": "sda1"}},
	}))
	if rc := actGuestPing(); rc != 0 {
		t.Fatalf("ping rc=%d", rc)
	}
	out := captureOut(t, func() {
		if rc := actGuestInfo(); rc != 0 {
			t.Fatalf("info rc=%d", rc)
		}
	})
	if !strings.Contains(out, "testvm") || !strings.Contains(out, "TestOS 1") {
		t.Fatalf("info output: %s", out)
	}
	old := cli.outFmt
	cli.outFmt = "json"
	out = captureOut(t, func() {
		if rc := actGuestInfo(); rc != 0 {
			t.Fatalf("info json rc=%d", rc)
		}
	})
	cli.outFmt = old
	if !strings.Contains(out, `"command":"guest.info"`) ||
		!strings.Contains(out, `"hostname":"testvm"`) {
		t.Fatalf("info envelope: %s", out)
	}
}

func TestGuestIPOutput(t *testing.T) {
	dir, name := guestVM(t)
	_ = name
	ifaces := []any{
		map[string]any{"name": "lo", "ip-addresses": []any{
			map[string]any{"ip-address": "127.0.0.1", "ip-address-type": "ipv4"}}},
		map[string]any{"name": "eth0", "ip-addresses": []any{
			map[string]any{"ip-address": "192.168.1.10", "ip-address-type": "ipv4"},
			map[string]any{"ip-address": "fe80::1", "ip-address-type": "ipv6"},
			map[string]any{"ip-address": "fd00::9", "ip-address-type": "ipv6"}}},
		map[string]any{"name": "br0", "ip-addresses": []any{
			map[string]any{"ip-address": "10.9.9.9", "ip-address-type": "ipv4"}}},
		map[string]any{"name": "veth5", "ip-addresses": []any{
			map[string]any{"ip-address": "10.8.8.8", "ip-address-type": "ipv4"}}},
	}
	agentSock(t, qgatest.Static(map[string]any{
		"guest-network-get-interfaces": ifaces}))
	out := captureOut(t, func() {
		if rc := actGuestIP(); rc != 0 {
			t.Fatalf("ip rc=%d", rc)
		}
	})
	if !strings.Contains(out, "192.168.1.10") ||
		strings.Contains(out, "127.0.0.1") || strings.Contains(out, "10.9.9.9") ||
		strings.Contains(out, "10.8.8.8") || strings.Contains(out, "fe80::1") {
		t.Fatalf("filtered ip output: %s", out)
	}
	// The reply memoized: second call must not hit the agent again
	// (fixture would still answer, but the cache short-circuits).
	if b, err := os.ReadFile(filepath.Join(dir, ".ip-cache.json")); err != nil ||
		!strings.Contains(string(b), "192.168.1.10") {
		t.Fatal("ip cache not written")
	}
	// -6 lists the v6 family.
	cli.guest.ip.v6 = true
	out = captureOut(t, func() {
		if rc := actGuestIP(); rc != 0 {
			t.Fatalf("ip -6 rc=%d", rc)
		}
	})
	if !strings.Contains(out, "fd00::9") {
		t.Fatalf("v6 output: %s", out)
	}
	// --iface picks one interface.
	cli.guest.ip = guestIPOpts{iface: "eth0"}
	old := cli.outFmt
	cli.outFmt = "json"
	out = captureOut(t, func() {
		if rc := actGuestIP(); rc != 0 {
			t.Fatalf("ip --iface rc=%d", rc)
		}
	})
	cli.outFmt = old
	cli.guest.ip = guestIPOpts{}
	if !strings.Contains(out, "192.168.1.10") {
		t.Fatalf("iface output: %s", out)
	}
}

func TestGuestExec(t *testing.T) {
	guestVM(t)
	// Scripted exec: pid 42, one status poll reports exited with
	// base64 stdout/stderr.
	srv := agentSock(t, func(req map[string]any) qgatest.Reply {
		switch req["execute"] {
		case "guest-exec":
			args := req["arguments"].(map[string]any)
			if args["path"] != "/usr/bin/foo" {
				return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "GenericError", Desc: "bad path"}}
			}
			return qgatest.Reply{Return: map[string]any{"pid": 42}}
		case "guest-exec-status":
			return qgatest.Reply{Return: map[string]any{
				"exited": true, "exitcode": 3,
				"out-data": base64.StdEncoding.EncodeToString([]byte("out!")),
				"err-data": base64.StdEncoding.EncodeToString([]byte("err!"))}}
		}
		return qgatest.Reply{Return: map[string]any{}}
	})
	_ = srv
	cli.guest.exec = guestExecOpts{argv: []string{"/usr/bin/foo", "bar"},
		timeout: 10 * time.Second}
	out := captureOut(t, func() {
		if rc := actGuestExec(); rc != 3 {
			t.Fatalf("exec rc=%d want 3", rc)
		}
	})
	if !strings.Contains(out, "out!") {
		t.Fatalf("exec stdout: %s", out)
	}
	// Agent-side error surfaces through the classifier.
	srv.Close()
	cli.guest.exec.argv = []string{"/usr/bin/foo"}
	if rc := actGuestExec(); rc == 0 {
		t.Fatal("dead agent exec must fail")
	}
}

func TestGuestXfer(t *testing.T) {
	dir, _ := guestVM(t)
	local := filepath.Join(dir, "up.txt")
	os.WriteFile(local, []byte("payload-123"), 0o600)
	// The fake guest keeps a tiny virtual filesystem.
	store := map[string][]byte{}
	handles := map[float64]string{}
	next := 0.0
	agentSock(t, func(req map[string]any) qgatest.Reply {
		args, _ := req["arguments"].(map[string]any)
		switch req["execute"] {
		case "guest-file-open":
			next++
			handles[next] = args["path"].(string) + ":" + args["mode"].(string)
			return qgatest.Reply{Return: next}
		case "guest-file-write":
			b, _ := base64.StdEncoding.DecodeString(args["buf-b64"].(string))
			p := handles[args["handle"].(float64)]
			p = p[:len(p)-3]
			store[p] = append(store[p], b...)
			return qgatest.Reply{Return: map[string]any{"count": len(b)}}
		case "guest-file-read":
			h := args["handle"].(float64)
			p := handles[h]
			p = p[:len(p)-2]
			b := store[p]
			if len(b) == 0 {
				return qgatest.Reply{Return: map[string]any{"count": 0, "eof": true}}
			}
			return qgatest.Reply{Return: map[string]any{
				"count": len(b), "buf-b64": base64.StdEncoding.EncodeToString(b), "eof": true}}
		case "guest-file-close":
			return qgatest.Reply{Return: map[string]any{}}
		}
		return qgatest.Reply{Return: map[string]any{}}
	})
	// push restricted target → refused before touching the agent.
	cli.guest.xfer = guestXferOpts{src: local, dst: "/etc/shadow",
		restricted: true, maxSize: 1 << 20}
	if rc := actGuestXfer(true); rc == 0 {
		t.Fatal("restricted push must refuse")
	}
	// Happy push into a guest-visible tmp path.
	cli.guest.xfer = guestXferOpts{src: local, dst: "/tmp/up.txt",
		restricted: true, maxSize: 1 << 20}
	if rc := actGuestXfer(true); rc != 0 {
		t.Fatalf("push rc=%d", rc)
	}
	if string(store["/tmp/up.txt"]) != "payload-123" {
		t.Fatalf("guest store: %q", store["/tmp/up.txt"])
	}
	// Pull it back into a different local name.
	dst := filepath.Join(dir, "down.txt")
	cli.guest.xfer = guestXferOpts{src: "/tmp/up.txt", dst: dst, maxSize: 1 << 20}
	if rc := actGuestXfer(false); rc != 0 {
		t.Fatalf("pull rc=%d", rc)
	}
	if b, _ := os.ReadFile(dst); string(b) != "payload-123" {
		t.Fatalf("pulled %q", b)
	}
	// Existing destination refuses without --force.
	cli.guest.xfer = guestXferOpts{src: "/tmp/up.txt", dst: dst, maxSize: 1 << 20}
	if rc := actGuestXfer(false); rc == 0 {
		t.Fatal("pull over existing must refuse without --force")
	}
}

func TestGuestFSFreezeVerbs(t *testing.T) {
	guestVM(t)
	agentSock(t, qgatest.Static(map[string]any{
		"guest-fsfreeze-status": "thawed",
		"guest-fsfreeze-freeze": float64(4),
		"guest-fsfreeze-thaw":   float64(4),
	}))
	cli.guest.freeze = guestFreezeOpts{sub: "status"}
	out := captureOut(t, func() {
		if rc := actGuestFSFreeze(); rc != 0 {
			t.Fatalf("status rc=%d", rc)
		}
	})
	if !strings.Contains(out, "thawed") {
		t.Fatalf("status out: %s", out)
	}
	cli.guest.freeze = guestFreezeOpts{sub: "freeze"}
	if rc := actGuestFSFreeze(); rc != 0 {
		t.Fatalf("freeze rc=%d", rc)
	}
	cli.guest.freeze = guestFreezeOpts{sub: "freeze", hold: 50 * time.Millisecond}
	if rc := actGuestFSFreeze(); rc != 0 {
		t.Fatalf("freeze --hold rc=%d", rc)
	}
	cli.guest.freeze = guestFreezeOpts{sub: "thaw"}
	if rc := actGuestFSFreeze(); rc != 0 {
		t.Fatalf("thaw rc=%d", rc)
	}
	cli.guest.freeze = guestFreezeOpts{sub: "bogus"}
	if rc := actGuestFSFreeze(); rc != 1 {
		t.Fatal("bogus sub must fail")
	}
}

func TestGuestPower(t *testing.T) {
	stubTools(t)
	guestVM(t)
	// No agent: the QMP channel (live socket + stubbed quickemu-qmp)
	// takes the ACPI fallback.
	monSock(t, "-qmp.socket")
	cli.guest.power = guestPowerOpts{noWait: true, timeout: time.Second}
	if rc := actGuestPower(qga.ShutdownPowerdown); rc != 0 {
		t.Fatalf("monitor fallback rc=%d", rc)
	}
	// Agent path ACKs the shutdown — no-wait reports the request.
	agentSock(t, qgatest.Static(map[string]any{}))
	if rc := actGuestPower(qga.ShutdownPowerdown); rc != 0 {
		t.Fatalf("agent shutdown rc=%d", rc)
	}
	if rc := actGuestPower(qga.ShutdownReboot); rc != 0 {
		t.Fatalf("reboot rc=%d", rc)
	}
}

// ---------- error classification ----------

func TestGuestErrorClassification(t *testing.T) {
	// Stopped VM → socket-missing classification.
	dir, _ := mkLayout(t, "g1")
	_ = dir
	out := captureOut(t, func() {
		if rc := actGuestPing(); rc != 1 {
			t.Fatalf("stopped ping rc=%d", rc)
		}
	})
	// QE-361/362: a stopped VM reports guest-off, never channel-
	// missing — the socket being absent is expected while off, and
	// the remediation is opposite (boot vs relaunch with qga).
	if !strings.Contains(out, "the VM is stopped") {
		t.Fatalf("guest-off text: %s", out)
	}
	guestVM(t)
	// A socket file that accepts but never answers → not-ready.
	sock := qgaSock()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets")
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	old := cli.outFmt
	cli.outFmt = "json"
	out = captureOut(t, func() {
		if rc := actGuestPing(); rc != 1 {
			t.Fatalf("hung agent rc=%d", rc)
		}
	})
	cli.outFmt = old
	if !strings.Contains(out, `"code":"agent_not_ready"`) {
		t.Fatalf("not-ready envelope: %s", out)
	}
	// AgentError (command-level refusal) classification.
	agentSock(t, func(req map[string]any) qgatest.Reply {
		return qgatest.Reply{Error: &qgatest.ErrorObj{
			Class: "CommandDisabled", Desc: "disabled by blacklist"}}
	})
	out = captureOut(t, func() {
		if rc := actGuestPing(); rc != 1 {
			t.Fatalf("refused rc=%d", rc)
		}
	})
	if !strings.Contains(out, "refused the command") {
		t.Fatalf("agent error text: %s", out)
	}
}

// captureOut wraps the shared stdout capture for act-function tests.
func captureOut(t *testing.T, fn func()) string {
	t.Helper()
	return qetest.CaptureStdout(t, fn)
}

// ---------- dispatch, classifier, ctx, status probe ----------

func TestDispatchGuest(t *testing.T) {
	for _, act := range []string{"guest_ping", "guest_info", "guest_exec",
		"guest_push", "guest_pull", "guest_shutdown", "guest_reboot",
		"guest_halt", "guest_fsfreeze", "guest_ip"} {
		if dispatchGuest(act) == nil {
			t.Fatalf("%s has no handler", act)
		}
	}
	if dispatchGuest("nope") != nil {
		t.Fatal("unknown action must not dispatch")
	}
}

func TestGuestFailClassify(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		// QE-361/362: the socket-missing text branches on VM state —
		// in this harness no VM runs, so the guest-off branch wins.
		{fmt.Errorf("%w", qga.ErrSocketMissing), "the VM is stopped"},
		{fmt.Errorf("dial: %w", qga.ErrAgentUnreachable), "channel unreachable"},
		{fmt.Errorf("%w", qga.ErrAgentNotReady), "not responding"},
		{fmt.Errorf("%w", qga.ErrTimeout), "timed out"},
		{fmt.Errorf("%w", qga.ErrAgentGone), "dropped mid-command"},
		{&qga.AgentError{Class: "Blocked", Desc: "off"}, "refused the command"},
		{fmt.Errorf("%w", qga.ErrBadResponse), "invalid guest-agent reply"},
		{fmt.Errorf("%w", qga.ErrMessageTooBig), "invalid guest-agent reply"},
		{errors.New("odd"), "odd"},
	} {
		out := captureOut(t, func() {
			if rc := guestFail("guest x", tc.err); rc != 1 {
				t.Fatal("guestFail must report 1")
			}
		})
		if !strings.Contains(out, tc.want) {
			t.Fatalf("%v -> %q (want %q)", tc.err, out, tc.want)
		}
	}
	old := cli.outFmt
	cli.outFmt = "json"
	defer func() { cli.outFmt = old }()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w", qga.ErrSocketMissing), "channel_missing"},
		{fmt.Errorf("%w", qga.ErrAgentUnreachable), "channel_unreachable"},
		{fmt.Errorf("%w", qga.ErrAgentNotReady), "agent_not_ready"},
		{fmt.Errorf("%w", qga.ErrTimeout), "timeout"},
		{fmt.Errorf("%w", qga.ErrAgentGone), "connection_lost"},
		{&qga.AgentError{Class: "Blocked", Desc: "off"}, "agent_error:Blocked"},
		{fmt.Errorf("%w", qga.ErrBadResponse), "invalid_response"},
		{fmt.Errorf("%w", qga.ErrMessageTooBig), "invalid_response"},
		{errors.New("odd"), "guest_error"},
	} {
		out := captureOut(t, func() { guestEmitErr("guest.x", "guest x", tc.err) })
		if !strings.Contains(out, `"code":"`+tc.want+`"`) {
			t.Fatalf("%v -> %s (want code %s)", tc.err, out, tc.want)
		}
	}
}

func TestGuestCtxAndStatusProbe(t *testing.T) {
	ctx, cancel := guestCtx(0)
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("guestCtx(0) must apply the default deadline")
	}
	cancel()
	// QE-361/362: guestStatusInfo always returns the agentState
	// vocabulary — the probe is what must not happen. A stopped VM
	// yields agentState "off" without dialing; a running VM without
	// the socket yields "no-channel", again without dialing.
	mkLayout(t, "si")
	out := guestStatusInfo()
	if out == nil || out["agentState"] != "off" || out["agent"] != false {
		t.Fatalf("stopped VM must not probe the agent: %+v", out)
	}
	if _, probed := out["ipv4"]; probed {
		t.Fatalf("stopped VM must not collect addresses: %+v", out)
	}
	guestVM(t)
	out = guestStatusInfo()
	if out == nil || out["agentState"] != "no-channel" || out["agent"] != false {
		t.Fatalf("missing agent socket must not probe: %+v", out)
	}
	agentSock(t, qgatest.Static(map[string]any{
		"guest-info": map[string]any{"version": "1.2.3"},
		"guest-network-get-interfaces": []any{
			map[string]any{"name": "eth0", "ip-addresses": []any{
				map[string]any{"ip-address": "10.2.3.4", "ip-address-type": "ipv4"}}}},
	}))
	out = guestStatusInfo()
	if out == nil || out["agent"] != true || out["agentVersion"] != "1.2.3" {
		t.Fatalf("status probe: %+v", out)
	}
	v4, _ := out["ipv4"].([]string)
	if len(v4) != 1 || v4[0] != "10.2.3.4" {
		t.Fatalf("status ipv4: %v", out["ipv4"])
	}
	// Partial probe: net answers, info refused → agent:false row.
	agentSock(t, func(req map[string]any) qgatest.Reply {
		if req["execute"] == "guest-info" {
			return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "X", Desc: "y"}}
		}
		return qgatest.Reply{Return: []any{}}
	})
	out = guestStatusInfo()
	if out == nil || out["agent"] != false {
		t.Fatalf("partial probe: %+v", out)
	}
	// Both calls refused → nil (status must never stall on a dead agent).
	agentSock(t, func(req map[string]any) qgatest.Reply {
		return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "X", Desc: "y"}}
	})
	// Both calls refused → the agent state degrades to absent-in-
	// running-guest, still without stalling status on a dead agent.
	if out := guestStatusInfo(); out == nil || out["agent"] != false || out["agentState"] != "absent" {
		t.Fatalf("all-refused probe: %+v", out)
	}
}

// ---------- exec paths ----------

// guestSizeValue must reject sizes that overflow int64 — the
// multiply used to wrap, so "17179869185G" became 1 GiB silently.
func TestGuestSizeValueOverflow(t *testing.T) {
	for _, in := range []string{"17179869185G", "4611686018427387904G"} {
		if n, err := guestSizeValue(in); err == nil {
			t.Fatalf("guestSizeValue(%q) = %d, nil — overflow must error", in, n)
		}
	}
	if n, err := guestSizeValue("3M"); err != nil || n != 3<<20 {
		t.Fatalf("guestSizeValue(3M) = %d,%v", n, err)
	}
}
