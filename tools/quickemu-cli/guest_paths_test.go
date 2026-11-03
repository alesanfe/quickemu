package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qga "github.com/alesanfe/quickemu/tools/quickemu-qga"
	"github.com/alesanfe/quickemu/tools/quickemu-qga/qgatest"
)

func TestGuestExecPaths(t *testing.T) {
	guestVM(t)
	// Empty argv never reaches the dial.
	guestVerbState.exec = guestExecOpts{}
	if rc := actGuestExec(); rc != 1 {
		t.Fatal("empty argv must fail")
	}
	srv := agentSock(t, func(req map[string]any) qgatest.Reply {
		switch req["execute"] {
		case "guest-exec":
			args := req["arguments"].(map[string]any)
			if args["path"] != "/bin/sh" {
				return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "E", Desc: "want /bin/sh"}}
			}
			env, _ := args["env"].([]any)
			var hasA, hasPath bool
			for _, e := range env {
				if e == "A=1" {
					hasA = true
				}
				if s, _ := e.(string); strings.HasPrefix(s, "PATH=") {
					hasPath = true
				}
			}
			if !hasA || !hasPath {
				return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "E", Desc: "env merge failed"}}
			}
			return qgatest.Reply{Return: map[string]any{"pid": 7}}
		case "guest-exec-status":
			return qgatest.Reply{Return: map[string]any{
				"exited": true, "exitcode": 0}}
		}
		return qgatest.Reply{Return: map[string]any{}}
	})
	// --shell wraps in /bin/sh -c; --env layers over the default PATH.
	guestVerbState.exec = guestExecOpts{argv: []string{"echo hi"}, shell: true,
		env: []string{"A=1"}, timeout: 5 * time.Second}
	if rc := actGuestExec(); rc != 0 {
		t.Fatalf("shell exec rc=%d", rc)
	}
	// JSON envelope reports the exited process.
	old := outFmt
	outFmt = "json"
	out := captureOut(t, func() {
		if rc := actGuestExec(); rc != 0 {
			t.Fatalf("json exec rc=%d", rc)
		}
	})
	outFmt = old
	if !strings.Contains(out, `"success":true`) || !strings.Contains(out, `"exitCode":0`) {
		t.Fatalf("exec envelope: %s", out)
	}
	srv.Close()
	// Signal death → 128+sig.
	agentSock(t, qgatest.Static(map[string]any{
		"guest-exec":        map[string]any{"pid": 9},
		"guest-exec-status": map[string]any{"exited": true, "signal": 9},
	}))
	guestVerbState.exec = guestExecOpts{argv: []string{"x"}, timeout: 5 * time.Second}
	if rc := actGuestExec(); rc != 128+9 {
		t.Fatalf("signal exec rc=%d", rc)
	}
	// Exited without an exitcode → generic failure.
	agentSock(t, qgatest.Static(map[string]any{
		"guest-exec":        map[string]any{"pid": 9},
		"guest-exec-status": map[string]any{"exited": true},
	}))
	if rc := actGuestExec(); rc != 1 {
		t.Fatalf("no-exitcode exec rc=%d", rc)
	}
	// Status poll refuses mid-wait: partial result + error — text
	// prints captured output then classifies; JSON emits exec_failed.
	agentSock(t, func(req map[string]any) qgatest.Reply {
		if req["execute"] == "guest-exec-status" {
			return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "Poll", Desc: "refused"}}
		}
		return qgatest.Reply{Return: map[string]any{"pid": 5}}
	})
	guestVerbState.exec.argv = []string{"x"}
	out = captureOut(t, func() {
		if rc := actGuestExec(); rc != 1 {
			t.Fatalf("poll-error exec rc=%d", rc)
		}
	})
	if !strings.Contains(out, "refused the command") {
		t.Fatalf("poll-error out: %s", out)
	}
	outFmt = "json"
	out = captureOut(t, func() {
		if rc := actGuestExec(); rc != 1 {
			t.Fatalf("poll-error json rc=%d", rc)
		}
	})
	outFmt = old
	if !strings.Contains(out, `"code":"exec_failed"`) {
		t.Fatalf("poll-error envelope: %s", out)
	}
	// A guest process that never exits hits the caller deadline:
	// partial output still lands, rc 1.
	agentSock(t, qgatest.Static(map[string]any{
		"guest-exec": map[string]any{"pid": 3},
		"guest-exec-status": map[string]any{
			"out-data": base64.StdEncoding.EncodeToString([]byte("tick"))},
	}))
	guestVerbState.exec = guestExecOpts{argv: []string{"x"}, timeout: 300 * time.Millisecond}
	out = captureOut(t, func() {
		if rc := actGuestExec(); rc != 1 {
			t.Fatalf("hung exec rc=%d", rc)
		}
	})
	if !strings.Contains(out, "tick") || !strings.Contains(out, "timed out") {
		t.Fatalf("hung exec out: %s", out)
	}
	// guest-exec itself refused → the res==nil emit path.
	agentSock(t, func(req map[string]any) qgatest.Reply {
		return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "Exec", Desc: "disabled"}}
	})
	out = captureOut(t, func() {
		if rc := actGuestExec(); rc != 1 {
			t.Fatalf("exec-refused rc=%d", rc)
		}
	})
	if !strings.Contains(out, "refused the command") {
		t.Fatalf("exec-refused out: %s", out)
	}
}

