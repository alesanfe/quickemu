// qe122_qmp_wire_test.go — QE-122: extended fake QMP/QGA wire tests.
// In-process unix-socket fakes answer real protocol so the shipped
// binaries (quickemu-qmp execute, quickemu guest) run end-to-end.
package qespec

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// specFakeQMP: greeting + caps, then scripted replies keyed on
// "execute"; an async WATCHDOG event precedes every reply (the client
// must skip it).
func specFakeQMP(t *testing.T, replies map[string]map[string]any, log *os.File) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "t.qmp")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				w := bufio.NewWriter(c)
				w.WriteString(`{"QMP":{"version":{"qemu":{"major":8}},"capabilities":[]}}` + "\n")
				w.Flush()
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					var req map[string]any
					if json.Unmarshal([]byte(line), &req) != nil {
						continue
					}
					ex, _ := req["execute"].(string)
					if log != nil && ex != "qmp_capabilities" {
						log.WriteString(line)
					}
					w.WriteString(`{"event":"WATCHDOG","timestamp":{"seconds":1,"microseconds":0}}` + "\n")
					if rep, ok := replies[ex]; ok {
						b, _ := json.Marshal(rep)
						w.Write(b)
						w.WriteString("\n")
					} else {
						w.WriteString(`{"return":{}}` + "\n")
					}
					w.Flush()
				}
			}(c)
		}
	}()
	return sock
}

func TestFakeQMPWire(t *testing.T) {
	logF, _ := os.CreateTemp("", "qmp-calls-*.log")
	defer os.Remove(logF.Name())
	defer logF.Close()
	sock := specFakeQMP(t, map[string]map[string]any{
		"query-status":           {"return": map[string]any{"status": "running"}},
		"human-monitor-command":  {"return": "VM m1 saved"},
		"block-dirty-bitmap-add": {"return": map[string]any{}},
	}, logF)
	// allowlisted: query-status surfaces the reply.
	r := Run(t, "quickemu-qmp", nil, "execute", "--socket", sock,
		"--command", `{"execute":"query-status"}`)
	if r.Failed() || !strings.Contains(r.Stdout, "running") {
		t.Fatalf("query-status: %d %s", r.Code, r.Combined())
	}
	// QE-021 path: human-monitor-command is allowlisted — savevm
	// text comes back.
	r = Run(t, "quickemu-qmp", nil, "execute", "--socket", sock,
		"--command", `{"execute":"human-monitor-command","arguments":{"command-line":"savevm m1"}}`)
	if r.Failed() || !strings.Contains(r.Stdout, "VM m1 saved") {
		t.Fatalf("savevm: %d %s", r.Code, r.Combined())
	}
	// QE-102 path: block-dirty-bitmap-* prefix allowed.
	r = Run(t, "quickemu-qmp", nil, "execute", "--socket", sock,
		"--command", `{"execute":"block-dirty-bitmap-add","arguments":{"node":"SystemDisk","name":"qe-incr"}}`)
	if r.Failed() {
		t.Fatalf("bitmap-add: %d %s", r.Code, r.Combined())
	}
	// Non-allowlisted refused client-side (never reaches the fake).
	r = Run(t, "quickemu-qmp", nil, "execute", "--socket", sock,
		"--command", `{"execute":"migrate-incoming"}`)
	if r.OK() {
		t.Fatal("non-allowlisted command passed")
	}
	time.Sleep(100 * time.Millisecond)
	b, _ := os.ReadFile(logF.Name())
	if strings.Contains(string(b), "migrate-incoming") {
		t.Fatal("refused command reached the server")
	}
	if !strings.Contains(string(b), "savevm m1") ||
		!strings.Contains(string(b), "qe-incr") {
		t.Fatalf("server missed commands: %s", b)
	}
}

func bytes2(b []byte) []byte {
	// Strip stray 0xFF sync sentinels an agent may emit mid-stream.
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c != 0xFF {
			out = append(out, c)
		}
	}
	return out
}

// ---------- hostile wire (QEM-023) ----------
//
// specHostileQMP accepts a single connection and runs [script] against
// it — the script writes raw bytes (valid frames, garbage, truncation,
// delays, early close) so the shipped client faces a genuinely hostile
// peer, not a well-formed fake. The listener stays up for the whole
// test so a client reconnect still reaches it.
func specHostileQMP(t *testing.T, script func(c net.Conn)) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "hostile.qmp")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				// Drain until the client closes (or a bounded deadline)
				// before closing: an instant close after the script can
				// RST the client's final write under load (EPIPE flake).
				defer func() {
					c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
					io.Copy(io.Discard, c)
					c.Close()
				}()
				script(c)
			}()
		}
	}()
	return sock
}

const qmpGreeting = `{"QMP":{"version":{"qemu":{"major":8}},"capabilities":[]}}` + "\n"

