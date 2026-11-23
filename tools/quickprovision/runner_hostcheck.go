package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// runner_hostcheck.go: host-side checks — banner/TLS probes,
// QMP negotiate, snapshots and the artifacts manifest.

// hostCheckType marks the checks that run on the HOST side of the
// socket instead of inside the guest — they stay honest when SSH is
// down precisely because that's what they measure (vm-running,
// ssh-port-open, guest-agent-alive in the catalogue's graph).
func hostCheckType(t string) bool {
	switch t {
	case "tcp", "qmp", "qmp-probe", "proc", "snapshot", "manifest",
		"tls", "banner":
		return true
	}
	return false
}

// hostCheck executes one host-side probe, returning the same
// (out, rc, err) shape sshExecDeadline produces — a transport failure
// is a failed check (rc 1), not a runner error.
func (r *runCtx) hostCheck(chk VerifyCheck, d time.Duration) (string, int, error) {
	switch chk.Type {
	case "tcp":
		host := chk.Host
		if host == "" {
			host = "127.0.0.1"
		}
		port := chk.Port
		if port == 0 {
			port = r.sshPort
		}
		conn, err := net.DialTimeout("tcp",
			net.JoinHostPort(host, strconv.Itoa(port)), d)
		if err != nil {
			return "unreachable: " + err.Error(), 1, nil
		}
		_ = conn.Close()
		return "open", 0, nil
	case "proc":
		pid := int(r.qemuPID.Load())
		if pid <= 0 {
			pid = readPidFile(r.vmDir, r.vmName)
		}
		if pid <= 0 {
			return "no pidfile", 1, nil
		}
		if err := syscall.Kill(pid, 0); err != nil {
			return fmt.Sprintf("pid %d dead", pid), 1, nil
		}
		// PID reuse: a live pid that isn't qemu means the VM died
		// and the number was recycled — report it, don't claim the
		// guest is alive. (Same defense the janitor applies.)
		if cl, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil &&
			!strings.Contains(string(cl), "qemu") {
			return fmt.Sprintf("pid %d is not qemu (reused)", pid), 1, nil
		}
		return fmt.Sprintf("pid %d alive", pid), 0, nil
	case "banner":
		return hostBanner(chk, d)
	case "tls":
		return hostTLS(chk, d)
	case "qmp":
		return r.qmpGuestPing()
	case "qmp-probe":
		return r.qmpNegotiate()
	case "snapshot":
		return r.hostSnapshot(chk)
	case "manifest":
		return r.hostManifest()
	}
	return "unknown host check " + chk.Type, 1, nil
}

// hostBanner grabs the protocol banner a TCP service emits on
// connect — SSH "SSH-2.0-…", FTP "220 …", SMTP "220 …". The read is
// deadline-bounded and capped at 4 KiB; a service that sends nothing
// fails rather than hanging the check.
func hostBanner(chk VerifyCheck, d time.Duration) (string, int, error) {
	host := chk.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := chk.Port
	if port == 0 {
		port = 22
	}
	conn, err := net.DialTimeout("tcp",
		net.JoinHostPort(host, strconv.Itoa(port)), d)
	if err != nil {
		return "unreachable: " + err.Error(), 1, nil
	}
	defer conn.Close()
	if d > 10*time.Second {
		d = 10 * time.Second
	}
	_ = conn.SetReadDeadline(time.Now().Add(d))
	var b strings.Builder
	buf := make([]byte, 4096)
	for b.Len() < 4096 {
		n, err := conn.Read(buf)
		if n > 0 {
			b.Write(buf[:n])
			if strings.Contains(b.String(), "\n") {
				break
			}
		}
		if err != nil {
			break
		}
	}
	banner := strings.TrimSpace(b.String())
	if banner == "" {
		return "no banner", 1, nil
	}
	return banner, 0, nil
}

