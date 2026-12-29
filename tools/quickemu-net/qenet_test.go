//go:build linux

package main

// Live smoke over real userns+netns — skipped where the kernel
// forbids unprivileged userns (the honest environment gate).

import (
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Build the real binary once — unshare re-execs it inside the netns
// and AppArmor denies /tmp/go-build paths on Ubuntu hosts.
var builtExe string

func TestMain(m *testing.M) {
	exe := filepath.Join(os.TempDir(), "qenet-testbin")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		os.Stderr.Write(out)
		os.Exit(1)
	}
	builtExe = exe
	os.Setenv("QENET_EXE", exe)
	code := m.Run()
	os.Remove(exe)
	os.Exit(code)
}

func TestNetLifecycle(t *testing.T) {
	if rc := cmdCreate([]string{"tnet", "--no-dhcp"}); rc != 0 {
		t.Skip("userns netns unavailable on this host")
	}
	t.Cleanup(func() {
		run([]string{"qenet", "destroy", "tnet"})
	})
	s, err := readState("tnet")
	if err != nil {
		t.Fatal(err)
	}
	if s.Gateway == "" || s.Bridge == "" {
		t.Fatalf("bad state %+v", s)
	}
	// The control socket accepts `exec` — it and its parent dir must
	// be owner-only regardless of the creating process's umask.
	if fi, err := os.Stat(sockPath("tnet")); err == nil && fi.Mode().Perm() != 0o600 {
		t.Fatalf("control socket mode %o, want 600", fi.Mode().Perm())
	}
	if fi, err := os.Stat(netsDir()); err == nil && fi.Mode().Perm() != 0o700 {
		t.Fatalf("nets dir mode %o, want 700", fi.Mode().Perm())
	}
	// tap fd arrives usable
	rep, fd, err := ask("tnet", "tap")
	if err != nil || fd < 0 || !strings.HasPrefix(rep, "ok ") {
		t.Fatalf("tap: rep=%q fd=%d err=%v", rep, fd, err)
	}
	if fd >= 0 {
		unix.Close(fd)
	}
	// exec inside the netns
	rep, _, err = ask("tnet", "exec ip -o link show")
	if err != nil || !strings.Contains(rep, s.Bridge) {
		t.Fatalf("exec: %q %v", rep, err)
	}
	// second net coexists
	if rc := cmdCreate([]string{"tnet2", "--subnet", "10.98.0.0/24", "--no-dhcp"}); rc != 0 {
		t.Fatal("second net failed")
	}
	defer func() { run([]string{"qenet", "destroy", "tnet2"}) }()
	if len(listNets()) < 2 {
		t.Fatal("ls lost nets")
	}
	// stale row: dead pid self-prunes
	s.Pid = 99999999
	writeState(s)
	if _, err := readState("tnet"); err == nil {
		t.Fatal("dead holder must prune the row")
	}
}