// ---------- ip extras ----------

func TestGuestIPMore(t *testing.T) {
	// Stopped VM refuses before dialing.
	mkLayout(t, "ip2")
	guestVerbState.ip = guestIPOpts{}
	if rc := actGuestIP(); rc != 1 {
		t.Fatal("stopped VM ip must fail")
	}
	guestVM(t)
	// Agent refusal classifies through guestEmitErr.
	agentSock(t, func(req map[string]any) qgatest.Reply {
		return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "Net", Desc: "denied"}}
	})
	if rc := actGuestIP(); rc != 1 {
		t.Fatal("agent refusal must fail")
	}
	// Only unusable ifaces → the friendly empty state.
	agentSock(t, qgatest.Static(map[string]any{
		"guest-network-get-interfaces": []any{
			map[string]any{"name": "lo", "ip-addresses": []any{
				map[string]any{"ip-address": "127.0.0.1", "ip-address-type": "ipv4"}}},
			map[string]any{"name": "br0", "ip-addresses": []any{
				map[string]any{"ip-address": "10.1.1.1", "ip-address-type": "ipv4"}}}},
	}))
	out := captureOut(t, func() {
		if rc := actGuestIP(); rc != 0 {
			t.Fatalf("empty ip rc=%d", rc)
		}
	})
	if !strings.Contains(out, "no usable guest addresses") {
		t.Fatalf("empty ip out: %s", out)
	}
	// -4 -6 together prints both families (--iface pins eth0 so the
	// memoized empty reply from the previous call is bypassed).
	agentSock(t, qgatest.Static(map[string]any{
		"guest-network-get-interfaces": []any{
			map[string]any{"name": "eth0", "ip-addresses": []any{
				map[string]any{"ip-address": "10.5.5.5", "ip-address-type": "ipv4"},
				map[string]any{"ip-address": "fd00::55", "ip-address-type": "ipv6"}}}},
	}))
	guestVerbState.ip = guestIPOpts{iface: "eth0", v4: true, v6: true}
	out = captureOut(t, func() {
		if rc := actGuestIP(); rc != 0 {
			t.Fatalf("dual ip rc=%d", rc)
		}
	})
	guestVerbState.ip = guestIPOpts{}
	if !strings.Contains(out, "10.5.5.5") || !strings.Contains(out, "fd00::55") {
		t.Fatalf("dual out: %s", out)
	}
}

// ---------- xfer guards / verify / force ----------

