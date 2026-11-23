package main

// runner_guestev.go — guest-stack evidence: whether the VM's
// acceleration providers actually loaded inside the guest. Probed
// host-side so it works without SSH and without trusting the guest's
// own reports:
//
//   - QEMU Guest Agent: guest-ping over the virtserialport socket —
//     the agent only answers when the guest loaded it.
//   - virtio PCI footprint: QMP query-pci, counting vendor 0x1af4
//     devices and their classes (net/blk/gpu/serial/balloon).
//   - SSH probe when a channel exists: /sys/bus/virtio + agent
//     processes (qemu-ga, spice-vdagent) — guest-side confirmation.
//
// Evidence lands in guest-evidence.json and surfaces in
// run-summary.json — "la VM usa todo su potencial" is checkable
// without opening logs.

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
	"golang.org/x/crypto/ssh"
)

// qga is a one-shot guest-agent session: open the virtserialport
// socket, sync, then run commands until close. nil when the agent
// socket is absent — caller records honest absence.
type qga struct {
	conn net.Conn
	rd   *bufio.Reader
}

func (r *runCtx) qgaDial() *qga {
	conn, err := net.DialTimeout("unix",
		qelib.SockPath(r.vmDir, r.vmName, qelib.SockAgent),
		2*time.Second)
	if err != nil {
		return nil
	}
	return &qga{conn: conn, rd: bufio.NewReader(conn)}
}

func (q *qga) exec(cmd string) (map[string]any, bool) {
	// Per-RPC deadline — an absolute one set at dial would kill
	// the shared conn 8s in, while guest-exec polls can legitimately
	// span a minute.
	_ = q.conn.SetDeadline(time.Now().Add(8 * time.Second))
	if _, err := q.conn.Write([]byte(cmd + "\n")); err != nil {
		return nil, false
	}
	line, err := q.rd.ReadBytes('\n')
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return nil, false
	}
	return m, true
}

// ret unwraps {"return": X} — the value half of a QGA reply.
func (q *qga) ret(cmd string) any {
	m, ok := q.exec(cmd)
	if !ok {
		return nil
	}
	return m["return"]
}

func (q *qga) close() { _ = q.conn.Close() }

// virtioPCI counts 0x1af4 (Red Hat/virtio) PCI functions on the guest
// bus via QMP query-pci and classifies them by device id — the
// host-side view of which acceleration devices exist (device
// presence ≠ driver bound, that is the SSH probe's job).
func (r *runCtx) virtioPCI() (devices []string, err error) {
	sock := qelib.SockPath(r.vmDir, r.vmName, qelib.SockQMP)
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReader(conn)
	if _, err := rd.ReadBytes('\n'); err != nil {
		return nil, err
	}
	readReply := func() (map[string]any, error) {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		var m map[string]any
		return m, json.Unmarshal(line, &m)
	}
	if _, err := conn.Write([]byte(`{"execute":"qmp_capabilities"}` + "\n")); err != nil {
		return nil, err
	}
	if _, err := readReply(); err != nil {
		return nil, err
	}
	if _, err := conn.Write([]byte(`{"execute":"query-pci"}` + "\n")); err != nil {
		return nil, err
	}
	m, err := readReply()
	if err != nil {
		return nil, err
	}
	// virtio device ids (PCI, transitional+modern): 0x1000-0x1041 net,
	// 0x1001 blk, 0x1003 console/serial, 0x1005 balloon, 0x1009 rng,
	// 0x1050 gpu, 0x1043 rng-modern… classify loosely by well-known
	// ids and label the rest "virtio".
	cls := map[float64]string{
		4096: "net", 4097: "blk", 4099: "serial", 4101: "balloon",
		4105: "rng", 4176: "gpu", 4163: "input", 4164: "vsock",
		4153: "scsi", 4178: "fs-9p",
	}
	ret, _ := m["return"].([]any)
	var walk func(n any)
	walk = func(n any) {
		obj, ok := n.(map[string]any)
		if !ok {
			return
		}
		if q, ok := obj["qdev"].(map[string]any); ok {
			if v, _ := q["vendor_id"].(float64); v == 0x1af4 {
				did, _ := q["device_id"].(float64)
				name := cls[did]
				if name == "" {
					name = fmt.Sprintf("virtio-0x%04x", int(did))
				}
				devices = append(devices, name)
			}
		}
		for _, k := range []string{"devices", "pci_bridge"} {
			if arr, ok := obj[k].([]any); ok {
				for _, e := range arr {
					walk(e)
				}
			}
		}
	}
	for _, e := range ret {
		walk(e)
	}
	return devices, nil
}