// Regression for the live bug: a blocking `exec` must not wedge the
// control loop — status/tap/die must keep being served while a slow
// command is still running.
func TestExecDoesNotWedgeControlLoop(t *testing.T) {
	if rc := cmdCreate([]string{"wedge", "--subnet", "10.97.0.0/24", "--no-dhcp"}); rc != 0 {
		t.Skip("userns netns unavailable on this host")
	}
	t.Cleanup(func() { run([]string{"qenet", "destroy", "wedge"}) })

	// Fire a long-running exec in the background — it must not block
	// the handler for the requests below.
	done := make(chan struct{})
	go func() {
		defer close(done)
		ask("wedge", "exec sleep 8")
	}()
	// Let the agent pick it up, then prove the loop stays responsive.
	time.Sleep(300 * time.Millisecond)
	deadline := time.Now().Add(4 * time.Second)
	for i := 0; i < 20 && time.Now().Before(deadline); i++ {
		rep, _, err := ask("wedge", "status")
		if err != nil || !strings.HasPrefix(rep, "ok") {
			t.Fatalf("control loop wedged by exec: rep=%q err=%v", rep, err)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// create must refuse a subnet already owned by a live net and a
// malformed CIDR — silent collisions would twin the gateway IP.
// NET-07: a tap created with a vid lands on that VLAN — isolated
// from vid-1 guests/gateway on the same bridge.
func TestTapVlan(t *testing.T) {
	if rc := cmdCreate([]string{"vnet", "--no-dhcp"}); rc != 0 {
		t.Skip("userns netns unavailable on this host")
	}
	t.Cleanup(func() {
		run([]string{"qenet", "destroy", "vnet"})
	})
	rep, fd, err := ask("vnet", "tap 42")
	if err != nil || fd < 0 || !strings.HasPrefix(rep, "ok qetap") {
		t.Fatalf("tap vlan: rep=%q fd=%d err=%v", rep, fd, err)
	}
	if fd >= 0 {
		defer unix.Close(fd)
	}
	tap := strings.TrimPrefix(rep, "ok ")
	out, _, err := ask("vnet", "exec bridge vlan show dev "+tap)
	if err != nil || !strings.Contains(out, "42") || !strings.Contains(out, "PVID") {
		t.Fatalf("vlan show: %q %v", out, err)
	}
	if strings.Contains(out, " 1 ") {
		t.Fatalf("default vid still on port: %q", out)
	}
	// bad vid rejected
	if rep, _, err = ask("vnet", "tap 5000"); err == nil && !strings.HasPrefix(rep, "err") {
		t.Fatalf("vid 5000 accepted: %q", rep)
	}
}

// A non-/24 CIDR must produce a gateway with the *real* prefix —
// the old code hardcoded /24, silently misconfiguring the bridge.
func TestSubnetPrefixLive(t *testing.T) {
	if rc := cmdCreate([]string{"big", "--subnet", "10.93.0.0/16", "--no-dhcp"}); rc != 0 {
		t.Skip("userns netns unavailable on this host")
	}
	t.Cleanup(func() { run([]string{"qenet", "destroy", "big"}) })
	s, err := readState("big")
	if err != nil {
		t.Fatal(err)
	}
	if s.Gateway != "10.93.0.1/16" || s.Subnet != "10.93.0.0/16" {
		t.Fatalf("state = %+v, want gw 10.93.0.1/16 subnet 10.93.0.0/16", s)
	}
	out, _, err := ask("big", "exec ip -o addr show dev "+s.Bridge)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "10.93.0.1/16") {
		t.Fatalf("bridge addr missing /16: %q", out)
	}
}

// cksum is the Internet checksum (RFC 1071) over 16-bit words.
func cksum(b []byte) uint32 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^sum & 0xffff
}

// dhcpDiscover builds a minimal DHCPDISCOVER as a guest emits it onto
// the tap fd: eth + ipv4 + udp + bootp. Broadcast flag set so the
// server broadcasts its offer back onto the wire.
func dhcpDiscover(chaddr net.HardwareAddr, xid uint32) []byte {
	const bootpLen = 240 // fixed 236 + magic cookie 4
	// option 53 len 1 value 1 (DHCPDISCOVER); option 55 len 4
	// requesting subnet/router/lease; 255 end.
	opts := []byte{53, 1, 1, 55, 4, 1, 3, 6, 51, 255}
	udpLen := 8 + bootpLen + len(opts)
	ipLen := 20 + udpLen
	pkt := make([]byte, 14+ipLen)

	// ethernet
	copy(pkt[0:6], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	copy(pkt[6:12], chaddr)
	pkt[12], pkt[13] = 0x08, 0x00

	// ipv4
	ip := pkt[14:]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:4], uint16(ipLen))
	binary.BigEndian.PutUint16(ip[6:8], 0x4000) // DF
	ip[8] = 64
	ip[9] = 17 // UDP
	copy(ip[12:16], []byte{0, 0, 0, 0})
	copy(ip[16:20], []byte{255, 255, 255, 255})
	binary.BigEndian.PutUint16(ip[10:12], uint16(cksum(ip[:20])))

	// udp
	udp := ip[20:]
	binary.BigEndian.PutUint16(udp[0:2], 68)
	binary.BigEndian.PutUint16(udp[2:4], 67)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpLen))

	// bootp
	b := udp[8:]
	b[0] = 1 // op: request
	b[1] = 1 // htype ethernet
	b[2] = 6 // hlen
	binary.BigEndian.PutUint32(b[4:8], xid)
	binary.BigEndian.PutUint16(b[10:12], 0x8000) // broadcast flag
	copy(b[28:34], chaddr)                       // chaddr
	copy(b[236:240], []byte{99, 130, 83, 99})    // magic cookie
	copy(b[240:], opts)

	// udp checksum over pseudo-header + datagram
	var pseudo [12]byte
	copy(pseudo[0:4], ip[12:16])
	copy(pseudo[4:8], ip[16:20])
	pseudo[9] = 17
	binary.BigEndian.PutUint16(pseudo[10:12], uint16(udpLen))
	sum := cksum(append(append([]byte{}, pseudo[:]...), udp...))
	if sum == 0 {
		sum = 0xffff
	}
	binary.BigEndian.PutUint16(udp[6:8], uint16(sum))
	return pkt
}

