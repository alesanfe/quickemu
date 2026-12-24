// args_parse_flags_test.go — BL-0901/0902: snapshot and conf flag
// families. Non-exiting branches are driven through argParser
// directly; os.Exit branches go through the QE_HELPER re-exec.
package main

import (
	"os"
	"path/filepath"
	"testing"
)

// resetCLI zeroes the cli fields the parse helpers mutate and
// restores them on cleanup. cliCtx embeds confCache (a sync.Mutex),
// so the struct can't be copied wholesale — fields are snapshotted
// individually.
func resetCLI(t *testing.T) {
	t.Helper()
	type saved struct {
		vmConf, outFmt               string
		actions                      []string
		confOpts, extra              map[string]string
		shortcutOpts                 []string
		snapshotAct, snapshotTag     string
		snapshotNewTag, snapshotDest string
		snapshotLinked, memFlag      bool
		quiesceFlag                  bool
		snapshotDesc, policyVerb     string
		statusQuoFlag, dryRunFlag    bool
		guest                        guestState
		ssh                          sshState
	}
	old := saved{
		vmConf: cli.vmConf, outFmt: cli.outFmt, actions: cli.actions,
		confOpts: cli.confOpts, extra: cli.extra,
		shortcutOpts: cli.shortcutOpts,
		snapshotAct:  cli.snapshotAct, snapshotTag: cli.snapshotTag,
		snapshotNewTag: cli.snapshotNewTag, snapshotDest: cli.snapshotDest,
		snapshotLinked: cli.snapshotLinked, memFlag: cli.memFlag,
		quiesceFlag: cli.quiesceFlag, snapshotDesc: cli.snapshotDesc,
		policyVerb: cli.policyVerb, statusQuoFlag: cli.statusQuoFlag,
		dryRunFlag: cli.dryRunFlag, guest: cli.guest, ssh: cli.ssh,
	}
	cli.vmConf, cli.outFmt = "", "text"
	cli.actions, cli.shortcutOpts = nil, nil
	cli.confOpts = map[string]string{}
	cli.extra = map[string]string{}
	cli.snapshotAct, cli.snapshotTag, cli.snapshotNewTag = "", "", ""
	cli.snapshotDest, cli.snapshotDesc, cli.policyVerb = "", "", ""
	cli.snapshotLinked, cli.memFlag, cli.quiesceFlag = false, false, false
	cli.statusQuoFlag = false
	cli.dryRunFlag = false
	cli.guest = guestState{}
	cli.ssh = sshState{}
	t.Cleanup(func() {
		cli.vmConf, cli.outFmt = old.vmConf, old.outFmt
		cli.actions, cli.shortcutOpts = old.actions, old.shortcutOpts
		cli.confOpts, cli.extra = old.confOpts, old.extra
		cli.snapshotAct, cli.snapshotTag, cli.snapshotNewTag =
			old.snapshotAct, old.snapshotTag, old.snapshotNewTag
		cli.snapshotDest, cli.snapshotDesc, cli.policyVerb =
			old.snapshotDest, old.snapshotDesc, old.policyVerb
		cli.snapshotLinked, cli.memFlag, cli.quiesceFlag =
			old.snapshotLinked, old.memFlag, old.quiesceFlag
		cli.statusQuoFlag = old.statusQuoFlag
		cli.dryRunFlag = old.dryRunFlag
		cli.guest = old.guest
		cli.ssh = old.ssh
	})
}

// feedSnapshot runs each arg through parseSnapshotFlags like
// parseArgs does; returns false when the flag was unhandled.
func feedSnapshot(args []string) bool {
	for i := 0; i < len(args); i++ {
		p := &argParser{args: args, i: i}
		if !parseSnapshotFlags(p, args[i]) {
			return false
		}
		i = p.i // honour val() consumption
	}
	return true
}