// qmpServedConn: greeting + capabilities reply, then hands the conn
// to fn for the command phase.
func qmpServedConn(fn func(c net.Conn, r *bufio.Reader)) func(net.Conn) {
	return func(c net.Conn) {
		w := bufio.NewWriter(c)
		w.WriteString(qmpGreeting)
		w.WriteString("{\"return\":{}}\n")
		w.Flush()
		fn(c, bufio.NewReader(c))
	}
}

func qmpExec(t *testing.T, sock string) Result {
	t.Helper()
	return Run(t, "quickemu-qmp", []RunOpt{Timeout(20 * time.Second)},
		"execute", "--socket", sock,
		"--command", `{"execute":"query-status"}`, "--timeout", "2s")
}

func TestQMPWireGarbageGreeting(t *testing.T) {
	sock := specHostileQMP(t, func(c net.Conn) {
		// Non-JSON noise then EOF — the client must fail the greeting
		// with a defined error, not hang or accept garbage.
		c.Write([]byte("this is not json\n{\"broken\":\n"))
	})
	r := qmpExec(t, sock)
	if r.OK() {
		t.Fatal("garbage greeting accepted")
	}
	r.Contains(t, "QMP_")
}

func TestQMPWireSilentPeer(t *testing.T) {
	sock := specHostileQMP(t, func(c net.Conn) {
		// Accept and hold — no greeting ever arrives; the client's
		// deadline must bound the wait.
		time.Sleep(10 * time.Second)
	})
	start := time.Now()
	r := qmpExec(t, sock)
	if r.OK() {
		t.Fatal("silent peer accepted")
	}
	r.Contains(t, "QMP_")
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("silent peer was not bounded by the deadline: %v", elapsed)
	}
}

func TestQMPWireIncompleteHandshake(t *testing.T) {
	sock := specHostileQMP(t, func(c net.Conn) {
		// Greeting lands, then the peer dies before the
		// qmp_capabilities reply — a defined handshake failure.
		c.Write([]byte(qmpGreeting))
		time.Sleep(50 * time.Millisecond)
	})
	r := qmpExec(t, sock)
	if r.OK() {
		t.Fatal("incomplete handshake accepted")
	}
	r.Contains(t, "QMP_")
}

func TestQMPWireTruncatedFrame(t *testing.T) {
	sock := specHostileQMP(t, qmpServedConn(func(c net.Conn, r *bufio.Reader) {
		// Answer the command with a half-written JSON frame and hold —
		// the read deadline must fire instead of blocking forever.
		if _, err := r.ReadString('\n'); err != nil {
			return
		}
		c.Write([]byte(`{"return":{"status":"run`))
		time.Sleep(10 * time.Second)
	}))
	start := time.Now()
	r := qmpExec(t, sock)
	if r.OK() {
		t.Fatal("truncated frame accepted")
	}
	r.Contains(t, "QMP_")
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("truncated frame not bounded: %v", elapsed)
	}
}

func TestQMPWireAbruptClose(t *testing.T) {
	sock := specHostileQMP(t, qmpServedConn(func(c net.Conn, r *bufio.Reader) {
		// Read the command then slam the connection shut — the client
		// sees EOF mid-reply.
		r.ReadString('\n')
	}))
	r := qmpExec(t, sock)
	if r.OK() {
		t.Fatal("abrupt close accepted")
	}
	r.Contains(t, "QMP_")
}

func TestQMPWireGarbageThenValid(t *testing.T) {
	sock := specHostileQMP(t, qmpServedConn(func(c net.Conn, r *bufio.Reader) {
		// Non-JSON lines interleaved before the real reply — the
		// client skips them (readMsg tolerates garbage) and still
		// correlates the response.
		r.ReadString('\n')
		w := bufio.NewWriter(c)
		w.WriteString("garbage line\n")
		w.WriteString(`{"id":"stale-1","return":{"status":"old"}}` + "\n")
		w.WriteString(`{"return":{"status":"running"}}` + "\n")
		w.Flush()
	}))
	r := qmpExec(t, sock)
	if r.Failed() {
		t.Fatalf("garbage-then-valid refused: %d %s", r.Code, r.Combined())
	}
	r.Contains(t, "running")
}

func TestQMPWireStaleIdSkipped(t *testing.T) {
	sock := specHostileQMP(t, qmpServedConn(func(c net.Conn, r *bufio.Reader) {
		// A reply bearing a foreign correlation id must be skipped,
		// not mistaken for ours — then the real reply lands.
		r.ReadString('\n')
		w := bufio.NewWriter(c)
		w.WriteString(`{"id":"qe-999","return":{"status":"wrong"}}` + "\n")
		w.WriteString(`{"return":{"status":"running"}}` + "\n")
		w.Flush()
	}))
	r := qmpExec(t, sock)
	if r.Failed() {
		t.Fatalf("stale-id reply broke correlation: %d %s", r.Code, r.Combined())
	}
	if strings.Contains(r.Stdout, "wrong") {
		t.Fatalf("stale reply was consumed as ours: %s", r.Stdout)
	}
	r.Contains(t, "running")
}

