// misc_cov_test.go — coverage of small emit/parse helpers left at 0%.
package main

import (
	"errors"
	"strings"
	"testing"

	qga "github.com/alesanfe/quickemu/tools/quickemu-qga"
)

func TestReqCmd(t *testing.T) {
	old := cli.actions
	defer func() { cli.actions = old }()
	for in, want := range map[string]string{
		"":           "vm.started",
		"delete_vm":  "vm.delete",
		"start":      "vm.start",
		"screenshot": "vm.screenshot",
	} {
		if in == "" {
			cli.actions = nil
		} else {
			cli.actions = []string{in}
		}
		if got := reqCmd(); got != want {
			t.Fatalf("actions=%v reqCmd=%q want %q", cli.actions, got, want)
		}
	}
}

func TestParseConfigArgs(t *testing.T) {
	file, dry, hist, pos := parseConfigArgs(
		[]string{"--vm", "a.conf", "--dry-run", "--history", "h", "extra"}, "", false)
	if file != "a.conf" || !dry || hist != "h" || len(pos) != 1 || pos[0] != "extra" {
		t.Fatalf("file=%q dry=%v hist=%q pos=%v", file, dry, hist, pos)
	}
	// Positional .conf is promoted to file.
	file, _, _, pos = parseConfigArgs([]string{"b.conf", "k=v"}, "", false)
	if file != "b.conf" || len(pos) != 1 || pos[0] != "k=v" {
		t.Fatalf("positional promote: file=%q pos=%v", file, pos)
	}
	// Non-conf positional stays positional.
	_, _, _, pos = parseConfigArgs([]string{"k=v"}, "", false)
	if len(pos) != 1 || pos[0] != "k=v" {
		t.Fatalf("pos=%v", pos)
	}
}

func TestEmitHotplugResult(t *testing.T) {
	old := cli.outFmt
	cli.outFmt = "json"
	defer func() { cli.outFmt = old }()
	out := captureOut(t, func() {
		if rc := emitHotplugResult("vm.hotplug", "", nil,
			map[string]any{"device": "usb"}); rc != 0 {
			t.Fatal("success must rc 0")
		}
	})
	if !strings.Contains(out, `"ok":true`) && !strings.Contains(out, `"device"`) {
		t.Fatalf("ok envelope %q", out)
	}
	// QMP envelope errors pass through verbatim.
	out = captureOut(t, func() {
		if rc := emitHotplugResult("vm.hotplug",
			`{"errors":[{"code":"QMP_BAD"}]}`, errors.New("x"), nil); rc != 1 {
			t.Fatal("error must rc 1")
		}
	})
	if !strings.Contains(out, "QMP_BAD") {
		t.Fatalf("passthrough envelope %q", out)
	}
	// Non-JSON output degrades to a generic fail.
	out = captureOut(t, func() {
		emitHotplugResult("vm.hotplug", "not-json", errors.New("boom"), nil)
	})
	if !strings.Contains(out, "QMP_FAILED") {
		t.Fatalf("fail envelope %q", out)
	}
}

func TestSSHUsageText(t *testing.T) {
	old := cli.outFmt
	cli.outFmt = "text"
	defer func() { cli.outFmt = old }()
	out := captureOut(t, func() { sshUsage() })
	for _, want := range []string{"ssh commands:", "scp ", "sftp "} {
		if !strings.Contains(out, want) {
			t.Fatalf("usage missing %q", want)
		}
	}
}

func TestSSHFailCodes(t *testing.T) {
	old := cli.outFmt
	cli.outFmt = "json"
	defer func() { cli.outFmt = old }()
	for err, want := range map[error]string{
		qga.ErrSocketMissing:      "channel_missing",
		qga.ErrAgentUnreachable:   "channel_unreachable",
		qga.ErrAgentNotReady:      "agent_not_ready",
		qga.ErrTimeout:            "timeout",
		errors.New("other thing"): "ssh_error",
	} {
		rc := 0
		out := captureOut(t, func() { rc = sshFail("ssh", err) })
		if rc == 0 || !strings.Contains(out, want) {
			t.Fatalf("err=%v rc=%d out=%q want code %q", err, rc, out, want)
		}
	}
}