func feedConf(args []string) bool {
	for i := 0; i < len(args); i++ {
		p := &argParser{args: args, i: i}
		if !parseConfFlags(p, args[i]) {
			return false
		}
		i = p.i
	}
	return true
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestParseSnapshotFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
		act  string
	}{
		{"tree", []string{"--snapshot-tree"}, "snapshot_tree"},
		{"verify", []string{"--snapshot-verify"}, "snapshot_verify"},
		{"info", []string{"--snapshot", "info"}, "snapshot_cmd"},
		{"list", []string{"--snapshot", "list"}, "snapshot_cmd"},
		{"rename", []string{"--snapshot", "rename", "old", "new"}, "snapshot_cmd"},
		{"fork", []string{"--snapshot", "fork", "par", "br"}, "snapshot_cmd"},
		{"export", []string{"--snapshot", "export", "t1", "/tmp/dest"}, "snapshot_cmd"},
		{"export-linked", []string{"--snapshot", "export", "t1", "/tmp/d", "--linked"}, "snapshot_cmd"},
		{"desc", []string{"--snapshot", "desc", "t1", "my note"}, "snapshot_cmd"},
		{"create", []string{"--snapshot-create", "pre"}, "snapshot_create"},
		{"apply", []string{"--snapshot-apply", "pre"}, "snapshot_apply"},
		{"delete", []string{"--snapshot-delete", "pre"}, "snapshot_delete"},
		{"list", []string{"--snapshot-list"}, "snapshot_list"},
		{"backup-incr", []string{"--backup-incr"}, "backup_incr"},
		{"backup-incr-list", []string{"--backup-incr-list"}, "backup_incr_list"},
		{"policy-default", []string{"--snapshot-policy"}, "snapshot_policy"},
		{"policy-status", []string{"--snapshot-policy", "status"}, "snapshot_policy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resetCLI(t)
			if !feedSnapshot(c.args) {
				t.Fatalf("%v not handled", c.args)
			}
			if c.act != "" && !containsStr(cli.actions, c.act) {
				t.Fatalf("actions %v missing %q", cli.actions, c.act)
			}
		})
	}
}

func TestParseSnapshotFlagValues(t *testing.T) {
	resetCLI(t)
	feedSnapshot([]string{"--snapshot", "rename", "old", "new"})
	if cli.snapshotAct != "rename" || cli.snapshotTag != "old" ||
		cli.snapshotNewTag != "new" {
		t.Fatalf("rename: act=%q tag=%q new=%q",
			cli.snapshotAct, cli.snapshotTag, cli.snapshotNewTag)
	}

	resetCLI(t)
	feedSnapshot([]string{"--snapshot", "export", "tg", "/d", "--linked"})
	if cli.snapshotTag != "tg" || cli.snapshotDest != "/d" || !cli.snapshotLinked {
		t.Fatalf("export: tag=%q dest=%q linked=%v",
			cli.snapshotTag, cli.snapshotDest, cli.snapshotLinked)
	}

	resetCLI(t)
	feedSnapshot([]string{"--snapshot", "desc", "tg", "note text"})
	if cli.snapshotTag != "tg" || cli.snapshotDesc != "note text" {
		t.Fatalf("desc: tag=%q desc=%q", cli.snapshotTag, cli.snapshotDesc)
	}

	resetCLI(t)
	feedSnapshot([]string{"--snapshot-policy", "units"})
	if cli.policyVerb != "units" {
		t.Fatalf("policyVerb=%q", cli.policyVerb)
	}

	resetCLI(t)
	feedSnapshot([]string{"--memory", "--quiesce", "--snapshot-desc", "d"})
	if !cli.memFlag || !cli.quiesceFlag || cli.snapshotDesc != "d" {
		t.Fatalf("mem/quiesce/desc: %v %v %q", cli.memFlag, cli.quiesceFlag, cli.snapshotDesc)
	}

	// Unknown flag in the family → unhandled.
	resetCLI(t)
	if feedSnapshot([]string{"--snapshot-zzz"}) {
		t.Fatal("unknown snapshot flag accepted")
	}
}

