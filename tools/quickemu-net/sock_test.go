//go:build linux

package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// sockPair wires a real unix datagram socket: listener + dialer.
// Returns the server conn and the client conn; sendReply is always
// invoked on the server side toward the client's bound address —
// the same shape as the agent replying to a request.
func sockPair(t *testing.T) (*net.UnixConn, *net.UnixConn, *net.UnixAddr) {
	t.Helper()
	dir := t.TempDir()
	laddr := &net.UnixAddr{Name: filepath.Join(dir, "a.sock"), Net: "unixgram"}
	ln, err := net.ListenUnixgram("unixgram", laddr)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	caddr := &net.UnixAddr{Name: filepath.Join(dir, "c.sock"), Net: "unixgram"}
	cli, err := net.DialUnix("unixgram", caddr, laddr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { cli.Close() })
	// Prime the socket so the client's address is bound before the
	// server replies (datagram sockets bind on first write otherwise).
	if _, err := cli.Write([]byte("ping")); err != nil {
		t.Fatalf("prime: %v", err)
	}
	if _, _, _, err := recvOne(ln); err != nil {
		t.Fatalf("prime recv: %v", err)
	}
	return ln, cli, caddr
}

func TestSendReplyText(t *testing.T) {
	srv, cli, caddr := sockPair(t)
	if err := sendReply(srv, caddr, "ok bridge0", -1); err != nil {
		t.Fatalf("sendReply: %v", err)
	}
	rep, fd, _, err := recvOne(cli)
	if err != nil {
		t.Fatalf("recvOne: %v", err)
	}
	if rep != "ok bridge0" || fd != -1 {
		t.Fatalf("rep=%q fd=%d", rep, fd)
	}
}

func TestSendReplyFD(t *testing.T) {
	srv, cli, caddr := sockPair(t)
	f, err := os.CreateTemp(t.TempDir(), "fdpass")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fd := int(f.Fd())
	if err := sendReply(srv, caddr, "ok tap7", fd); err != nil {
		t.Fatalf("sendReply fd: %v", err)
	}
	rep, rfd, _, err := recvOne(cli)
	if err != nil {
		t.Fatalf("recvOne: %v", err)
	}
	if rep != "ok tap7" {
		t.Fatalf("rep=%q", rep)
	}
	if rfd < 0 {
		t.Fatal("no fd received")
	}
	// The received fd is a dup in this process — verify it stats the
	// same inode as the sent file, then close it.
	var got, want unix.Stat_t
	if err := unix.Fstat(rfd, &got); err != nil {
		t.Fatalf("fstat received fd: %v", err)
	}
	if err := unix.Fstat(fd, &want); err != nil {
		t.Fatalf("fstat sent fd: %v", err)
	}
	if got.Ino != want.Ino {
		t.Fatalf("fd inode %d != sent %d", got.Ino, want.Ino)
	}
	unix.Close(rfd)
}

func TestVlanID(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"1", 1}, {"100", 100}, {"4094", 4094},
		{"", 0}, {"0", 0}, {"4095", 0}, {"-1", 0},
		{"abc", 0}, {"12x", 0}, {" 5", 0}, {"5 ", 0},
	}
	for _, c := range cases {
		if got := vlanID(c.in); got != c.want {
			t.Errorf("vlanID(%q)=%d want %d", c.in, got, c.want)
		}
	}
}
