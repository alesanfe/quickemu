package qelib

// hooks.go — QE-438: lifecycle hook execution. Conf keys
// hook_pre_start/hook_post_start/hook_pre_stop/hook_post_stop carry
// shell command strings that fire at the four lifecycle points:
//
//	pre_start   launcher, before QEMU spawns — FAIL-CLOSED: a nonzero
//	            exit or timeout aborts the launch.
//	post_start  launcher, after the spawn liveness probe passes —
//	            warn-only.
//	pre_stop    CLI stop actions, before the quit/kill/powerdown
//	            request — warn-only: a broken hook must never brick
//	            the user's ability to stop their own VM.
//	post_stop   reaper, when the QEMU process is confirmed gone —
//	            however it died (quit, kill, ACPI, guest poweroff,
//	            crash). Warn-only, output lands in the VM log.
//
// Hooks execute through sh -c with the QE_HOOK_* environment below
// and inherit the parent's stdout/stderr (the terminal in launcher/
// CLI, the VM log in the reaper). QE_NO_HOOKS=<non-empty> disables
// every hook everywhere — the escape hatch for a fail-closed
// pre_start hook that itself broke, mentioned in the error text.
//
// The timeout comes from the optional hook_timeout conf key (seconds,
// default 30): backup-style pre_stop hooks legitimately take minutes,
// so a fixed short timeout would break real use while no timeout at
// all would hang launches forever.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Hook events — the closed vocabulary consumers switch on.
const (
	HookPreStart  = "pre_start"
	HookPostStart = "post_start"
	HookPreStop   = "pre_stop"
	HookPostStop  = "post_stop"
)

// HookEnvNoHooks is the escape-hatch variable — any non-empty value
// disables every hook in every binary.
const HookEnvNoHooks = "QE_NO_HOOKS"

// HookConfKey maps an event to its conf key — pure for testing.
func HookConfKey(event string) string { return "hook_" + event }

// HooksDisabled reports the escape hatch — pure for testing.
func HooksDisabled() bool { return os.Getenv(HookEnvNoHooks) != "" }

// HookTimeout parses the hook_timeout conf value: seconds, default
// 30, invalid or non-positive falls back to the default rather than
// disabling the guard. Pure for testing.
func HookTimeout(confval string) time.Duration {
	const def = 30 * time.Second
	if confval == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(confval))
	if err != nil || n <= 0 {
		return def
	}
	return time.Duration(n) * time.Second
}

// HookEnv builds the QE_HOOK_* variable set every hook receives —
// pure for testing.
func HookEnv(event, vmName, vmDir, confPath string) []string {
	return []string{
		"QE_HOOK_EVENT=" + event,
		"QE_VM_NAME=" + vmName,
		"QE_VM_DIR=" + vmDir,
		"QE_VM_CONF=" + confPath,
	}
}

// RunHook executes one hook command through sh -c. Empty command or
// the escape hatch is a silent no-op (nil). The hook inherits the
// caller's stdout/stderr and runs with the VM dir as working
// directory; a timeout kills the shell. The error text names the
// event and the exit state so callers can wrap it without re-
// diagnosing.
func RunHook(event, command, vmName, vmDir, confPath string, timeout time.Duration) error {
	command = strings.TrimSpace(command)
	if command == "" || HooksDisabled() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Env = append(os.Environ(), HookEnv(event, vmName, vmDir, confPath)...)
	cmd.Dir = vmDir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("hook %s timed out after %s", event, timeout)
	}
	if err != nil {
		return fmt.Errorf("hook %s failed: %w", event, err)
	}
	return nil
}
