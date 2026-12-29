//go:build !linux

package main

import (
	"fmt"
	"os"
)

// quickemu-net is a Linux managed-network agent: /dev/net/tun ioctls
// and network namespaces are Linux kernel facilities with no darwin,
// BSD or Windows analogue. Refuse clearly instead of compiling dead
// code.
func main() {
	fmt.Println("ERROR! quickemu-net requires a Linux host (tap/netns agent).")
	os.Exit(2)
}
