// wait.go: condition waits. Everything here is a poll loop with a
// deadline and a heartbeat emitter — a hung wait must leave enough
// evidence (serial tail, last error) to diagnose without a rerun.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
	"golang.org/x/crypto/ssh"
)

// waitSSH polls the forwarded port until an SSH handshake with the
// run key succeeds or the deadline hits. The installer environment
// never runs sshd, so the first successful login implies the target
// system is up.
func waitSSH(ctx context.Context, e *emitter, port int, user string, k *keypair, timeout time.Duration) error {
	return waitSSHAuth(ctx, e, port, user, timeout, ssh.PublicKeys(k.signers...))
}

// waitSSHAuth is waitSSH with an explicit auth-method list — the
// reconfigure pipeline has no ephemeral key and polls with the
// profile's own credentials instead (AUT-MID-002).
func waitSSHAuth(ctx context.Context, e *emitter, port int, user string, timeout time.Duration, methods ...ssh.AuthMethod) error {
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		c, err := sshDialAuth(port, user, methods...)
		if err == nil {
			c.Close()
			return nil
		}
		if msg := err.Error(); msg != last {
			last = msg
			e.progress("wait-ssh", msg)
		}
		time.Sleep(4 * time.Second)
	}
	return fmt.Errorf("ssh not reachable on 127.0.0.1:%d within %s (last: %s)", port, timeout, last)
}

// waitSSHDown polls until the guest's sshd stops answering — proof
// the machine actually rebooted rather than merely accepting the
// reboot command. The probe reads the SSH banner, NOT a bare TCP
// dial: slirp hostfwd keeps the host-side port answering even with
// the guest's sshd dead, so connect-success proves nothing. A port
// that answers TCP but never emits "SSH-" counts as down.
func waitSSHDown(ctx context.Context, e *emitter, port int, timeout time.Duration) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	deadline := time.Now().Add(timeout)
	sawBanner := false
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err != nil {
			if sawBanner {
				e.progress("await-reboot", "ssh unreachable — guest down")
			}
			return nil
		}
		_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
		buf := make([]byte, 64)
		n, _ := conn.Read(buf)
		_ = conn.Close()
		if n > 0 && strings.HasPrefix(string(buf[:n]), "SSH-") {
			sawBanner = true
			e.progress("await-reboot", "guest still up — waiting for drop")
			time.Sleep(3 * time.Second)
			continue
		}
		// TCP answered but no SSH banner — the forward is up while
		// the guest sshd is gone: that IS the down signal.
		e.progress("await-reboot", "ssh banner gone — guest down")
		return nil
	}
	if !sawBanner {
		return fmt.Errorf("no SSH banner ever seen on :%d — cannot prove a reboot happened", port)
	}
	return fmt.Errorf("ssh still answering after %s — guest did not reboot", timeout)
}

// waitPIDGone blocks until the recorded QEMU pid exits — the clean
// end of a `shutdown: poweroff` autoinstall or a guest poweroff.
// Install-scale waits (timeout >= 15min — the 3-minute post-step
// shutdown polls stay below) also arm the boot-stall guard: a guest
// stuck in firmware (OVMF DVD timeout, dead bootloader) shows zero
// block activity and would otherwise burn the whole install window.
func waitPIDGone(ctx context.Context, e *emitter, vmDir, vm string, timeout time.Duration) error {
	return waitPIDGoneScan(ctx, e, vmDir, vm, timeout, nil)
}

// waitPIDGoneScan is waitPIDGone plus a fatal-scan hook polled on the
// same cadence: scan returning a non-empty string aborts the wait
// with that text as the error. The install-completion path uses it
// to watch serial.log for installer-crash markers — a subiquity error
// shell or casper's netboot fallback never powers the guest off, so
// without the scan the wait burns the whole install timeout on a VM
// whose install is already unrecoverable.
func waitPIDGoneScan(ctx context.Context, e *emitter, vmDir, vm string, timeout time.Duration, scan func() string) error {
	pidFile := filepath.Join(vmDir, vm+".pid")
	deadline := time.Now().Add(timeout)
	stall := newBootStallGuard(ctx, vmDir, vm, timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if scan != nil {
			if fatal := scan(); fatal != "" {
				return fmt.Errorf("%s", fatal)
			}
		}
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return nil // pid file gone → VM is gone
		}
		var pid int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err == nil && !pidAlive(pid) {
			return nil
		}
		if stall != nil {
			if err := stall.check(e); err != nil {
				return err
			}
		}
		e.progress("wait-poweroff", "qemu still running")
		time.Sleep(5 * time.Second)
	}
	return fmt.Errorf("VM still running after %s", timeout)
}