// os.Exit branches of parseSnapshotFlags via the helper re-exec.
func TestParseSnapshotFlagErrors(t *testing.T) {
	stubTools(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "m.conf")
	if err := os.WriteFile(conf, []byte("viewer=\"none\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
	}{
		{"snapshot-no-action", []string{"--vm", conf, "--snapshot"}},
		{"rename-missing-new", []string{"--vm", conf, "--snapshot", "rename", "onlyold"}},
		{"fork-missing-new", []string{"--vm", conf, "--snapshot", "fork", "onlypar"}},
		{"export-missing-dest", []string{"--vm", conf, "--snapshot", "export", "tagonly"}},
		{"desc-missing-tag", []string{"--vm", conf, "--snapshot", "desc"}},
		{"act-missing-tag", []string{"--vm", conf, "--snapshot", "create"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, rc := runMain(t, c.args...)
			if rc != 1 {
				t.Fatalf("rc=%d want 1", rc)
			}
		})
	}
}

func TestParseConfFlags(t *testing.T) {
	resetCLI(t)
	feedConf([]string{"--width", "1920", "--usb-passthrough", "0525:7664",
		"--extra_args", "-a", "--extra_args", "-b"})
	if cli.confOpts["width"] != "1920" {
		t.Fatalf("width=%q", cli.confOpts["width"])
	}
	// usb-passthrough feeds the usb_devices list key; extra_args accumulates.
	if cli.confOpts["usb_devices"] != "0525:7664" {
		t.Fatalf("usb_devices=%q", cli.confOpts["usb_devices"])
	}
	if cli.confOpts["extra_args"] != "-a -b" {
		t.Fatalf("extra_args=%q", cli.confOpts["extra_args"])
	}
	if len(cli.shortcutOpts) == 0 {
		t.Fatal("shortcutOpts not accumulated")
	}

	// Valued keys land under their conf names.
	for _, c := range []struct{ flag, val, key string }{
		{"--status-quo", "", "snapshot"},
		{"--offline", "", "network"},
		{"--display", "spice", "display"},
		{"--access", "ssh", "access"},
		{"--public-dir", "/tmp/p", "public_dir"},
		{"--monitor", "telnet", "monitor"},
		{"--incoming", "tcp:0", "incoming"},
		{"--serial", "file:/tmp/s", "serial"},
		{"--viewer", "none", "viewer"},
		{"--keyboard_layout", "es", "keyboard_layout"},
		{"--cpu-pinning", "1-4", "cpu_pinning"},
		{"--keyboard", "us", "keyboard"},
		{"--mouse", "ps2", "mouse"},
		{"--sound-card", "ac97", "sound_card"},
		{"--sound-duplex", "full", "sound_duplex"},
		{"--height", "1080", "height"},
		{"--ssh-access", "key", "ssh_access"},
		{"--ssh-port", "2222", "ssh_port"},
		{"--spice-port", "5900", "spice_port"},
		{"--monitor-telnet-host", "127.0.0.1", "monitor_telnet_host"},
		{"--monitor-telnet-port", "4444", "monitor_telnet_port"},
		{"--serial-telnet-host", "0.0.0.0", "serial_telnet_host"},
		{"--serial-telnet-port", "5555", "serial_telnet_port"},
		{"--usb-controller", "qemu-xhci", "usb_controller"},
	} {
		resetCLI(t)
		args := []string{c.flag}
		if c.val != "" {
			args = append(args, c.val)
		}
		if !feedConf(args) {
			t.Fatalf("%s unhandled", c.flag)
		}
		if cli.confOpts[c.key] == "" {
			t.Fatalf("%s: confOpts[%s] empty (all=%v)", c.flag, c.key, cli.confOpts)
		}
	}

	for _, c := range []struct{ flag, key, want string }{
		{"--fullscreen", "fullscreen", "true"},
		{"--full-screen", "fullscreen", "true"},
		{"--braille", "braille", "true"},
		{"--ignore-tsc-warning", "ignore_tsc_warning", "on"},
		{"--ignore-msrs", "ignore_msrs", "on"},
	} {
		resetCLI(t)
		if !feedConf([]string{c.flag}) {
			t.Fatalf("%s unhandled", c.flag)
		}
		if cli.confOpts[c.key] != c.want {
			t.Fatalf("%s: %s=%q want %q", c.flag, c.key, cli.confOpts[c.key], c.want)
		}
	}

	// status-quo/offline side effects.
	resetCLI(t)
	feedConf([]string{"--status-quo", "--offline"})
	if !cli.statusQuoFlag || cli.confOpts["snapshot"] != "on" ||
		cli.confOpts["network"] != "none" {
		t.Fatalf("status-quo/offline: flag=%v opts=%v", cli.statusQuoFlag, cli.confOpts)
	}

	// Unknown flag → unhandled.
	resetCLI(t)
	if feedConf([]string{"--definitely-unknown"}) {
		t.Fatal("unknown conf flag accepted")
	}
}

func TestSSHParseConfig(t *testing.T) {
	resetCLI(t)
	sshParseConfig([]string{"--vm", "/tmp/m.conf", "--host", "alias1",
		"--format", "json", "--ansible"})
	if cli.vmConf != "/tmp/m.conf" || cli.ssh.alias != "alias1" ||
		!cli.ssh.ansible || cli.outFmt != "json" {
		t.Fatalf("parsed: vm=%q alias=%q ansible=%v fmt=%q",
			cli.vmConf, cli.ssh.alias, cli.ssh.ansible, cli.outFmt)
	}
	if !containsStr(cli.actions, "vm_ssh_config") {
		t.Fatalf("actions %v", cli.actions)
	}
}

func TestSSHParseConfigFormatHuman(t *testing.T) {
	resetCLI(t)
	sshParseConfig([]string{"--format", "human"})
	if cli.outFmt != "text" {
		t.Fatalf("human normalised to %q", cli.outFmt)
	}
}

// sshFlagErr paths exit via the helper re-exec.
func TestSSHParseConfigErrors(t *testing.T) {
	stubTools(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "m.conf")
	if err := os.WriteFile(conf, []byte("viewer=\"none\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
	}{
		{"bad-flag", []string{"ssh-config", "--bogus"}},
		{"host-missing-val", []string{"ssh-config", "--host"}},
		{"bad-format", []string{"ssh-config", "--format", "yaml"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"--vm", conf}, c.args...)
			_, rc := runMain(t, args...)
			if rc == 0 {
				t.Fatalf("%v unexpectedly succeeded", args)
			}
		})
	}
}

