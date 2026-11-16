// wait.go: condition waits. Everything here is a poll loop with a
// deadline and a heartbeat emitter — a hung wait must leave enough
// evidence (serial tail, last error) to diagnose without a rerun.
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
)

// waitSSH polls the forwarded port until an SSH handshake with the
// run key succeeds or the deadline hits. The installer environment
// never runs sshd, so the first successful login implies the target
// system is up.
func waitSSH(ctx context.Context, e *emitter, port int, user string, k *keypair, timeout time.Duration) error {
	return waitSSHAuth(ctx, e, port, user, timeout, ssh.PublicKeys(k.signer))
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

// waitPIDGone blocks until the recorded QEMU pid exits — the clean
// end of a `shutdown: poweroff` autoinstall or a guest poweroff.
func waitPIDGone(ctx context.Context, e *emitter, vmDir, vm string, timeout time.Duration) error {
	pidFile := filepath.Join(vmDir, vm+".pid")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return nil // pid file gone → VM is gone
		}
		var pid int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err == nil && !pidAlive(pid) {
			return nil
		}
		e.progress("wait-poweroff", "qemu still running")
		time.Sleep(5 * time.Second)
	}
	return fmt.Errorf("VM still running after %s", timeout)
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

// tailSerial attaches to the VM's serial socket and streams output to
// the artifact log until the socket closes or ctx ends. Serial is
// diagnostics only — install completion is signalled by the guest
// powering off, not by parsing this stream. Matching on it anyway
// gives a belt-and-braces early-out for installers that reboot
// instead of powering down.
func tailSerial(ctx context.Context, sockPath, logPath string, e *emitter, tap *serialTap) {
	fh, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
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
		var st syscall.Statfs_t
		if err := syscall.Statfs(r.workdir, &st); err != nil {
			continue
		}
		free := int64(st.Bavail) * st.Bsize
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