// bootStallGuard fails an install wait when the guest's block devices
// show no read OR write activity for a sustained window — the
// signature of a VM that never got past firmware. Reads count, so a
// TCG guest slowly loading its installer keeps the guard quiet; only
// a truly frozen disk queue trips it. An unreachable QMP monitor
// reads as "unknown" and disarms the check rather than false-firing.
//
// Frozen blockstats alone is not enough to convict: TCG guests burn
// whole windows in pure-CPU phases (anaconda dep solving, RPM script
// transactions, package downloads unpacked into RAM) with zero disk
// I/O. The guard therefore also samples the QEMU pid's utime+stime —
// advancing ticks mean the guest is computing, frozen ticks confirm
// the halt. Unreadable pidfile//proc (non-Linux hosts) counts as no
// CPU signal and the block check alone decides, same as before.
type bootStallGuard struct {
	ctx     context.Context
	qmpPath string
	last    int64
	lastCPU int64
	lastChg time.Time
	next    time.Time
	window  time.Duration
	pidPath string
}

// newBootStallGuard arms only for install-scale waits; short shutdown
// polls and tiny timeouts get nil (guard off).
func newBootStallGuard(ctx context.Context, vmDir, vm string, timeout time.Duration) *bootStallGuard {
	if timeout < 15*time.Minute {
		return nil
	}
	window := 20 * time.Minute
	if v := os.Getenv("QE_STALL_MINUTES"); v != "" {
		if m, err := strconv.Atoi(v); err == nil {
			if m <= 0 {
				return nil
			}
			window = time.Duration(m) * time.Minute
		}
	}
	return &bootStallGuard{
		ctx:     ctx,
		qmpPath: qelib.SockPath(vmDir, vm, qelib.SockQMP),
		lastChg: time.Now(),
		next:    time.Now(),
		window:  window,
		pidPath: filepath.Join(vmDir, vm+".pid"),
	}
}

// qemuCPUTicks sums utime+stime of the QEMU pid behind the vm's
// pidfile, or -1 when the pidfile or /proc entry is unreadable
// (non-Linux hosts included — the caller treats -1 as unknown).
func qemuCPUTicks(pidPath string) int64 {
	b, err := os.ReadFile(pidPath)
	if err != nil {
		return -1
	}
	pid := strings.TrimSpace(string(b))
	st, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
	if err != nil {
		return -1
	}
	// comm may contain spaces and parens — fields after the last ')'.
	s := string(st)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return -1
	}
	f := strings.Fields(s[i+2:])
	if len(f) < 13 {
		return -1
	}
	ut, err1 := strconv.ParseInt(f[11], 10, 64) // field 14
	stime, err2 := strconv.ParseInt(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return -1
	}
	return ut + stime
}

// check samples block activity at most every 30s and reports a stall
// once the activity total has been frozen for the whole window.
func (g *bootStallGuard) check(e *emitter) error {
	if g.ctx.Err() != nil || time.Now().Before(g.next) {
		return nil
	}
	g.next = time.Now().Add(30 * time.Second)
	a := qmpBlockActivity(g.ctx, g.qmpPath)
	if a < 0 {
		return nil // monitor unreachable — unknown, not idle
	}
	// TCG guests can sit >20min in pure-CPU phases (anaconda dep
	// solving, RPM transactions) with zero disk I/O — frozen
	// blockstats alone is a false "dead install". Host CPU ticks of
	// the QEMU pid discriminate: advancing = guest busy, frozen =
	// halted for real. -1 (pidfile/proc unreadable) counts as no
	// activity so the block signal alone still decides.
	cpu := qemuCPUTicks(g.pidPath)
	if cpu > g.lastCPU && g.lastCPU > 0 {
		g.lastCPU = cpu
		if a != g.last {
			g.last = a
		}
		g.lastChg = time.Now()
		return nil
	}
	if cpu >= 0 {
		g.lastCPU = cpu
	}
	if a != g.last {
		g.last, g.lastChg = a, time.Now()
		return nil
	}
	if idle := time.Since(g.lastChg); idle > g.window {
		if e != nil {
			e.progress("wait-poweroff",
				fmt.Sprintf("boot stall suspected: block activity frozen for %s", idle.Round(time.Minute)))
		}
		return fmt.Errorf("install VM shows no disk or cpu activity for %s — "+
			"probable boot stall (firmware never handed off to the installer); "+
			"override with QE_STALL_MINUTES=0", idle.Round(time.Minute))
	}
	return nil
}

