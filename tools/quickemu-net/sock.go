//go:build linux

package main

// sock.go — datagram control socket + SCM_RIGHTS fd passing between
// the CLI/launcher (outside the netns) and the agent (inside).
//
// Requests are single datagrams "verb arg..." → reply datagrams
// "ok ..." or "err ..."; `tap` replies carry the tap fd as ancillary
// data — an fd is namespace-agnostic, QEMU consumes it from outside
// with -netdev tap,fd=N.

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

func sockPath(name string) string {
	return filepath.Join(netsDir(), name+".sock")
}

// sendReply writes reply text and optionally one fd.
func sendReply(c *net.UnixConn, to *net.UnixAddr, text string, fd int) error {
	if fd >= 0 {
		_, _, err := c.WriteMsgUnix([]byte(text), unix.UnixRights(fd), to)
		return err
	}
	_, err := c.WriteToUnix([]byte(text), to)
	return err
}

// recvOne reads one datagram + any passed fd. The buffer must hold
// the largest legitimate message — exec replies are capped at
// maxExecReply agent-side — or the kernel truncates silently and the
// caller executes/sees a different payload than was sent.
func recvOne(c *net.UnixConn) (string, int, *net.UnixAddr, error) {
	buf := make([]byte, 256<<10)
	oob := make([]byte, unix.CmsgSpace(4))
	n, oobn, _, from, err := c.ReadMsgUnix(buf, oob)
	if err != nil {
		return "", -1, nil, err
	}
	fd := -1
	if oobn > 0 {
		if cmsgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil {
			for _, m := range cmsgs {
				if fds, err := unix.ParseUnixRights(&m); err == nil && len(fds) > 0 {
					fd = fds[0]
				}
			}
		}
	}
	return string(buf[:n]), fd, from, nil
}

// ask sends one request to the agent and returns reply + optional fd.
// The client binds an ephemeral path so the agent can reply.
func ask(name, req string) (string, int, error) {
	mine := fmt.Sprintf("%s.cli.%d", sockPath(name), os.Getpid())
	os.Remove(mine)
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: mine, Net: "unixgram"})
	if err != nil {
		return "", -1, err
	}
	defer c.Close()
	defer os.Remove(mine)
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.WriteToUnix([]byte(req),
		&net.UnixAddr{Name: sockPath(name), Net: "unixgram"}); err != nil {
		return "", -1, fmt.Errorf("agent %s unreachable: %w", name, err)
	}
	text, fd, _, err := recvOne(c)
	return text, fd, err
}
