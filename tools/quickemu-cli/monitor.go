package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// qmpRaw sends a privileged QMP command from a trusted internal flow
// (hotplug), bypassing the user-channel allowlist — qmp_query_raw
// parity.
func qmpRaw(payload string) (string, error) {
	return toolEnv("quickemu-qmp", []string{"QUICKEMU_QMP_RAW=1"},
		"execute", "--socket", qmpSock(), "--command", payload)
}

// qmp sends a QMP command via quickemu-qmp execute.
func qmp(cmd string) (string, error) {
	return tool("quickemu-qmp", "execute", "--socket", qmpSock(),
		"--command", qmpCmd(cmd, nil))
}

// hmp sends a human-monitor-command (sendkey/type/screendump).
func hmp(cmd string) (string, error) {
	return tool("quickemu-qmp", "execute", "--socket", qmpSock(),
		"--command", qmpCmd("human-monitor-command",
			map[string]any{"command-line": cmd}))
}

// actMonitorCmd: --monitor-cmd → monitor_send_cmd "${MONITOR_CMD}".
// Structured callers get the monitor reply in data.reply.
func actMonitorCmd() int {
	msg := cli.extra["monitor-cmd"]
	reply, code := monitorSendCmdOut(msg, cli.outFmt != "json")
	if cli.outFmt == "json" {
		if code != 0 {
			emitFail("vm.monitor-cmd", "monitor_send_failed", "monitor command was not accepted")
		} else {
			emitOK("vm.monitor-cmd", map[string]any{
				"vm": vmname(), "request": msg, "reply": strings.TrimSpace(reply)})
		}
	}
	return code
}

// monitorSendCmd: monitor_send_cmd parity — prints the Bash " - Sending:"
// line and the reply.
func monitorSendCmd(msg string) int {
	_, code := monitorSendCmdOut(msg, true)
	return code
}

