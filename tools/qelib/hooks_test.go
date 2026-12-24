package qelib

// QE-438: hook engine — timeout parsing, env construction, execution
// semantics (fail/pass/timeout/escape hatch).

import (
	"strings"
	"testing"
	"time"
)

func TestHookTimeout(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Duration
	}{
		{"", 30 * time.Second},
		{"45", 45 * time.Second},
		{" 120 ", 120 * time.Second},
		{"0", 30 * time.Second},   // non-positive falls back
		{"-5", 30 * time.Second},  // negative falls back
		{"abc", 30 * time.Second}, // invalid falls back
		{"1.5", 30 * time.Second}, // non-integer falls back
	} {
		if got := HookTimeout(tc.in); got != tc.want {
			t.Errorf("HookTimeout(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestHookEnv(t *testing.T) {
	env := HookEnv(HookPreStart, "vm1", "/dir", "/conf")
	joined := strings.Join(env, "|")
	for _, want := range []string{
		"QE_HOOK_EVENT=pre_start", "QE_VM_NAME=vm1",
		"QE_VM_DIR=/dir", "QE_VM_CONF=/conf",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("env missing %q: %v", want, env)
		}
	}
}

func TestHookConfKey(t *testing.T) {
	if HookConfKey(HookPreStart) != "hook_pre_start" {
		t.Fatal("key shape drifted")
	}
}

func TestRunHookEmptyNoop(t *testing.T) {
	if err := RunHook(HookPreStart, "", "vm", "/tmp", "/c", time.Second); err != nil {
		t.Fatal("empty hook must be a no-op")
	}
	if err := RunHook(HookPreStart, "   ", "vm", "/tmp", "/c", time.Second); err != nil {
		t.Fatal("blank hook must be a no-op")
	}
}

func TestRunHookPassFail(t *testing.T) {
	if err := RunHook(HookPreStart, "true", "vm", "/tmp", "/c", 5*time.Second); err != nil {
		t.Fatalf("true must pass: %v", err)
	}
	err := RunHook(HookPreStart, "exit 3", "vm", "/tmp", "/c", 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "pre_start") {
		t.Fatalf("failure must name the event: %v", err)
	}
}

func TestRunHookTimeout(t *testing.T) {
	err := RunHook(HookPostStop, "sleep 5", "vm", "/tmp", "/c", 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("hung hook must time out: %v", err)
	}
}

func TestRunHookEscapeHatch(t *testing.T) {
	t.Setenv(HookEnvNoHooks, "1")
	// Would fail without the hatch — must no-op instead.
	if err := RunHook(HookPreStart, "exit 1", "vm", "/tmp", "/c", time.Second); err != nil {
		t.Fatal("QE_NO_HOOKS must disable execution")
	}
}

func TestRunHookEnvVisible(t *testing.T) {
	// The hook sees the QE_HOOK_* variables — probe one the shell can
	// test without printing (output goes to the test's stdout).
	err := RunHook(HookPreStart, `test "$QE_HOOK_EVENT" = "pre_start" && test "$QE_VM_NAME" = "vmx"`, "vmx", "/tmp", "/c", 5*time.Second)
	if err != nil {
		t.Fatalf("hook env must be visible inside the shell: %v", err)
	}
}
