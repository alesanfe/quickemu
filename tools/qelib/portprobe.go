package qelib

// portprobe.go — portable TCP occupancy evidence. Bind-only probes
// are unreliable on macOS/BSD because listener sockets use
// SO_REUSEADDR and wildcard binds can coexist with loopback listeners;
// a successful loopback connection is the unambiguous signal that the
// port is already serving traffic.

import (
	"net"
	"strconv"
	"time"
)

// TCPPortConnectBusy reports whether a TCP listener answers on
// loopback for port. Both loopback families are probed; unreachable
// or refused endpoints simply produce no evidence.
func TCPPortConnectBusy(port int) bool {
	p := strconv.Itoa(port)
	for _, host := range []string{"127.0.0.1", "::1"} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, p), 150*time.Millisecond)
		if err == nil {
			conn.Close()
			return true
		}
	}
	return false
}