// guestFSHandler is a tiny in-memory guest filesystem for xfer tests:
// file handles map to "<path>|<mode>" so read/write resolve the path.
func guestFSHandler(store map[string][]byte) qgatest.Handler {
	handles := map[float64]string{}
	next := 0.0
	return func(req map[string]any) qgatest.Reply {
		args, _ := req["arguments"].(map[string]any)
		switch req["execute"] {
		case "guest-file-open":
			next++
			handles[next] = args["path"].(string) + "|" + args["mode"].(string)
			return qgatest.Reply{Return: next}
		case "guest-file-write":
			b, _ := base64.StdEncoding.DecodeString(args["buf-b64"].(string))
			p := strings.SplitN(handles[args["handle"].(float64)], "|", 2)[0]
			store[p] = append(store[p], b...)
			return qgatest.Reply{Return: map[string]any{"count": len(b)}}
		case "guest-file-read":
			p := strings.SplitN(handles[args["handle"].(float64)], "|", 2)[0]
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
	}
}

func TestGuestXferGuards(t *testing.T) {
	dir, _ := guestVM(t)
	// Local-side guards refuse before the agent is even dialled.
	guestVerbState.xfer = guestXferOpts{src: filepath.Join(dir, "nope"),
		dst: "/tmp/x", maxSize: 1 << 20}
	if rc := actGuestXfer(true); rc != 1 {
		t.Fatal("missing src must fail")
	}
	guestVerbState.xfer = guestXferOpts{src: dir, dst: "/tmp/x", maxSize: 1 << 20}
	if rc := actGuestXfer(true); rc != 1 {
		t.Fatal("dir src must fail")
	}
	big := filepath.Join(dir, "big.bin")
	os.WriteFile(big, make([]byte, 64), 0o600)
	guestVerbState.xfer = guestXferOpts{src: big, dst: "/tmp/x", maxSize: 8}
	if rc := actGuestXfer(true); rc != 1 {
		t.Fatal("oversize src must fail")
	}
	// Agent-side refusal classifies through guestEmitErr.
	local := filepath.Join(dir, "ok.bin")
	os.WriteFile(local, []byte("x"), 0o600)
	agentSock(t, func(req map[string]any) qgatest.Reply {
		return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "IOError", Desc: "denied"}}
	})
	guestVerbState.xfer = guestXferOpts{src: local, dst: "/tmp/x", maxSize: 1 << 20}
	if rc := actGuestXfer(true); rc != 1 {
		t.Fatal("agent refusal must fail")
	}
}

func TestGuestXferVerifyForceJSON(t *testing.T) {
	dir, _ := guestVM(t)
	local := filepath.Join(dir, "v.bin")
	os.WriteFile(local, []byte("verify-me"), 0o600)
	store := map[string][]byte{}
	srv := agentSock(t, guestFSHandler(store))
	_ = srv
	// --verify re-reads the remote copy and compares the hash.
	guestVerbState.xfer = guestXferOpts{src: local, dst: "/tmp/v.bin",
		verify: true, maxSize: 1 << 20}
	out := captureOut(t, func() {
		if rc := actGuestXfer(true); rc != 0 {
			t.Fatalf("verify push rc=%d", rc)
		}
	})
	if !strings.Contains(out, "verified") {
		t.Fatalf("verify out: %s", out)
	}
	// A tampered remote copy refuses the transfer.
	store["/tmp/v.bin"] = []byte("tampered")
	if rc := actGuestXfer(true); rc != 1 {
		t.Fatal("tampered remote must fail verify")
	}
	// pull --force over an existing file + the JSON envelope.
	dst := filepath.Join(dir, "out.bin")
	os.WriteFile(dst, []byte("old"), 0o600)
	guestVerbState.xfer = guestXferOpts{src: "/tmp/v.bin", dst: dst,
		force: true, maxSize: 1 << 20}
	old := outFmt
	outFmt = "json"
	out = captureOut(t, func() {
		if rc := actGuestXfer(false); rc != 0 {
			t.Fatalf("force pull rc=%d", rc)
		}
	})
	outFmt = old
	if !strings.Contains(out, `"success":true`) || !strings.Contains(out, `"sha256"`) {
		t.Fatalf("pull envelope: %s", out)
	}
	if b, _ := os.ReadFile(dst); string(b) != "tamperedverify-me" {
		t.Fatalf("force-pull wrote %q", b)
	}
}

// ---------- power wait / force ----------