// dhcpOffer parses a DHCPOFFER frame: returns yiaddr and the router
// (option 3) + subnet mask (option 1) when present.
func dhcpOffer(frame []byte) (yiaddr, router, mask net.IP, ok bool) {
	if len(frame) < 14+20+8+240+4 {
		return nil, nil, nil, false
	}
	if frame[12] != 0x08 || frame[13] != 0x00 {
		return nil, nil, nil, false
	}
	ip := frame[14:]
	if ip[9] != 17 {
		return nil, nil, nil, false
	}
	ihl := int(ip[0]&0x0f) * 4
	udp := ip[ihl:]
	if len(udp) < 8 || binary.BigEndian.Uint16(udp[2:4]) != 68 {
		return nil, nil, nil, false
	}
	b := udp[8:]
	if len(b) < 240 || b[0] != 2 ||
		!bytes.Equal(b[236:240], []byte{99, 130, 83, 99}) {
		return nil, nil, nil, false
	}
	yiaddr = net.IP(b[16:20])
	for i := 240; i+1 < len(b); {
		code, ln := int(b[i]), int(b[i+1])
		if code == 255 {
			break
		}
		if code == 0 { // pad
			i++
			continue
		}
		if i+2+ln > len(b) {
			break
		}
		switch code {
		case 1:
			mask = net.IP(append([]byte{}, b[i+2:i+2+ln]...))
		case 3:
			router = net.IP(append([]byte{}, b[i+2:i+2+ln]...))
		}
		i += 2 + ln
	}
	return yiaddr, router, mask, true
}

// End-to-end DHCP: a guest-side DHCPDISCOVER written to the tap fd
// (exactly what QEMU does) must draw a DHCPOFFER whose router option
// is the bare gateway IP — this exercises spawnDHCP for real (every
// other live test uses --no-dhcp) and would have caught the
// CIDR-suffixed router option.
func TestDHCPLeaseLive(t *testing.T) {
	if _, err := exec.LookPath("dnsmasq"); err != nil {
		t.Skip("dnsmasq not installed")
	}
	if rc := cmdCreate([]string{"dnet"}); rc != 0 {
		t.Skip("userns netns unavailable on this host")
	}
	t.Cleanup(func() { run([]string{"qenet", "destroy", "dnet"}) })

	rep, fdnum, err := ask("dnet", "tap")
	if err != nil || fdnum < 0 || !strings.HasPrefix(rep, "ok ") {
		t.Fatalf("tap: rep=%q fd=%d err=%v", rep, fdnum, err)
	}
	defer unix.Close(fdnum)
	tap := strings.TrimPrefix(rep, "ok ")

	chaddr, err := net.ParseMAC("52:54:00:12:34:56")
	if err != nil {
		t.Fatal(err)
	}
	frame := dhcpDiscover(chaddr, 0x51ab12cd)
	f := os.NewFile(uintptr(fdnum), tap)
	if _, err := f.Write(frame); err != nil {
		t.Fatalf("discover write: %v", err)
	}

	// Replies arrive asynchronously — read frames until a valid
	// DHCPOFFER shows up or the deadline passes.
	type result struct {
		yiaddr, router, mask net.IP
	}
	resCh := make(chan result, 4)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, err := f.Read(buf)
			if err != nil {
				return
			}
			if yi, rt, mk, ok := dhcpOffer(buf[:n]); ok {
				select {
				case resCh <- result{yi, rt, mk}:
				default:
				}
			}
		}
	}()

	deadline := time.After(15 * time.Second)
	for {
		select {
		case r := <-resCh:
			if !r.yiaddr.Equal(net.ParseIP("10.99.0.1")) &&
				!strings.HasPrefix(r.yiaddr.String(), "10.99.0.") {
				continue
			}
			if r.router == nil || !r.router.Equal(net.ParseIP("10.99.0.1")) {
				t.Fatalf("router option = %v, want 10.99.0.1", r.router)
			}
			if r.mask == nil || !r.mask.Equal(net.ParseIP("255.255.255.0")) {
				t.Fatalf("subnet option = %v, want 255.255.255.0", r.mask)
			}
			return
		case <-deadline:
			log, _, _ := ask("dnet", "exec tail -5 /home/alesanfe/.local/share/quickemu/nets/dnet.json.log 2>/dev/null")
			t.Fatalf("no DHCPOFFER within 15s (yiaddr/router/mask): agent log %q", log)
		}
	}
}

func TestCreateRejectsSubnetCollision(t *testing.T) {
	if rc := cmdCreate([]string{"col", "--subnet", "10.96.0.0/24", "--no-dhcp"}); rc != 0 {
		t.Skip("userns netns unavailable on this host")
	}
	t.Cleanup(func() { run([]string{"qenet", "destroy", "col"}) })
	if rc := cmdCreate([]string{"col2", "--subnet", "10.96.0.0/24", "--no-dhcp"}); rc == 0 {
		t.Fatal("duplicate subnet accepted")
	}
	if rc := cmdCreate([]string{"bad", "--subnet", "10.96.0.0/33", "--no-dhcp"}); rc == 0 {
		t.Fatal("invalid CIDR accepted")
	}
}