func TestQMPWireLargeReply(t *testing.T) {
	big := strings.Repeat("x", 512*1024)
	sock := specHostileQMP(t, qmpServedConn(func(c net.Conn, r *bufio.Reader) {
		r.ReadString('\n')
		w := bufio.NewWriter(c)
		w.WriteString(`{"return":{"blob":"` + big + `"}}` + "\n")
		w.Flush()
	}))
	r := qmpExec(t, sock)
	if r.Failed() {
		t.Fatalf("512KiB reply refused: %d %.200s", r.Code, r.Combined())
	}
}

func TestQMPWireErrorReply(t *testing.T) {
	sock := specHostileQMP(t, qmpServedConn(func(c net.Conn, r *bufio.Reader) {
		r.ReadString('\n')
		w := bufio.NewWriter(c)
		w.WriteString(`{"error":{"class":"CommandNotFound","desc":"no such command"}}` + "\n")
		w.Flush()
	}))
	r := qmpExec(t, sock)
	if r.OK() {
		t.Fatal("QMP error reply treated as success")
	}
	r.Contains(t, "QMP_")
}

func TestQMPWireReconnect(t *testing.T) {
	// No listener at dial time; one appears inside the client's
	// single-reconnect window (200ms) — the execute must recover.
	sock := filepath.Join(t.TempDir(), "late.qmp")
	go func() {
		time.Sleep(100 * time.Millisecond)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			return
		}
		defer ln.Close()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go qmpServedConn(func(c net.Conn, r *bufio.Reader) {
				r.ReadString('\n')
				w := bufio.NewWriter(c)
				w.WriteString(`{"return":{"status":"running"}}` + "\n")
				w.Flush()
			})(c)
		}
	}()
	time.Sleep(10 * time.Millisecond) // let the goroutine arm
	r := qmpExec(t, sock)
	if r.Failed() {
		t.Fatalf("reconnect window missed: %d %s", r.Code, r.Combined())
	}
	r.Contains(t, "running")
}

func TestQGAWireGarbageStream(t *testing.T) {
	// The guest-agent channel must survive the same hostile inputs —
	// here a peer that answers with non-JSON noise then EOF.
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "vm"), 0o755)
	conf := filepath.Join(dir, "vm.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o644)
	SpawnFakeVM(t, filepath.Join(dir, "vm"), "vm")
	sock := filepath.Join(dir, "vm", "vm-agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				// Answer every client message with garbage, then hang
				// — the agent client's own deadline bounds the wait.
				r := bufio.NewReader(c)
				for {
					if _, err := r.ReadBytes('\n'); err != nil {
						return
					}
					c.Write([]byte("not json at all\n"))
				}
			}(c)
		}
	}()
	r := Run(t, "quickemu", []RunOpt{Timeout(30 * time.Second)},
		"guest", "ping", "--vm", conf)
	if r.OK() {
		t.Fatal("garbage agent stream reported alive")
	}
}

func TestFakeQGAWireGuestPing(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "vm"), 0o755)
	conf := filepath.Join(dir, "vm.conf")
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o644)
	// guest ping requires a running VM — fake one (live sleep named
	// after the VM + pidfile in the vm dir).
	SpawnFakeVM(t, filepath.Join(dir, "vm"), "vm")
	// The agent socket must live at <vmdir>/<vm>-agent.sock.
	sock := filepath.Join(dir, "vm", "vm-agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadBytes('\n')
					if err != nil {
						return
					}
					var req map[string]any
					if json.Unmarshal(bytes2(line), &req) != nil {
						continue
					}
					ex, _ := req["execute"].(string)
					var resp []byte
					switch ex {
					case "guest-sync-delimited":
						var id any
						if a, ok := req["arguments"].(map[string]any); ok {
							id = a["id"]
						}
						resp, _ = json.Marshal(map[string]any{"return": id})
						c.Write(append([]byte{0xFF}, append(resp, '\n')...))
						continue
					case "guest-ping":
						resp, _ = json.Marshal(map[string]any{"return": map[string]any{}, "id": req["id"]})
					case "guest-get-osinfo":
						resp, _ = json.Marshal(map[string]any{"return": map[string]any{
							"pretty-name": "FakeGuestOS 1.0", "name": "fake"}, "id": req["id"]})
					default:
						resp, _ = json.Marshal(map[string]any{"return": map[string]any{}, "id": req["id"]})
					}
					c.Write(append(resp, '\n'))
				}
			}(c)
		}
	}()
	r := Run(t, "quickemu", nil, "guest", "ping", "--vm", conf)
	if r.Failed() || !strings.Contains(r.Stdout, "alive") && !strings.Contains(r.Combined(), "alive") {
		t.Fatalf("guest ping: %d %s", r.Code, r.Combined())
	}
}
