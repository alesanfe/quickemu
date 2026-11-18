//go:build windows

package qelib

import "fmt"

// errNoUnix: shared refusal for unix-only transports/features.
func errNoUnix(what string) error {
	return fmt.Errorf("%s requires a unix host — see docs/windows-port-inventory.md", what)
}