func TestGuestPowerWaitForce(t *testing.T) {
	stubTools(t)
	// Not running at all → the early gate, no agent contact.
	mkLayout(t, "pw0")
	guestVerbState.power = guestPowerOpts{}
	if rc := actGuestPower(qga.ShutdownPowerdown); rc != 1 {
		t.Fatal("stopped VM power must fail")
	}
	guestVM(t)
	monSock(t, "-qmp.socket")
	// Agent refuses → warn + ACPI fallback through the live qmp sock
	// (halt rides the same system_powerdown path).
	agentSock(t, func(req map[string]any) qgatest.Reply {
		if req["execute"] == "guest-shutdown" {
			return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "P", Desc: "nope"}}
		}
		return qgatest.Reply{Return: map[string]any{}}
	})
	guestVerbState.power = guestPowerOpts{noWait: true, timeout: time.Second}
	if rc := actGuestPower(qga.ShutdownHalt); rc != 0 {
		t.Fatalf("acpi halt rc=%d", rc)
	}
	// Graceful ACK, then the VM actually leaves running mid-wait —
	// the JSON envelope reports via:qga.
	agentSock(t, qgatest.Static(map[string]any{}))
	old := outFmt
	outFmt = "json"
	guestVerbState.power = guestPowerOpts{timeout: 5 * time.Second}
	out := captureOut(t, func() {
		done := make(chan int, 1)
		go func() { done <- actGuestPower(qga.ShutdownPowerdown) }()
		time.Sleep(300 * time.Millisecond)
		os.Remove(pidPath())
		select {
		case rc := <-done:
			if rc != 0 {
				t.Fatalf("waited shutdown rc=%d", rc)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("waited shutdown hung")
		}
	})
	outFmt = old
	if !strings.Contains(out, `"via":"qga"`) {
		t.Fatalf("waited envelope: %s", out)
	}
}

func TestGuestPowerWaitTimeout(t *testing.T) {
	stubTools(t)
	guestVM(t)
	agentSock(t, qgatest.Static(map[string]any{}))
	// The request lands but the VM never leaves running → guidance.
	guestVerbState.power = guestPowerOpts{timeout: 400 * time.Millisecond}
	out := captureOut(t, func() {
		if rc := actGuestPower(qga.ShutdownPowerdown); rc != 1 {
			t.Fatalf("linger shutdown rc=%d", rc)
		}
	})
	if !strings.Contains(out, "still running") {
		t.Fatalf("linger out: %s", out)
	}
}

func TestGuestPowerForceKill(t *testing.T) {
	stubTools(t)
	guestVM(t)
	// No agent, no monitor channel: --force escalates straight to the
	// hard-stop path (monitor quit → SIGKILL as last resort).
	guestVerbState.power = guestPowerOpts{force: true, timeout: 400 * time.Millisecond}
	out := captureOut(t, func() {
		if rc := actGuestPower(qga.ShutdownPowerdown); rc != 0 {
			t.Fatalf("forced shutdown rc=%d", rc)
		}
	})
	if !strings.Contains(out, "forced") {
		t.Fatalf("force out: %s", out)
	}
}

// ---------- fsfreeze JSON + ping envelope ----------