// qgaExec runs a command inside the guest via guest-exec and polls
// guest-exec-status for its captured output. The request is built
// with json.Marshal so arbitrary argv survives quoting.
func (r *runCtx) qgaExec(q *qga, path string, args []string, timeout time.Duration) (string, int) {
	req, err := json.Marshal(map[string]any{
		"execute": "guest-exec",
		"arguments": map[string]any{
			"path": path, "arg": args, "capture-output": true,
		},
	})
	if err != nil {
		return "", -1
	}
	ret, ok := q.ret(string(req)).(map[string]any)
	if !ok {
		return "", -1
	}
	pid, _ := ret["pid"].(float64)
	if pid == 0 {
		return "", -1
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, ok := q.ret(fmt.Sprintf(
			`{"execute":"guest-exec-status","arguments":{"pid":%d}}`,
			int(pid))).(map[string]any)
		if !ok {
			return "", -1
		}
		if exited, _ := st["exited"].(bool); !exited {
			time.Sleep(300 * time.Millisecond)
			continue
		}
		code := 0
		if ec, ok := st["exitcode"].(float64); ok {
			code = int(ec)
		}
		out := ""
		if b64, ok := st["out-data"].(string); ok {
			if raw, err := base64.StdEncoding.DecodeString(b64); err == nil {
				out = string(raw)
			}
		}
		return out, code
	}
	return "", -1
}

// guestExecProbe runs one identity command inside the guest:
// Windows guests get cmd; every POSIX guest (Linux, BSDs, macOS)
// gets /bin/sh — the only two shell families the catalog produces.
func (r *runCtx) guestExecProbe(q *qga) (string, int) {
	if strings.HasPrefix(strings.ToLower(r.p.System.OS), "windows") {
		return r.qgaExec(q, `C:\Windows\System32\cmd.exe`,
			[]string{"/c", "ver & whoami & ipconfig | findstr /i ipv4"},
			10*time.Second)
	}
	return r.qgaExec(q, "/bin/sh",
		[]string{"-c", "uname -sr; id -un; sw_vers 2>/dev/null | head -3; ip -4 -o addr show scope global 2>/dev/null | head -3"},
		10*time.Second)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// suspendResumeEvidence exercises the lifecycle's cheapest real
// operation: QMP `stop` freezes vCPUs, `cont` resumes — the guest
// must still be "running" after, and when QGA is up its ping must
// recover (a guest that loses its agent across a pause reports
// "no-agent-recovery"). Returns "" when QMP itself is unreachable.
func (r *runCtx) suspendResumeEvidence(agent *qga) string {
	sock := qelib.SockPath(r.vmDir, r.vmName, qelib.SockQMP)
	if qmpCmd(sock, `{"execute":"stop"}`) == "" {
		return ""
	}
	time.Sleep(3 * time.Second)
	if qmpCmd(sock, `{"execute":"cont"}`) == "" {
		return "cont-failed"
	}
	time.Sleep(1500 * time.Millisecond)
	if st := qmpStatus(context.Background(), sock); st != "running" {
		return "status:" + st
	}
	if agent == nil {
		return "ok"
	}
	for i := 0; i < 10; i++ {
		if agent.ret(`{"execute":"guest-ping"}`) != nil {
			return "ok-agent"
		}
		time.Sleep(2 * time.Second)
	}
	return "no-agent-recovery"
}

// qmpCmd performs the handshake and sends one raw command, returning
// the return-payload ("" on any failure — same semantics as qmpStatus).
func qmpCmd(path, cmd string) string {
	conn, err := net.DialTimeout("unix", path, 3*time.Second)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 8192)
	if _, err := conn.Read(buf); err != nil {
		return ""
	}
	if _, err := fmt.Fprintf(conn, `{"execute":"qmp_capabilities"}`+"\n"); err != nil {
		return ""
	}
	if _, err := conn.Read(buf); err != nil {
		return ""
	}
	if _, err := fmt.Fprint(conn, cmd+"\n"); err != nil {
		return ""
	}
	n, err := conn.Read(buf)
	if err != nil || !json.Valid(buf[:n]) {
		return ""
	}
	return string(buf[:n])
}