// qmpBlockActivity returns the summed read+write bytes across the
// VM's block devices via QMP query-blockstats, or -1 when the monitor
// socket or handshake fails — same minimal pattern as qmpStatus.
func qmpBlockActivity(ctx context.Context, path string) int64 {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return -1
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(conn)
	if _, err := reader.ReadString('\n'); err != nil { // greeting
		return -1
	}
	for _, cmd := range []string{
		`{"execute":"qmp_capabilities"}`,
		`{"execute":"query-blockstats"}`,
	} {
		if _, err := fmt.Fprintf(conn, "%s\n", cmd); err != nil {
			return -1
		}
	}
	// Replies arrive in order; the capabilities ack is an object
	// ({"return":{}}), the stats reply a list — take the first list.
	for i := 0; i < 4; i++ {
		line, err := reader.ReadString('\n')
		if err != nil {
			return -1
		}
		var resp struct {
			Return []struct {
				Stats struct {
					Rd int64 `json:"rd_bytes"`
					Wr int64 `json:"wr_bytes"`
				} `json:"stats"`
			} `json:"return"`
		}
		if json.Unmarshal([]byte(line), &resp) != nil || resp.Return == nil {
			continue
		}
		var total int64
		for _, s := range resp.Return {
			total += s.Stats.Rd + s.Stats.Wr
		}
		return total
	}
	return -1
}

// serialTap shares the single live serial connection: QEMU's unix
// chardev accepts one client, so providers that need to type into the
// guest must write through the same conn tailSerial reads from. The
// tap is nil whenever no connection is up (between launches,
// reconnect gaps) — writers get an error instead of a silent drop.
type serialTap struct {
	mu   sync.Mutex
	conn net.Conn
}

func (t *serialTap) set(c net.Conn) {
	t.mu.Lock()
	t.conn = c
	t.mu.Unlock()
}

func (t *serialTap) write(s string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conn == nil {
		return fmt.Errorf("serial not connected")
	}
	_, err := t.conn.Write([]byte(s))
	return err
}

func (t *serialTap) connected() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.conn != nil
}

// tailSerial attaches to the VM's serial socket and streams output to
// the artifact log until the socket closes or ctx ends. Serial is
// diagnostics only — install completion is signalled by the guest
// powering off, not by parsing this stream. Matching on it anyway
// gives a belt-and-braces early-out for installers that reboot
// instead of powering down.
func tailSerial(ctx context.Context, sockPath string, fh *os.File, e *emitter, tap *serialTap) {
	defer fh.Close()
	for {
		select {
		case <-ctx.Done():
			tap.set(nil)
			return
		default:
		}
		conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
		if err != nil {
			time.Sleep(2 * time.Second)
			continue
		}
		tap.set(conn)
		buf := make([]byte, 8192)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				fh.Write(buf[:n])
			}
			if err != nil {
				tap.set(nil)
				conn.Close()
				if err != io.EOF {
					e.progress("serial", "serial stream ended: "+err.Error())
				}
				break
			}
		}
		time.Sleep(2 * time.Second)
	}
}

// watchHostDisk cancels the run when the filesystem holding the
// workdir falls below the floor. Every long wait selects on ctx, so
// one cancel reaches them all. QE_MIN_HOST_FREE_MB overrides the 5
// GiB default; 0 disables the check entirely.
func (r *runCtx) watchHostDisk(ctx context.Context, cancel context.CancelFunc) {
	floor := int64(5 << 30)
	if v := os.Getenv("QE_MIN_HOST_FREE_MB"); v != "" {
		var mb int64
		if _, err := fmt.Sscanf(v, "%d", &mb); err == nil {
			if mb <= 0 {
				return
			}
			floor = mb << 20
		}
	}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		free := workdirFree(r.workdir)
		if free < 0 {
			continue
		}
		if free < floor {
			if r.e != nil {
				r.e.progress("watchdog",
					fmt.Sprintf("host free space %d MiB < %d MiB — aborting run to protect the host",
						free>>20, floor>>20))
			}
			cancel()
			return
		}
	}
}

// freePort asks the kernel for an unused TCP port on localhost.
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