func TestGuestFSFreezeJSON(t *testing.T) {
	guestVM(t)
	agentSock(t, qgatest.Static(map[string]any{
		"guest-fsfreeze-status": "frozen",
		"guest-fsfreeze-freeze": float64(2),
		"guest-fsfreeze-thaw":   float64(2),
	}))
	old := outFmt
	outFmt = "json"
	defer func() { outFmt = old }()
	guestVerbState.freeze = guestFreezeOpts{sub: "status"}
	out := captureOut(t, func() {
		if rc := actGuestFSFreeze(); rc != 0 {
			t.Fatalf("json status rc=%d", rc)
		}
	})
	if !strings.Contains(out, `"state":"frozen"`) {
		t.Fatalf("json status: %s", out)
	}
	guestVerbState.freeze = guestFreezeOpts{sub: "freeze"}
	out = captureOut(t, func() {
		if rc := actGuestFSFreeze(); rc != 0 {
			t.Fatalf("json freeze rc=%d", rc)
		}
	})
	if !strings.Contains(out, `"filesystems":2`) {
		t.Fatalf("json freeze: %s", out)
	}
	guestVerbState.freeze = guestFreezeOpts{sub: "freeze", hold: 20 * time.Millisecond}
	out = captureOut(t, func() {
		if rc := actGuestFSFreeze(); rc != 0 {
			t.Fatalf("json hold rc=%d", rc)
		}
	})
	if !strings.Contains(out, `"hold":"20ms"`) {
		t.Fatalf("json hold: %s", out)
	}
	guestVerbState.freeze = guestFreezeOpts{sub: "thaw"}
	out = captureOut(t, func() {
		if rc := actGuestFSFreeze(); rc != 0 {
			t.Fatalf("json thaw rc=%d", rc)
		}
	})
	if !strings.Contains(out, `"state":"thawed"`) {
		t.Fatalf("json thaw: %s", out)
	}
	// Agent-side refusal → classified envelope.
	agentSock(t, func(req map[string]any) qgatest.Reply {
		return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "FS", Desc: "busy"}}
	})
	guestVerbState.freeze = guestFreezeOpts{sub: "status"}
	out = captureOut(t, func() {
		if rc := actGuestFSFreeze(); rc != 1 {
			t.Fatalf("fsfreeze err rc=%d", rc)
		}
	})
	if !strings.Contains(out, `"code":"agent_error:FS"`) {
		t.Fatalf("fsfreeze err envelope: %s", out)
	}
}

func TestGuestPingJSON(t *testing.T) {
	guestVM(t)
	agentSock(t, qgatest.Static(map[string]any{}))
	old := outFmt
	outFmt = "json"
	out := captureOut(t, func() {
		if rc := actGuestPing(); rc != 0 {
			t.Fatalf("json ping rc=%d", rc)
		}
	})
	outFmt = old
	if !strings.Contains(out, `"alive":true`) {
		t.Fatalf("ping envelope: %s", out)
	}
	// A refused ping classifies like any other verb.
	agentSock(t, func(req map[string]any) qgatest.Reply {
		return qgatest.Reply{Error: &qgatest.ErrorObj{Class: "Ping", Desc: "no"}}
	})
	out = captureOut(t, func() {
		if rc := actGuestPing(); rc != 1 {
			t.Fatalf("refused ping rc=%d", rc)
		}
	})
	if !strings.Contains(out, "refused the command") {
		t.Fatalf("refused ping out: %s", out)
	}
}

// ---------- verb aliases / flag tails ----------

