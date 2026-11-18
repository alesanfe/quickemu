package main

import "testing"

// Preset expansion must never emit an unrestricted Linux-only check —
// on a macOS or Windows guest those are guaranteed required failures.
// Host-side probes stay unrestricted; POSIX commands cover linux+macos.
func TestVerifyPresetPlatforms(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "h"
	for _, c := range verifyPreset("basic", &p) {
		host := c.Type == "proc" || c.Type == "tcp" || c.Type == "qmp"
		if host && len(c.Platforms) != 0 {
			t.Errorf("host check %s should run platform-free, got %v",
				c.Name, c.Platforms)
		}
		linuxOnly := map[string]bool{
			"os-detected": true, "network-interface-up": true,
			"default-route": true, "network-dns": true,
			"clock-synchronized": true, "failed-services": true,
			"machine-id": true,
		}
		if linuxOnly[c.Name] {
			if len(c.Platforms) != 1 || c.Platforms[0] != "linux" {
				t.Errorf("linux-only check %s missing platforms, got %v",
					c.Name, c.Platforms)
			}
		}
	}
	// Windows guests get NO ssh shell checks — `true` is not PowerShell.
	var win Profile
	win.System.OS = "windows"
	win.Identity.Hostname = "h"
	for _, c := range verifyPreset("basic", &win) {
		if c.Type == "command" && len(c.Platforms) == 0 {
			t.Errorf("unrestricted command %s would run on windows", c.Name)
		}
	}
}