// hostTLS performs a real TLS handshake from the host and inspects
// the peer certificate chain — the certificate checks (expiry,
// hostname, issuer, SANs) can't be answered by a guest-side probe
// because the trust decision happens HERE, at the client. A failed
// handshake (bad chain, wrong hostname, protocol mismatch) is the
// check's failure with the TLS error as evidence. chk.Value is the
// minimum days-to-expiry gate; chk.Expect substring-matches the
// cert summary line.
func hostTLS(chk VerifyCheck, d time.Duration) (string, int, error) {
	host := chk.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := chk.Port
	if port == 0 {
		port = 443
	}
	serverName := chk.TLSServerName
	if serverName == "" {
		serverName = host
	}
	conn, err := net.DialTimeout("tcp",
		net.JoinHostPort(host, strconv.Itoa(port)), d)
	if err != nil {
		return "unreachable: " + err.Error(), 1, nil
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(d))
	tconn := tls.Client(conn, &tls.Config{
		ServerName:         serverName,
		InsecureSkipVerify: chk.Insecure, // #nosec G402 — profile-declared lab mode
		MinVersion:         tls.VersionTLS12,
	})
	if err := tconn.HandshakeContext(context.Background()); err != nil {
		return "handshake: " + err.Error(), 1, nil
	}
	state := tconn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return "no peer certificates", 1, nil
	}
	leaf := state.PeerCertificates[0]
	daysLeft := int(time.Until(leaf.NotAfter).Hours() / 24)
	summary := fmt.Sprintf(
		"subject=%q issuer=%q dns=%s notAfter=%s daysLeft=%d verified=%v",
		leaf.Subject.String(), leaf.Issuer.String(),
		strings.Join(leaf.DNSNames, ","),
		leaf.NotAfter.UTC().Format("2006-01-02"), daysLeft,
		!chk.Insecure)
	if chk.Value > 0 && float64(daysLeft) < chk.Value {
		return fmt.Sprintf("%s — expires in %d days (< %g)",
			summary, daysLeft, chk.Value), 1, nil
	}
	return summary, 0, nil
}

// qmpNegotiate proves the monitor answers the QMP handshake even when
// no guest-agent channel exists — it stops after qmp_capabilities, so
// "QMP up, agent down" reads distinct from "QMP down" (which
// guest-agent-alive cannot distinguish).
func (r *runCtx) qmpNegotiate() (string, int, error) {
	conn, err := net.DialTimeout("unix",
		qelib.SockPath(r.vmDir, r.vmName, qelib.SockQMP), 2*time.Second)
	if err != nil {
		return "qmp socket: " + err.Error(), 1, nil
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
	rd := bufio.NewReader(conn)
	if _, err := rd.ReadBytes('\n'); err != nil { // QMP greeting
		return "greeting: " + err.Error(), 1, nil
	}
	if _, err := conn.Write([]byte(
		`{"execute":"qmp_capabilities"}` + "\n")); err != nil {
		return "capabilities write: " + err.Error(), 1, nil
	}
	resp, err := rd.ReadBytes('\n')
	if err != nil {
		return "capability negotiation: " + err.Error(), 1, nil
	}
	if !strings.Contains(string(resp), `"return"`) {
		return "capability negotiation: " +
			strings.TrimSpace(string(resp)), 1, nil
	}
	return "qmp negotiated", 0, nil
}

// hostSnapshot lists the disk's internal snapshots via qemu-img —
// chk.Expect (a snapshot name) is matched by the caller; with no
// Expect the check passes when at least one snapshot exists. The
// disk comes from the conf the way seal() resolves it.
func (r *runCtx) hostSnapshot(chk VerifyCheck) (string, int, error) {
	disk := confGet(r.confPath, "disk_img")
	if disk == "" {
		disk = confGet(r.confPath, "img")
	}
	if disk == "" {
		return "no disk in conf", 1, nil
	}
	out, err := exec.Command("qemu-img", "snapshot", "-l",
		resolveConfPath(r.confPath, disk)).CombinedOutput()
	if err != nil {
		return "qemu-img: " + strings.TrimSpace(string(out)), 1, nil
	}
	list := string(out)
	if chk.Expect != "" {
		return list, 0, nil // caller substring-matches the name
	}
	for _, l := range strings.Split(list, "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0][0] >= '0' && f[0][0] <= '9' {
			return strings.TrimSpace(list), 0, nil
		}
	}
	return "no snapshots", 1, nil
}