func TestGuestParseAliases(t *testing.T) {
	oldVM, oldFmt := vmConf, outFmt
	defer func() { vmConf, outFmt = oldVM, oldFmt }()
	guestReset()
	guestIntercept([]string{"guest", "status"})
	if actions[0] != "guest_info" {
		t.Fatalf("status alias: %v", actions)
	}
	guestReset()
	guestIntercept([]string{"guest", "run", "id"})
	if actions[0] != "guest_exec" || guestVerbState.exec.argv[0] != "id" {
		t.Fatalf("run alias: %+v", guestVerbState.exec)
	}
	guestReset()
	guestIntercept([]string{"guest", "get", "/g", "/l"})
	if actions[0] != "guest_pull" {
		t.Fatalf("get alias: %v", actions)
	}
	guestReset()
	guestIntercept([]string{"guest", "poweroff"})
	if actions[0] != "guest_shutdown" {
		t.Fatalf("poweroff alias: %v", actions)
	}
	guestReset()
	guestIntercept([]string{"guest", "halt"})
	if actions[0] != "guest_halt" {
		t.Fatalf("halt: %v", actions)
	}
	guestReset()
	guestIntercept([]string{"guest", "freeze", "thaw"})
	if actions[0] != "guest_fsfreeze" || guestVerbState.freeze.sub != "thaw" {
		t.Fatalf("freeze alias: %+v", guestVerbState.freeze)
	}
	guestReset()
	guestIntercept([]string{"guest", "fsfreeze"})
	if guestVerbState.freeze.sub != "status" {
		t.Fatalf("bare fsfreeze sub=%q", guestVerbState.freeze.sub)
	}
	guestReset()
	guestIntercept([]string{"ip", "--iface", "eth9", "-4", "--ipv6"})
	if guestVerbState.ip.iface != "eth9" || !guestVerbState.ip.v4 || !guestVerbState.ip.v6 {
		t.Fatalf("ip flags: %+v", guestVerbState.ip)
	}
	guestReset()
	// --format human normalises to text; json passes through.
	guestIntercept([]string{"guest", "ping", "--format", "human"})
	if outFmt != "text" {
		t.Fatalf("human normalisation: %q", outFmt)
	}
	guestReset()
	guestIntercept([]string{"guest", "ping", "--format", "json"})
	if outFmt != "json" {
		t.Fatalf("json fmt: %q", outFmt)
	}
	outFmt = oldFmt
	guestReset()
	// '--' keeps dashed argv literal; --unsafe drops the restricted
	// push default; --verify/--restricted set on pull.
	guestIntercept([]string{"guest", "exec", "--", "-x", "-y"})
	if len(guestVerbState.exec.argv) != 2 || guestVerbState.exec.argv[0] != "-x" {
		t.Fatalf("dash argv: %v", guestVerbState.exec.argv)
	}
	guestReset()
	guestIntercept([]string{"guest", "push", "a", "b", "--unsafe"})
	if guestVerbState.xfer.restricted {
		t.Fatal("--unsafe must clear restricted")
	}
	guestReset()
	guestIntercept([]string{"guest", "pull", "a", "b", "--unsafe", "--verify"})
	if guestVerbState.xfer.restricted || !guestVerbState.xfer.verify {
		t.Fatalf("pull unsafe+verify: %+v", guestVerbState.xfer)
	}
	guestReset()
	guestIntercept([]string{"guest", "shutdown", "--no-wait"})
	if !guestVerbState.power.noWait {
		t.Fatal("--no-wait")
	}
	guestReset()
}

func TestGuestParseErrors2(t *testing.T) {
	stubTools(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "g2.conf")
	os.WriteFile(conf, nil, 0o644)
	for _, tc := range []struct {
		name string
		args []string
		rc   int
	}{
		{"info-flag", []string{"guest", "info", "--bogus"}, 1},
		{"exec-noval", []string{"guest", "exec", "--env"}, 1},
		{"exec-badfmt", []string{"guest", "exec", "--format", "yaml", "x"}, 1},
		{"exec-badflag", []string{"guest", "exec", "--bogus", "x"}, 1},
		{"xfer-noval", []string{"guest", "push", "a", "b", "--max-size"}, 1},
		{"xfer-fmt", []string{"guest", "pull", "a", "b", "--format", "yaml"}, 1},
		{"xfer-flag", []string{"guest", "push", "a", "b", "--bogus"}, 1},
		{"power-badflag", []string{"guest", "shutdown", "--bogus"}, 1},
		{"power-noval", []string{"guest", "shutdown", "--timeout"}, 1},
		{"power-fmt", []string{"guest", "reboot", "--format", "yaml"}, 1},
		{"freeze-2pos", []string{"guest", "fsfreeze", "a", "b"}, 1},
		{"freeze-noval", []string{"guest", "fsfreeze", "freeze", "--hold"}, 1},
		{"freeze-badflag", []string{"guest", "fsfreeze", "--bogus"}, 1},
		{"freeze-fmt", []string{"guest", "fsfreeze", "status", "--format", "yaml"}, 1},
		{"ip-badflag", []string{"ip", "--bogus"}, 1},
		{"ip-noval", []string{"ip", "--iface"}, 1},
		{"ip-fmt", []string{"ip", "--format", "yaml"}, 1},
		{"shared-novm", []string{"guest", "ping", "--vm"}, 1},
		{"shared-nofmt", []string{"guest", "ping", "--format"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, rc := runMain(t, tc.args...)
			if rc != tc.rc {
				t.Fatalf("rc=%d want %d out=%s", rc, tc.rc, out)
			}
		})
	}
}
