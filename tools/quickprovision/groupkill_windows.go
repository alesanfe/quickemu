//go:build windows

package main

import "os/exec"

// groupKill: no POSIX process groups on Windows — the honest
// fallback kills just the direct child (grandchildren may linger;
// the host is gated upstream anyway).
func groupKill(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
}

// janitorDetach: Windows has no sessions to escape — the janitor is
// already a separate process tree from the runner.
func janitorDetach(cmd *exec.Cmd) {}
