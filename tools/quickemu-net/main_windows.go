//go:build windows

package main

import (
	"fmt"
	"os"
)

// quickemu-net is a Linux managed-network agent: /dev/net/tun ioctls,
// network namespaces and SCM_RIGHTS fd-passing have no Windows
// analogue. Refuse clearly instead of compiling dead code.
func main() {
	fmt.Println("ERROR! quickemu-net requires a unix host (tap/netns agent) — see docs/windows-port-inventory.md.")
	os.Exit(2)
}
