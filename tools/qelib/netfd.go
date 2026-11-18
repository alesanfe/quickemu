//go:build unix

package qelib

// netfd.go — client half of quickemu-net: asks the managed-network
// agent for a tap fd over its unix control socket (SCM_RIGHTS). An
// fd is namespace-agnostic — QEMU consumes it with -netdev tap,fd=N
// while the tap itself lives inside the agent's private netns.

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// NetTapFd requests one tap fd (already enslaved to the net's bridge)
// from the quickemu-net agent for name. The caller owns the fd and
// must close or hand it to the QEMU child.
func NetTapFd(name string) (int, error) {
	return netTap(name, "tap")
}

// NetTapFdVlan is NetTapFd plus a PVID: the agent places the tap on
// 802.1Q VLAN vid (1-4094) inside the managed bridge — L2-isolated
// from untagged/vid-1 guests on the same net.
func NetTapFdVlan(name string, vid int) (int, error) {
	return netTap(name, "tap "+strconv.Itoa(vid))
}

func netTap(name, req string) (int, error) {
	dir := filepath.Join(XDGData(), "quickemu", "nets")
	mine := fmt.Sprintf("%s.cli.%d", filepath.Join(dir, name+".sock"), os.Getpid())
	os.Remove(mine)
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: mine, Net: "unixgram"})
	if err != nil {
		return -1, err
	}
	defer c.Close()
	defer os.Remove(mine)
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.WriteToUnix([]byte(req),
		&net.UnixAddr{Name: filepath.Join(dir, name+".sock"), Net: "unixgram"}); err != nil {
		return -1, fmt.Errorf("qenet %s agent unreachable: %w", name, err)
	}
	buf := make([]byte, 256)
	oob := make([]byte, unix.CmsgSpace(4))
	n, oobn, _, _, err := c.ReadMsgUnix(buf, oob)
	if err != nil {
		return -1, err
	}
	if oobn > 0 {
		if cmsgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil {
			for _, m := range cmsgs {
				if fds, err := unix.ParseUnixRights(&m); err == nil && len(fds) > 0 {
					return fds[0], nil
				}
			}
		}
	}
	return -1, fmt.Errorf("qenet %s: %s", name, string(buf[:n]))
}