// The unified --disk subcommand is a pure alias layer: each spelling
// must produce byte-identical actions and extras as its canonical
// flag — anything less and the two surfaces would drift apart.
func TestDiskSubcommandAliasEquivalence(t *testing.T) {
	pairs := []struct {
		name      string
		canonical []string
		unified   []string
	}{
		{"compact", []string{"--disk-compact"}, []string{"--disk", "compact"}},
		{"convert", []string{"--disk-convert", "raw"}, []string{"--disk", "convert", "raw"}},
		{"resize", []string{"--disk-resize", "20G"}, []string{"--disk", "resize", "20G"}},
		{"resize-commit", []string{"--disk-resize-commit"}, []string{"--disk", "resize-commit"}},
		{"check", []string{"--disk-check"}, []string{"--disk", "check"}},
		{"repair", []string{"--disk-repair"}, []string{"--disk", "repair"}},
	}
	for _, tc := range pairs {
		t.Run(tc.name, func(t *testing.T) {
			resetCLI(t)
			parseArgs(append([]string{"--vm", "x.conf"}, tc.canonical...))
			wantActions := append([]string{}, cli.actions...)
			wantExtra := map[string]string{}
			for k, v := range cli.extra {
				wantExtra[k] = v
			}
			resetCLI(t)
			parseArgs(append([]string{"--vm", "x.conf"}, tc.unified...))
			if len(cli.actions) != len(wantActions) ||
				(len(cli.actions) > 0 && cli.actions[0] != wantActions[0]) {
				t.Fatalf("actions diverge: canonical %v unified %v", wantActions, cli.actions)
			}
			for k, v := range wantExtra {
				if cli.extra[k] != v {
					t.Fatalf("extra[%q] diverges: canonical %q unified %q", k, v, cli.extra[k])
				}
			}
		})
	}
}
