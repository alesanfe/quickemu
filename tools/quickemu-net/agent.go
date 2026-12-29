//go:build linux

package main

// agent.go — the netns supervisor. Runs inside `unshare -urn`: owns
// the bridge, dnsmasq and every tap; serves the control socket.
// Everything it creates dies with the netns — a killed agent leaves
// zero interfaces, routes or firewall rules behind by construction.

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	tunSETIFF = 0x400454ca
	iffTAP    = 0x0002
	iffNOPI   = 0x1000
	tapMax    = 64
	// exec replies are single unixgrams — keep the payload well under
	// the default socket send buffer (~208 KiB) so sendReply cannot
	// EMSGSIZE into a silent client timeout.
	maxExecReply = 160 << 10
)

var execTruncMark = []byte("\n[output truncated]")

// runInNetns shells out inside the agent's netns. Bounded: a wedged
// ip/bridge call must not freeze the control loop or agent startup.
func runInNetns(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %s", name, args, out)
	}
	return nil
}

// openTap creates tapN attached to the bridge and returns its fd —
// passed to QEMU over SCM_RIGHTS.
func openTap(bridge string, n int) (int, error) {
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("/dev/net/tun: %w", err)
	}
	name := fmt.Sprintf("qetap%d", n)
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	ifr.SetUint16(iffTAP | iffNOPI)
	if err := unix.IoctlIfreq(fd, tunSETIFF, ifr); err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("tunsetiff %s: %w", name, err)
	}
	if err := runInNetns("ip", "link", "set", name, "master", bridge, "up"); err != nil {
		unix.Close(fd)
		return -1, err
	}
	// clear CLOEXEC — the fd must survive exec? No: it travels via
	// SCM_RIGHTS to an existing process; CLOEXEC is fine and safer.
	return fd, nil
}

// vlanID parses a 1-4094 vid (802.1Q); 0 means absent/invalid.
func vlanID(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 4094 {
		return 0
	}
	return n
}

// setVlan pins a bridge port to vid as PVID untagged: drop the default
// vid 1 membership, then add the requested one. Guests on distinct
// vids share the bridge but are L2-isolated from each other — and
// from the vid-1 gateway/dnsmasq, which is the point of tagging.
func setVlan(tap string, vid int) error {
	_ = runInNetns("bridge", "vlan", "del", "dev", tap, "vid", "1")
	return runInNetns("bridge", "vlan", "add", "dev", tap,
		"vid", strconv.Itoa(vid), "pvid", "untagged")
}

// dhcpArgs builds the dnsmasq command line and lease dir. gw arrives
// as CIDR ("10.99.0.1/24") — ip(8) wants the prefix on the bridge,
// but the DHCP router option must be a bare address.
func dhcpArgs(name, gw string) ([]string, string, error) {
	gwIP := strings.SplitN(gw, "/", 2)[0]
	base := strings.SplitN(gwIP, ".", 4)
	if len(base) != 4 {
		return nil, "", fmt.Errorf("bad gateway %q", gw)
	}
	dir := filepath.Join(netsDir(), name+".leases")
	lo, hi := base[0]+"."+base[1]+"."+base[2]+".100",
		base[0]+"."+base[1]+"."+base[2]+".200"
	return []string{
		"--keep-in-foreground", "--no-daemon",
		"--conf-file=/dev/null", // isolate: never read system config
		"--bind-interfaces", "--except-interface=lo",
		"--interface=" + bridgeFor(name),
		"--dhcp-range=" + lo + "," + hi + ",12h",
		"--dhcp-leasefile=" + filepath.Join(dir, "leases"),
		"--pid-file=" + filepath.Join(dir, "dnsmasq.pid"),
		"--dhcp-option=option:router," + gwIP,
		"--log-dhcp",
	}, dir, nil
}