// actReconnectDisks: STO-10 — for every block device whose io-status is
// failed/nospace (a dead nbd/iscsi/rbd transport), blockdev-reopen its
// top node. The reopen cascades through the children, so re-opening the
// inserted node retries the remote protocol connection — the only
// QEMU-supported way to recover a remote disk short of a reboot. Goes
// through qmpRaw like hotplug: the user-facing allowlist stays
// read-only/graceful. Exit 0 when every failed device reopened; 1 when
// any did not (the endpoint is probably still down).
func actReconnectDisks() int {
	if _, err := os.Stat(qmpSock()); err != nil {
		if cli.outFmt == "json" {
			emitFail("vm.reconnect-disks", "VM_MUST_BE_RUNNING", "no running QMP")
		} else {
			fmt.Fprintln(os.Stderr, "ERROR! VM is not running (no QMP socket).")
		}
		return 1
	}
	out, err := qmp("query-block")
	if err != nil {
		if cli.outFmt == "json" {
			emitFail("vm.reconnect-disks", "QMP_FAILED", "query-block: "+err.Error())
		} else {
			fmt.Fprintln(os.Stderr, "ERROR! query-block failed: "+err.Error())
		}
		return 1
	}
	var env struct {
		Data struct {
			Return []struct {
				Device   string `json:"device"`
				Qdev     string `json:"qdev"`
				Inserted struct {
					IoStatus string `json:"io-status"`
					NodeName string `json:"node-name"`
				} `json:"inserted"`
			} `json:"return"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		if cli.outFmt == "json" {
			emitFail("vm.reconnect-disks", "QMP_FAILED", "query-block parse: "+err.Error())
		} else {
			fmt.Fprintln(os.Stderr, "ERROR! query-block parse failed: "+err.Error())
		}
		return 1
	}
	type attempt struct {
		name string
		node string
	}
	var todo []attempt
	for _, d := range env.Data.Return {
		st := d.Inserted.IoStatus
		if (st == "failed" || st == "nospace") && d.Inserted.NodeName != "" {
			name := d.Device
			if name == "" {
				name = d.Qdev
			}
			todo = append(todo, attempt{name, d.Inserted.NodeName})
		}
	}
	var reopened, failed []string
	for _, t := range todo {
		_, err := qmpRaw(qmpCmd("blockdev-reopen",
			map[string]any{"node-name": t.node}))
		if err != nil {
			failed = append(failed, t.name)
		} else {
			reopened = append(reopened, t.name)
		}
	}
	if len(todo) > 0 {
		// Audit trail: reconnect attempts (manual or the app's
		// backed-off auto-retry) are health-relevant journal entries.
		qeEvent("vm.disk-reconnect", jsonStr(map[string]any{
			"attempted": len(todo), "reopened": reopened,
			"failed": failed}))
	}
	if cli.outFmt == "json" {
		data := map[string]any{
			"vm": vmname(), "attempted": len(todo),
			"reopened": reopened, "failed": failed,
		}
		if len(failed) > 0 {
			emitEnvelope("vm.reconnect-disks", false, data, []any{map[string]any{
				"code":     "REOPEN_FAILED",
				"message":  fmt.Sprintf("%d device(s) did not reopen", len(failed)),
				"severity": "error", "retryable": true}})
		} else {
			emitOK("vm.reconnect-disks", data)
		}
	} else {
		if len(todo) == 0 {
			fmt.Println(" - No failed block devices.")
		}
		for _, n := range reopened {
			fmt.Println(" - Reopened " + n + ".")
		}
		for _, n := range failed {
			fmt.Fprintf(os.Stderr, "ERROR! %s did not reopen (endpoint still down?).\n", n)
		}
	}
	if len(failed) > 0 {
		return 1
	}
	return 0
}

// monitorSendCmdQuiet: the send without human-facing prints — used when
// the reply feeds a structured envelope or an internal caller already
// owns the output surface. stderr WARNINGs still pass through.
func monitorSendCmdQuiet(msg string) int {
	_, code := monitorSendCmdOut(msg, false)
	return code
}

// monitorSendCmdOut: monitor_send_cmd parity — the human-monitor channel
// (never QMP). monitor=socket requires a live monitor socket; telnet
// sends over tcp. Like the Bash socat|tr|sed pipeline, a failed send
// after the " - Sending:" line still returns 0 — the reply surface is
// best-effort, the gate is channel availability.
func monitorSendCmdOut(msg string, print bool) (string, int) {
	if msg == "" {
		fmt.Fprintln(os.Stderr, "WARNING! Send to QEMU-Monitor: Message empty!")
		return "", 1
	}
	conf := confKV()
	mon := cli.confOpts["monitor"]
	if mon == "" {
		mon = conf["monitor"]
	}
	send := func(network, addr, via string) (string, int) {
		if print {
			fmt.Println(" - Sending:  via " + via + " " + msg)
		}
		out, _ := monitorSend(network, addr, msg)
		if print {
			fmt.Print(out)
		}
		return out, 0
	}
	switch mon {
	case "", "socket":
		sock := hmpSock()
		if st, err := os.Stat(sock); err != nil || st.Mode()&os.ModeSocket == 0 {
			fmt.Fprintln(os.Stderr, "WARNING! No qemu-monitor socket at "+sock+" - Couldn't send message to monitor!")
			return "", 1
		}
		return send("unix", sock, "socket")
	case "telnet":
		addr := conf["monitor_telnet_host"] + ":" + conf["monitor_telnet_port"]
		return send("tcp", addr, "telnet")
	default:
		fmt.Fprintln(os.Stderr, "WARNING! No qemu-monitor channel available - Couldn't send message to monitor!")
		return "", 1
	}
}

// vmControl: vm_control parity — prefer the structured QMP channel when
// the control socket is up (the qmp tool applies the allowlist; a
// refused or failed command is silent, exactly like Bash's qmp_query |
// grep), then fall back to the human monitor.
func vmControl(hmpCmd, qmpJSON string) int {
	if st, err := os.Stat(qmpSock()); err == nil && st.Mode()&os.ModeSocket != 0 {
		if _, err := qmp(qmpJSON); err == nil {
			return 0
		}
	}
	if cli.outFmt == "json" {
		return monitorSendCmdQuiet(hmpCmd)
	}
	return monitorSendCmd(hmpCmd)
}

// sendKeyQMP: vm_send_key_combo's structured payload — a combo string
// ('ctrl-alt-delete') becomes a qcode array, splitting on '-'.
func sendKeyQMP(combo string) string {
	parts := strings.Split(combo, "-")
	keys := make([]map[string]any, 0, len(parts))
	for _, p := range parts {
		keys = append(keys, map[string]any{"type": "qcode", "data": p})
	}
	return qmpCmd("send-key", map[string]any{"keys": keys})
}

// monitorSend: write a line to a QEMU human-monitor endpoint and read
// the reply until the (qemu) prompt. The greeting and the per-char
// readline echo are drained so only the reply body is returned (the
// Bash socat+sed pipeline leaves the echo in; the payload is the same).
// qmpTimeout: QMP_TIMEOUT env parity (Bash's socat -t bound, default 1).
func qmpTimeout() time.Duration {
	t := 1.0
	if v := os.Getenv("QMP_TIMEOUT"); v != "" {
		fmt.Sscan(v, &t)
	}
	return time.Duration(t * float64(time.Second))
}

func monitorSend(network, addr, msg string) (string, error) {
	d := net.Dialer{Timeout: qmpTimeout()}
	c, err := d.Dial(network, addr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	readUntil := func(token string, timeout time.Duration) string {
		c.SetDeadline(time.Now().Add(timeout))
		var b strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := c.Read(buf)
			if n > 0 {
				b.Write(buf[:n])
				if strings.Contains(b.String(), token) {
					break
				}
			}
			if err != nil {
				break
			}
		}
		return b.String()
	}
	readUntil("(qemu)", qmpTimeout()) // greeting
	if _, err := c.Write([]byte(msg + "\n")); err != nil {
		return "", err
	}
	out := readUntil("(qemu)", qmpTimeout())
	out = strings.ReplaceAll(out, "(qemu) ", "")
	// Drop the echo line: everything up to the first newline is the
	// command being re-typed by the monitor's readline.
	if i := strings.Index(out, "\n"); i >= 0 {
		out = out[i+1:]
	}
	out = ansiRe.ReplaceAllString(out, "")
	return strings.ReplaceAll(out, "\r", ""), nil
}

var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]|[\x00-\x08\x0b\x0e-\x1f]")

var stateRe = regexp.MustCompile(`"state":"[^"]*"`)

// actSendKeys: send_keys → vm_send_key_combo — QMP send-key when the
// control socket is up, HMP sendkey otherwise; the combo's rc is the
// action's rc.
func actSendKeys() int {
	combo := cli.extra["send-keys"]
	code := vmControl("sendkey "+combo, sendKeyQMP(combo))
	if cli.outFmt == "json" {
		if code != 0 {
			emitFail("vm.send-keys", "send_failed", "key combo was not accepted")
		} else {
			emitOK("vm.send-keys", map[string]any{"vm": vmname(), "keys": combo})
		}
	}
	return code
}

// actType: type_text — map each char to a sendkey name, skip unmapped
// chars with a notice, and send each key via vm_send_key_combo. Bash
// ignores per-key failures (the loop always completes), so the action
// reports 0 even when every send warned.
func actType() int {
	for _, ch := range cli.extra["type"] {
		k := qelib.SendkeyName(ch)
		if k == "" {
			if cli.outFmt != "json" {
				fmt.Printf(" - Skipping unmapped char '%c'\n", ch)
			}
			continue
		}
		vmControl("sendkey "+k, sendKeyQMP(k))
		time.Sleep(50 * time.Millisecond)
	}
	if cli.outFmt == "json" {
		emitOK("vm.type", map[string]any{"vm": vmname()})
	}
	return 0
}

// actScreenshot: screenshot_vm parity — gated on a running VM and a
// real monitor channel; screendump always lands as PPM and a .png
// destination converts via convert/pnmtopng when the host has one.
func actScreenshot() int {
	fail := func(msg string) int {
		if cli.outFmt == "json" {
			emitFail("vm.screenshot", "screenshot_failed", msg)
		} else {
			fmt.Println(" - ERROR! " + msg)
		}
		return 1
	}
	if !requireRunningEmit("vm.screenshot") {
		return 1
	}
	conf := confKV()
	if conf["monitor"] == "none" {
		return fail("No QEMU monitor channel for " + vmname() + " (monitor is disabled).")
	}
	if conf["monitor"] == "socket" {
		if _, err := os.Stat(hmpSock()); err != nil {
			return fail("No QEMU monitor socket for " + vmname() + ".")
		}
	}
	out := cli.extra["screenshot"]
	if out == "" {
		out = os.Getenv("SCREENSHOT_OUT")
	}
	if out == "" {
		out = filepath.Join(vmdir(), vmname()+"-"+time.Now().Format("20060102-150405")+".ppm")
	}
	ppm := out
	png := strings.HasSuffix(out, ".png")
	if png {
		ppm = strings.TrimSuffix(out, ".png") + ".ppm"
	}
	// vm_control: screendump is on the allowlist — QMP first, HMP
	// fallback; the file check below is the authoritative outcome.
	vmControl("screendump "+ppm,
		qmpCmd("screendump", map[string]any{"filename": ppm}))
	time.Sleep(500 * time.Millisecond)
	if st, err := os.Stat(ppm); err != nil || st.Size() == 0 {
		return fail("Screenshot was not created at " + ppm + ".")
	}
	if png {
		if bin, err := exec.LookPath("convert"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if exec.CommandContext(ctx, bin, ppm, out).Run() == nil {
				os.Remove(ppm)
			}
			cancel()
		} else if bin, err := exec.LookPath("pnmtopng"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if ob, err := exec.CommandContext(ctx, bin, ppm).Output(); err == nil {
				if os.WriteFile(out, ob, 0644) == nil {
					os.Remove(ppm)
				}
			}
			cancel()
		} else {
			out = ppm
			if cli.outFmt != "json" {
				fmt.Println(" - WARNING! 'convert'/'pnmtopng' not found; saved PPM instead.")
			}
		}
	}
	if cli.outFmt == "json" {
		emitOK("vm.screenshot", map[string]any{"vm": vmname(), "path": out})
	} else {
		fmt.Println(" - Screenshot saved to " + out)
	}
	return 0
}

// monitorSockReady: vm_monitor_socket_ready — the -monitor unix socket
// must exist and actually be a socket (a stale regular file doesn't
// count).
func monitorSockReady() bool {
	st, err := os.Stat(hmpSock())
	return err == nil && st.Mode()&os.ModeSocket != 0
}

// qmpCmd marshals a QMP execute envelope — shared helper so embedded
// ids/filenames are escaped by encoding/json, not hand-rolled Sprintf.
func qmpCmd(execute string, args map[string]any) string {
	return qelib.QMPCmd(execute, args)
}