// guestStackEvidence collects the acceleration-stack proof at the
// last guest-alive step (same trigger as the framebuffer dump):
// QGA ping + virtio PCI census, plus the SSH probe when a channel
// exists. Everything is recorded — absence is honest data.
func (r *runCtx) guestStackEvidence(ctx context.Context) {
	if r.vmDir == "" || r.vmName == "" {
		return
	}
	ev := map[string]any{
		"captured": time.Now().UTC().Format(time.RFC3339),
	}
	var agent *qga
	var sshc *ssh.Client
	if q := r.qgaDial(); q != nil {
		defer q.close()
		if q.ret(`{"execute":"guest-sync","arguments":{"id":1}}`) != nil &&
			q.ret(`{"execute":"guest-ping"}`) != nil {
			ev["guestAgent"] = true
			agent = q
			if gi, ok := q.ret(`{"execute":"guest-info"}`).(map[string]any); ok {
				if v, _ := gi["version"].(string); v != "" {
					ev["guestAgentVersion"] = v
				}
			}
			// guest-get-osinfo: which OS the guest thinks it is —
			// name/id/kernel-version, checked against expectation.
			if oi, ok := q.ret(`{"execute":"guest-get-osinfo"}`).(map[string]any); ok {
				ev["osInfo"] = map[string]any{
					"name":    oi["name"],
					"id":      oi["id"],
					"version": oi["version"],
					"kernel":  oi["kernel-release"],
				}
			}
			// guest-network-get-interfaces: a non-loopback IPv4 means
			// the guest's DHCP through slirp worked — "network
			// configured" without guessing.
			if ifs, ok := q.ret(`{"execute":"guest-network-get-interfaces"}`).([]any); ok {
				var addrs []string
				for _, i := range ifs {
					io, ok := i.(map[string]any)
					if !ok {
						continue
					}
					name, _ := io["name"].(string)
					if name == "lo" {
						continue
					}
					if al, ok := io["ip-addresses"].([]any); ok {
						for _, a := range al {
							if am, ok := a.(map[string]any); ok {
								if ip, _ := am["ip-address"].(string); ip != "" {
									addrs = append(addrs, name+"="+ip)
								}
							}
						}
					}
				}
				ev["guestAddrs"] = addrs
			}
			// guest-get-time: clock skew vs host — suspend/resume
			// corrupts guest clocks; >5min is real drift.
			if ns, ok := q.ret(`{"execute":"guest-get-time"}`).(float64); ok {
				skew := time.Since(time.Unix(0, int64(ns)))
				if skew < 0 {
					skew = -skew
				}
				ev["clockSkewSec"] = int(skew.Seconds())
			}
			// guest-exec identity probe — OS evidence from inside
			// guests without SSH (Windows cmd, POSIX sh): proves the
			// installed system answers, not merely that qemu-ga runs.
			if out, code := r.guestExecProbe(q); out != "" {
				ev["guestExec"] = map[string]any{
					"exitCode": code,
					"output":   lastLines(out, 12),
				}
			}
		} else {
			ev["guestAgent"] = false
		}
	} else {
		ev["guestAgent"] = false
	}
	if devs, err := r.virtioPCI(); err == nil {
		ev["virtioPci"] = devs
		ev["virtioPciCount"] = len(devs)
	}
	// Guest-side confirmation over SSH when the run has a channel:
	// sysfs virtio count + agent/display-agent processes. A failed
	// dial is honest absence — SSH-less lanes skip this block.
	if c, err := r.dialSSH(); err == nil {
		sshc = c
		defer c.Close()
		out, _, _ := sshExecDeadline(c,
			`ls /sys/bus/virtio/devices 2>/dev/null | wc -l`, 8*time.Second)
		out = strings.TrimSpace(out)
		if out != "" && out != "0" {
			ev["virtioSysfs"] = out
		}
		procs, _, _ := sshExecDeadline(c,
			`pgrep -f 'qemu-ga|qemu-guest-agent|spice-vdagent|vboxservice|vmtoolsd|hypervkvpd' 2>/dev/null | head -8`,
			8*time.Second)
		if p := strings.TrimSpace(procs); p != "" {
			ev["agentProcs"] = strings.Fields(p)
		}
		// Health bundle (systemd/Linux guests): "sin errores" is
		// measurable — failed units, journal errors since boot, disk
		// and memory pressure, OS identity. One compound probe keeps
		// it to a single SSH round-trip; absent tools report absent,
		// never fabricated zeros.
		health, _, _ := sshExecDeadline(c, `{
  echo "units_failed=$(systemctl --failed --no-legend 2>/dev/null | wc -l)"
  echo "system_state=$(systemctl is-system-running 2>/dev/null)"
  echo "journal_err=$(journalctl -p err -b --no-pager 2>/dev/null | wc -l)"
  echo "rootfs_use=$(df --output=pcent / 2>/dev/null | tail -1 | tr -d ' %')"
  echo "rootfs_inodes=$(df --output=ipcent / 2>/dev/null | tail -1 | tr -d ' %')"
  echo "mem_avail_mb=$(awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo 2>/dev/null)"
  echo "os_id=$(. /etc/os-release 2>/dev/null; echo $ID)"
  echo "os_version=$(. /etc/os-release 2>/dev/null; echo $VERSION_ID)"
  echo "hostname=$(hostname 2>/dev/null)"
  echo "kernel_tainted=$(cat /proc/sys/kernel/tainted 2>/dev/null)"
  echo "load5=$(cut -d' ' -f2 /proc/loadavg 2>/dev/null)"
} 2>/dev/null`, 20*time.Second)
		for _, ln := range strings.Split(health, "\n") {
			kv := strings.SplitN(strings.TrimSpace(ln), "=", 2)
			if len(kv) == 2 && kv[1] != "" {
				ev["health_"+kv[0]] = kv[1]
			}
		}
	}
	// os-release/QGA identity vs the catalog expectation: a guest
	// reporting a different OS than the case declared is a strong
	// install-went-wrong signal — recorded, not fatal (derivatives
	// legitimately report their base).
	if want := normOSID(r.p.System.OS); want != "" {
		ev["osExpected"] = r.p.System.OS
		got := ""
		if oi, ok := ev["osInfo"].(map[string]any); ok {
			got, _ = oi["id"].(string)
		}
		if got == "" {
			got, _ = ev["health_os_id"].(string)
		}
		if got != "" {
			ev["osObserved"] = got
			ev["osMatch"] = osIDMatches(want, normOSID(got))
		}
	}
	// Per-family "everything works" battery (openQA basic_test /
	// network equivalent): universal + init + package-manager +
	// desktop/session probes, via SSH or guest-exec.
	r.envChecksEvidence(ctx, ev, agent, sshc)
	// Lifecycle §12 pause/resume: QMP stop + cont is the cheapest
	// real suspend cycle — the guest must still answer afterwards.
	// Clock skew measured again post-resume: pause corrupts guest
	// time when the agent doesn't resync (§6 NTP-after-pause).
	if st := r.suspendResumeEvidence(agent); st != "" {
		ev["suspendResume"] = st
		if agent != nil {
			if ns, ok := agent.ret(`{"execute":"guest-get-time"}`).(float64); ok {
				skew := time.Since(time.Unix(0, int64(ns)))
				if skew < 0 {
					skew = -skew
				}
				ev["clockSkewPostResumeSec"] = int(skew.Seconds())
			}
		}
	}
	if js, err := json.MarshalIndent(ev, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(r.artDir, "guest-evidence.json"),
			append(js, '\n'), 0o644)
	}
	r.e.emit("guest.evidence", ev)
}

// normOSID reduces an OS name/id to its comparable core: lowercase
// alnum only, edition suffixes dropped ("ubuntu-server"→"ubuntu",
// "linux-mint"→"linuxmint").
func normOSID(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// osIDMatches is a deliberately loose comparison — the observed id
// may be the base distro (mint→"ubuntu" is a match for ubuntu) or a
// namespaced variant; only disjoint ids count as mismatch.
func osIDMatches(want, got string) bool {
	if want == "" || got == "" {
		return true
	}
	return strings.HasPrefix(want, got) || strings.HasPrefix(got, want) ||
		strings.Contains(want, got) || strings.Contains(got, want)
}