// spawnDHCP runs dnsmasq bound to the bridge inside the netns.
func spawnDHCP(name, gw string) (*exec.Cmd, error) {
	args, dir, err := dhcpArgs(name, gw)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	cmd := exec.Command("dnsmasq", args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

func bridgeFor(name string) string {
	h := uint32(5381)
	for _, c := range name {
		h = h*33 + uint32(c)
	}
	return fmt.Sprintf("qebr%x", h&0xffff)
}

// serveAgent is the netns supervisor loop.
func serveAgent(name, subnet, gw string, dhcp bool) int {
	br := bridgeFor(name)
	// Every spawned child (dnsmasq, exec probes) registers here and is
	// killed on agent exit — the netns must die with the agent so a
	// destroy really leaves zero processes/interfaces behind.
	var mu sync.Mutex
	children := map[*exec.Cmd]struct{}{}
	addChild := func(c *exec.Cmd) {
		mu.Lock()
		children[c] = struct{}{}
		mu.Unlock()
	}
	delChild := func(c *exec.Cmd) {
		mu.Lock()
		delete(children, c)
		mu.Unlock()
	}
	killAll := func() {
		mu.Lock()
		defer mu.Unlock()
		for c := range children {
			if c.Process != nil {
				c.Process.Kill()
			}
		}
	}
	defer killAll()
	for _, step := range [][]string{
		{"ip", "link", "add", br, "type", "bridge", "vlan_filtering", "1"},
		{"ip", "addr", "add", gw, "dev", br},
		{"ip", "link", "set", br, "up"},
		{"ip", "link", "set", "lo", "up"},
	} {
		if err := runInNetns(step[0], step[1:]...); err != nil {
			fmt.Fprintf(os.Stderr, "qenet agent: %v\n", err)
			return 1
		}
	}
	if dhcp {
		if dm, err := spawnDHCP(name, gw); err != nil {
			fmt.Fprintf(os.Stderr, "qenet agent: dnsmasq: %v\n", err)
			return 1
		} else {
			addChild(dm)
		}
	}
	s := newState(name, subnet, gw, br, dhcp)
	s.Pid = os.Getpid()
	writeState(s)
	os.Remove(sockPath(name))
	l, err := net.ListenUnixgram("unixgram",
		&net.UnixAddr{Name: sockPath(name), Net: "unixgram"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "qenet agent: %v\n", err)
		return 1
	}
	// The control socket accepts `exec` (a shell as this uid) and
	// `tap`/`fwd` — pin owner-only regardless of the caller's umask.
	_ = os.Chmod(sockPath(name), 0o600)
	defer os.Remove(sockPath(name))
	tapSeq := 0
	var taps []int
	defer func() {
		for _, fd := range taps {
			unix.Close(fd)
		}
	}()
	for {
		msg, _, from, err := recvOne(l)
		if err != nil {
			return 0
		}
		f := strings.Fields(msg)
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "tap":
			if tapSeq >= tapMax {
				sendReply(l, from, "err tap limit", -1)
				continue
			}
			vid := 0
			if len(f) > 1 {
				vid = vlanID(f[1])
				if vid == 0 {
					sendReply(l, from, "err bad vlan "+f[1], -1)
					continue
				}
			}
			tn := fmt.Sprintf("qetap%d", tapSeq)
			fd, err := openTap(br, tapSeq)
			tapSeq++
			if err != nil {
				sendReply(l, from, "err "+err.Error(), -1)
				continue
			}
			if vid > 0 {
				if verr := setVlan(tn, vid); verr != nil {
					unix.Close(fd)
					sendReply(l, from, "err vlan: "+verr.Error(), -1)
					continue
				}
			}
			taps = append(taps, fd)
			sendReply(l, from, "ok "+tn, fd)
		case "status":
			sendReply(l, from, fmt.Sprintf("ok %s %s %s", s.Subnet, s.Gateway, s.Bridge), -1)
		case "exec":
			// async + bounded: a slow probe must never wedge the
			// control loop — observed live: one blocking exec
			// froze every subsequent request.
			go func(cmd string) {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				ec := exec.CommandContext(ctx, "sh", "-c", cmd)
				addChild(ec)
				out, _ := ec.CombinedOutput()
				delChild(ec)
				// Replies ride a single unixgram bounded by the
				// socket send buffer (~208 KiB default) — cap the
				// payload so the marker always fits and the client
				// sees truncation instead of a timeout.
				if len(out) > maxExecReply {
					out = append(out[:maxExecReply], execTruncMark...)
				}
				sendReply(l, from, "ok "+string(out), -1)
			}(strings.Join(f[1:], " "))
		case "fwd":
			// fwd <unixsock>: bind TCP on the gateway IP and splice
			// each conn to the host-side unix listener.
			if len(f) != 3 {
				sendReply(l, from, "err usage: fwd <port> <unixsock>", -1)
				continue
			}
			gwIP := strings.SplitN(gw, "/", 2)[0]
			if err := startFwd(gwIP, f[1], f[2]); err != nil {
				sendReply(l, from, "err "+err.Error(), -1)
			} else {
				sendReply(l, from, "ok", -1)
			}
		case "die":
			sendReply(l, from, "ok", -1)
			l.Close()
			killAll()
			return 0
		}
	}
}

// splice copies both directions until either side fails, then
// returns — the caller's deferred Close unblocks the surviving copy
// goroutine. A write error short-circuits instead of draining a
// dead peer.
func splice(a, b net.Conn, done chan struct{}) {
	cp := func(dst, src net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if _, werr := dst.Write(buf[:n]); werr != nil {
					done <- struct{}{}
					return
				}
			}
			if err != nil {
				done <- struct{}{}
				return
			}
		}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
}

// startFwd listens on gwIP:port inside the netns and splices each
// accepted conn to the host-side unix listener (unix sockets cross
// the netns boundary via the filesystem).
func startFwd(gw, port, usock string) error {
	l, err := net.Listen("tcp", gw+":"+port)
	if err != nil {
		return err
	}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer in.Close()
				out, err := net.Dial("unix", usock)
				if err != nil {
					return
				}
				defer out.Close()
				splice(in, out, make(chan struct{}, 2))
			}()
		}
	}()
	return nil
}

// fwdServ is the host half: listens on a unix socket, splices each
// conn to a host TCP target.
func fwdServ(usock, target string) int {
	os.Remove(usock)
	l, err := net.Listen("unix", usock)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// The socket relays to an arbitrary host TCP target — owner-only.
	_ = os.Chmod(usock, 0o600)
	defer os.Remove(usock)
	for {
		in, err := l.Accept()
		if err != nil {
			return 0
		}
		go func() {
			defer in.Close()
			out, err := net.Dial("tcp", target)
			if err != nil {
				return
			}
			defer out.Close()
			splice(in, out, make(chan struct{}, 2))
		}()
	}
}
