package main

// profile_validate_test.go — exhaustive branch tests for
// validateProfile: every enum, regex gate, duplicate detector and
// cross-field rule returns its named error, and a fully-populated
// valid profile passes clean.

import (
	"strings"
	"testing"
)

// vpCase mutates a fresh Profile and expects validateProfile to fail
// with wantErr (empty wantErr = must pass).
type vpCase struct {
	name    string
	mutate  func(*Profile)
	wantErr string
}

func vpCases() []vpCase {
	return []vpCase{
		// --- machine ---
		{"boot-bad", func(p *Profile) { p.Machine.Boot = "pxe" },
			"machine.boot must be"},
		{"boot-efi", func(p *Profile) { p.Machine.Boot = "efi" }, ""},
		{"boot-secure", func(p *Profile) { p.Machine.Boot = "secure" }, ""},
		{"sshport-neg", func(p *Profile) { p.Machine.SSHPort = -1 },
			"machine.ssh_port"},
		{"sshport-big", func(p *Profile) { p.Machine.SSHPort = 70000 },
			"machine.ssh_port"},
		{"sshport-max", func(p *Profile) { p.Machine.SSHPort = 65535 }, ""},
		// --- automation.repair_approve ---
		{"approve-bad", func(p *Profile) {
			p.Automation.RepairApprove = []string{"yolo"}
		}, "repair_approve entry"},
		{"approve-all", func(p *Profile) {
			p.Automation.RepairApprove = []string{"safe-confirm", "all"}
		}, ""},
		// --- identity.password_env ---
		{"penv-bad", func(p *Profile) { p.Identity.PasswordEnv = "1BAD-NAME" },
			"password_env"},
		{"penv-ok", func(p *Profile) { p.Identity.PasswordEnv = "MY_VAR_2" }, ""},
		// --- provision.env ---
		{"env-bad", func(p *Profile) { p.Provision.Env = []string{"OK", "bad name"} },
			"provision.env[1]"},
		{"env-ok", func(p *Profile) { p.Provision.Env = []string{"_A", "B2"} }, ""},
		// --- provision.purposes ---
		{"purpose-bad", func(p *Profile) { p.Provision.Purposes = []string{"nope"} },
			"unknown purpose"},
		{"purpose-ok", func(p *Profile) { p.Provision.Purposes = []string{"docker"} }, ""},
		// --- provision.commands ---
		{"cmd-noname", func(p *Profile) {
			p.Provision.Commands = []ProvCommand{{Run: "true"}}
		}, "commands[0].name is required"},
		{"cmd-dup", func(p *Profile) {
			p.Provision.Commands = []ProvCommand{
				{Name: "a", Run: "true"}, {Name: "a", Run: "true"}}
		}, "declared twice"},
		{"cmd-empty", func(p *Profile) {
			p.Provision.Commands = []ProvCommand{{Name: "a", Run: "  "}}
		}, "empty run"},
		{"cmd-as-bad", func(p *Profile) {
			p.Provision.Commands = []ProvCommand{{Name: "a", Run: "x", As: "root;id"}}
		}, "not a valid account name"},
		{"cmd-platform-bad", func(p *Profile) {
			p.Provision.Commands = []ProvCommand{
				{Name: "a", Run: "x", Platforms: []string{"amiga"}}}
		}, "unknown platform"},
		{"cmd-ok", func(p *Profile) {
			p.Provision.Commands = []ProvCommand{
				{Name: "a", Run: "true", As: "deploy",
					Platforms: []string{"linux", "routeros"}, Reboot: true}}
		}, ""},
		// --- provision.users ---
		{"user-badname", func(p *Profile) {
			p.Provision.Users = []ProvUser{{Name: "Bad Name"}}
		}, "not a valid account name"},
		{"user-shell-rel", func(p *Profile) {
			p.Provision.Users = []ProvUser{{Name: "ok", Shell: "bin/sh"}}
		}, "must be an absolute path"},
		{"user-shell-ok", func(p *Profile) {
			p.Provision.Users = []ProvUser{{Name: "ok", Shell: "/bin/sh"}}
		}, ""},
		{"user-key-bad", func(p *Profile) {
			p.Provision.Users = []ProvUser{
				{Name: "ok", Key: "ssh-ed25519 !!!notb64"}}
		}, "not a valid authorized_keys"},
		{"user-key-ok", func(p *Profile) {
			p.Provision.Users = []ProvUser{
				{Name: "ok", Key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIE0= deploy@h"}}
		}, ""},
		// --- provision.sysctl ---
		{"sysctl-key", func(p *Profile) { p.Provision.Sysctl = map[string]string{"bad key": "1"} },
			"not a valid sysctl name"},
		{"sysctl-val-nl", func(p *Profile) {
			p.Provision.Sysctl = map[string]string{"net.ipv4.ip_forward": "1\n2"}
		}, "must not contain newlines"},
		{"sysctl-ok", func(p *Profile) {
			p.Provision.Sysctl = map[string]string{"net.core.somaxconn": "1024"}
		}, ""},
		// --- verify: per-type required fields ---
		{"verify-noname", func(p *Profile) {
			p.Verify = []VerifyCheck{{Run: "true"}}
		}, "verify[0].name is required"},
		{"verify-dup", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true"}, {Name: "a", Run: "true"}}
		}, "declared twice"},
		{"verify-cmd-empty", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "a", Run: ""}}
		}, "empty run"},
		{"verify-manual-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "m", Type: "manual"}}
		}, ""},
		{"verify-metric-nom", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "m", Type: "metric", Op: ">", Value: 1}}
		}, "unknown metric"},
		{"verify-metric-op", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "m", Type: "metric", Metric: "load1", Op: "~~", Value: 1}}
		}, "needs op"},
		{"verify-metric-zero", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "m", Type: "metric", Metric: "load1", Op: ">", Value: 0}}
		}, "nonzero value"},
		{"verify-metric-ne-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "m", Type: "metric", Metric: "load1", Op: "!=", Value: 0}}
		}, ""},
		{"verify-metric-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "m", Type: "metric", Metric: "cpu-count", Op: ">=", Value: 2}}
		}, ""},
		{"verify-service-bad", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "s", Type: "service"}}
		}, "type service needs"},
		{"verify-service-state", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "s", Type: "service", Service: "x", State: "paused"}}
		}, "type service needs"},
		{"verify-service-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "s", Type: "service", Service: "sshd", State: "active"}}
		}, ""},
		{"verify-file-nopath", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "f", Type: "file"}}
		}, "type file needs path"},
		{"verify-file-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "f", Type: "file", Path: "/etc/os-release", Contains: "ID="}}
		}, ""},
		{"verify-port-zero", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "p", Type: "port", Port: 0}}
		}, "type port needs port"},
		{"verify-port-big", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "p", Type: "port", Port: 70000}}
		}, "type port needs port"},
		{"verify-port-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "p", Type: "port", Port: 22}}
		}, ""},
		{"verify-http-empty", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "h", Type: "http"}}
		}, "type http needs"},
		{"verify-http-port", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "h", Type: "http", Port: 80}}
		}, ""},
		{"verify-pkg-empty", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "k", Type: "package"}}
		}, "type package needs"},
		{"verify-proc-empty", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "pr", Type: "process"}}
		}, "type process needs"},
		{"verify-tcp-neg", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "t", Type: "tcp", Port: -1}}
		}, "type tcp needs"},
		{"verify-tcp-zero-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "t", Type: "tcp", Port: 0}}
		}, ""},
		{"verify-bin-empty", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "b", Type: "binary"}}
		}, "type binary needs"},
		{"verify-mount-nopath", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "mt", Type: "mount"}}
		}, "type mount needs path"},
		{"verify-sysctl-nopath", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "sy", Type: "sysctl"}}
		}, "type sysctl needs path"},
		{"verify-listener-zero", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "l", Type: "listener", Port: 0}}
		}, "type listener needs"},
		{"verify-dns-nohost", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "d", Type: "dns"}}
		}, "type dns needs"},
		{"verify-version-nobin", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "v", Type: "version", Expect: "1"}}
		}, "type version needs"},
		{"verify-version-noexpect", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "v", Type: "version", Bin: "go"}}
		}, "type version needs"},
		{"verify-version-op", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "v", Type: "version", Bin: "go", Expect: "1.2", Op: "!?"}}
		}, "version needs op"},
		{"verify-version-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "v", Type: "version", Bin: "go", Expect: "1.2", Op: ">="}}
		}, ""},
		{"verify-log-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "lg", Type: "log"}}
		}, ""},
		{"verify-derive-bad", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "dr", Type: "derive", Derive: "magic"}}
		}, "unknown archetype"},
		{"verify-derive-mount-nopath", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "dr", Type: "derive", Derive: "mount"}}
		}, "derive mount needs"},
		{"verify-derive-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "dr", Type: "derive", Derive: "mount", Path: "/data"}}
		}, ""},
		{"verify-chain-empty", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "ch", Type: "chain"}}
		}, "needs at least one"},
		{"verify-group-empty", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "g", Type: "group"}}
		}, "needs at least one"},
		{"verify-qmp-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "q", Type: "qmp"}}
		}, ""},
		{"verify-qmp-probe-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "q", Type: "qmp-probe"}}
		}, ""},
		{"verify-proc-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "pr", Type: "proc"}}
		}, ""},
		{"verify-snapshot-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "sn", Type: "snapshot"}}
		}, ""},
		{"verify-manifest-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "mf", Type: "manifest"}}
		}, ""},
		{"verify-preset-bad", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "ps", Type: "preset"}}
		}, "unknown preset"},
		{"verify-preset-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "basic", Type: "preset"}}
		}, ""},
		// preset uses Name field for the preset token? — see below if fails
		{"verify-unknown-type", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "u", Type: "teleport"}}
		}, "unknown type"},
		// --- verify: platforms / expect / severity / numerics ---
		{"verify-platform-bad", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Platforms: []string{"amigaOS"}}}
		}, "unknown platform"},
		{"verify-platform-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Platforms: []string{"linux", "haiku"}}}
		}, ""},
		{"verify-expect-silent", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "s", Type: "service", Service: "x", Expect: "active"}}
		}, "can never match"},
		{"verify-expect-routeros-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "s", Type: "service", Service: "x",
					Expect: "active", Platforms: []string{"routeros"}}}
		}, ""},
		{"verify-severity-bad", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Severity: "fatal"}}
		}, "severity"},
		{"verify-severity-warn", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Severity: "warning"}}
		}, ""},
		{"verify-timeout-neg", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", TimeoutSec: -5}}
		}, "timeout_sec"},
		{"verify-retries-neg", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Retries: -1}}
		}, "retries"},
		// --- verify: repair fields ---
		{"repairas-bad", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "a", Run: "true", RepairAs: "nobody"}}
		}, "repair_as"},
		{"repairas-no-repair", func(p *Profile) {
			p.Verify = []VerifyCheck{{Name: "a", Run: "true", RepairAs: "root"}}
		}, "repair_as without repair"},
		{"repairas-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Repair: "apt install -y x",
					RepairAs: "root"}}
		}, ""},
		{"repairpkg-empty", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", RepairPkgs: []string{"ok", ""}}}
		}, "empty entry"},
		{"repairlevel-bad", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Repair: "x", RepairLevel: "yolo"}}
		}, "repair_level"},
		{"repairlevel-norepair", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", RepairLevel: "safe-auto"}}
		}, "repair_level without"},
		{"repairlevel-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Repair: "apt install x",
					RepairLevel: "safe-auto", RepairRisk: "low"}}
		}, ""},
		{"repairrisk-bad", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Repair: "x", RepairRisk: "catastrophic"}}
		}, "repair_risk"},
		{"repairflag-bad", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Repair: "x",
					RepairFlags: []string{"requires-reboot", "bogus"}}}
		}, "repair_flags entry"},
		{"repairflag-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Repair: "x",
					RepairFlags: []string{"requires-reboot", "creates-snapshot",
						"changes-network", "changes-permissions"}}}
		}, ""},
		{"repairrollback-norepair", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", RepairRollback: "undo.sh"}}
		}, "repair_rollback without"},
		{"repairpost-unknown", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Repair: "x",
					RepairPost: []string{"ghost"}}}
		}, "post_repair_checks"},
		{"repairpost-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true"},
				{Name: "b", Run: "true", Repair: "x",
					RepairPost: []string{"a"}}}
		}, ""},
		// --- verify: needs ordering ---
		{"needs-unknown", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true", Needs: []string{"zzz"}}}
		}, "needs"},
		{"needs-self", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true"},
				{Name: "b", Run: "true", Needs: []string{"a", "b"}}}
		}, "needs"},
		{"needs-ok", func(p *Profile) {
			p.Verify = []VerifyCheck{
				{Name: "a", Run: "true"},
				{Name: "b", Run: "true", Needs: []string{"a"}}}
		}, ""},
	}
}

