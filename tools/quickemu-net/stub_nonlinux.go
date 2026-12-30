//go:build !linux

package main

import (
	"fmt"
	"os"
)

// quickemu-net is a Linux managed-network agent: /dev/net/tun ioctls
// and network namespaces are Linux kernel facilities with no darwin,
// BSD or Windows analogue. Usage handling remains portable — help and
// malformed invocations must satisfy the same CLI contract on every
// host — while real verbs refuse clearly instead of compiling dead
// code.
func main() {
	os.Exit(runNonLinux(os.Args))
}

func runNonLinux(argv []string) int {
	if len(argv) < 2 {
		return usageNonLinux()
	}
	switch argv[1] {
	case "agent", "fwdserv", "create", "tap", "status", "destroy", "exec",
		"expose", "edit", "doctor", "ls", "check":
		fmt.Println("ERROR! quickemu-net requires a Linux host (tap/netns agent).")
		return 2
	default:
		return usageNonLinux()
	}
}

func usageNonLinux() int {
	fmt.Fprint(os.Stderr, usageText)
	return 64
}