// hostManifest validates that a sealed run manifest exists under the
// vmDir — the install really completed (seal writes manifest.json
// last). reconf-* artifact dirs never hold one by design.
func (r *runCtx) hostManifest() (string, int, error) {
	matches, _ := filepath.Glob(filepath.Join(r.vmDir,
		".quickprovision", "*", "manifest.json"))
	var newest string
	var mt time.Time
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.ModTime().After(mt) {
			mt, newest = st.ModTime(), m
		}
	}
	if newest == "" {
		return "no sealed manifest", 1, nil
	}
	b, err := os.ReadFile(newest)
	if err != nil {
		return "manifest unreadable: " + err.Error(), 1, nil
	}
	var mf struct {
		RunID string `json:"runId"`
		VM    string `json:"vm"`
	}
	if err := json.Unmarshal(b, &mf); err != nil || mf.RunID == "" {
		return "manifest invalid: " + filepath.Base(newest), 1, nil
	}
	return "manifest " + mf.RunID, 0, nil
}

// qmpGuestPing does the real `guest-ping` over the VM's QMP socket —
// "guest agent alive" as QEMU sees it, not the guest's claim. The
// handshake is greeting → qmp_capabilities → guest-ping; an error
// response means QEMU is up but no agent channel is connected.
func (r *runCtx) qmpGuestPing() (string, int, error) {
	conn, err := net.DialTimeout("unix",
		qelib.SockPath(r.vmDir, r.vmName, qelib.SockQMP), 2*time.Second)
	if err != nil {
		return "qmp socket: " + err.Error(), 1, nil
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
	rd := bufio.NewReader(conn)
	if _, err := rd.ReadBytes('\n'); err != nil { // QMP greeting
		return "greeting: " + err.Error(), 1, nil
	}
	send := func(cmd string) (string, bool) {
		if _, err := conn.Write([]byte(cmd + "\n")); err != nil {
			return "", false
		}
		l, err := rd.ReadBytes('\n')
		return string(l), err == nil
	}
	if _, ok := send(`{"execute":"qmp_capabilities"}`); !ok {
		return "capability negotiation failed", 1, nil
	}
	resp, ok := send(`{"execute":"guest-ping"}`)
	if !ok {
		return "guest-ping transport failed", 1, nil
	}
	if strings.Contains(resp, `"return"`) {
		return "guest-ping ok", 0, nil
	}
	if strings.Contains(resp, "CommandNotFound") {
		// QEMU ≥10 removed the host-side guest-* proxy commands
		// entirely (verified absent on Ubuntu 10.2 and Debian 10.0
		// builds); the only surviving path to the agent is the
		// virtserialport chardev socket spoken directly.
		return r.qgaDirectPing()
	}
	return "agent channel: " + strings.TrimSpace(resp), 1, nil
}

// qgaDirectPing speaks QGA straight to the agent socket QEMU exposes
// for the virtserialport channel — the only guest-agent path QEMU ≥10
// still serves. guest-sync fences any stale reply before the ping.
func (r *runCtx) qgaDirectPing() (string, int, error) {
	conn, err := net.DialTimeout("unix",
		qelib.SockPath(r.vmDir, r.vmName, qelib.SockAgent), 2*time.Second)
	if err != nil {
		return "agent socket: " + err.Error(), 1, nil
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
	rd := bufio.NewReader(conn)
	send := func(cmd string) (string, bool) {
		if _, err := conn.Write([]byte(cmd + "\n")); err != nil {
			return "", false
		}
		l, err := rd.ReadBytes('\n')
		return string(l), err == nil
	}
	if _, ok := send(`{"execute":"guest-sync","arguments":{"id":1}}`); !ok {
		return "guest-sync: no agent on the channel", 1, nil
	}
	resp, ok := send(`{"execute":"guest-ping"}`)
	if !ok {
		return "guest-ping transport failed", 1, nil
	}
	if strings.Contains(resp, `"return"`) {
		return "guest-ping ok", 0, nil
	}
	return "agent: " + strings.TrimSpace(resp), 1, nil
}