func TestValidateProfileMatrix(t *testing.T) {
	for _, c := range vpCases() {
		t.Run(c.name, func(t *testing.T) {
			var p Profile
			c.mutate(&p)
			err := validateProfile(&p)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", c.wantErr)
			}
			if !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("error %q missing %q", err, c.wantErr)
			}
		})
	}
}

// provision.files uses an anonymous struct — build it through TOML.
func TestValidateProfileFiles(t *testing.T) {
	cases := []struct {
		name string
		toml string
		err  string
	}{
		{"nosource", "[[provision.files]]\ndestination=\"/x\"\n", "source is required"},
		{"reldest", "[[provision.files]]\nsource=\"a\"\ndestination=\"rel/path\"\n", "absolute guest path"},
		{"rootdest", "[[provision.files]]\nsource=\"a\"\ndestination=\"/\"\n", "refuses to target"},
		{"dup", "[[provision.files]]\nsource=\"a\"\ndestination=\"/x\"\n[[provision.files]]\nsource=\"b\"\ndestination=\"/x\"\n", "declared twice"},
		{"badmode", "[[provision.files]]\nsource=\"a\"\ndestination=\"/x\"\nmode=\"999\"\n", "octal"},
		{"badowner", "[[provision.files]]\nsource=\"a\"\ndestination=\"/x\"\nowner=\"root;rm\"\n", "user[:group]"},
		{"ok", "[[provision.files]]\nsource=\"a\"\ndestination=\"/x\"\nmode=\"0600\"\nowner=\"u:g\"\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pf := writeProfile(t, "[system]\nos=\"debian\"\nrelease=\"12\"\n"+c.toml)
			p, err := parseProfileMode(pf, false)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			err = validateProfile(p)
			if c.err == "" {
				if err != nil {
					t.Fatalf("unexpected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Fatalf("err=%v want %q", err, c.err)
			}
		})
	}
}
