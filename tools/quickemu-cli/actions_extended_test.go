// actions_extended_test.go — doctor/stats/snapshot/migrate/hotplug/main tests.
package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib/qetest"
)

func TestMain(m *testing.M) {
	if os.Getenv("QE_HELPER") == "1" {
		os.Args = append([]string{"quickemu"},
			strings.Split(os.Getenv("QC_ARGS"), "\x1f")...)
		main()
		return
	}
	os.Exit(m.Run())
}

func runMain(t *testing.T, args ...string) (string, int) {
	return qetest.RunExit(t, "QC_ARGS", nil, args...)
}

func TestMainDispatch(t *testing.T) {
	stubTools(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "m1.conf")
	os.WriteFile(conf, []byte("viewer=\"none\"\n"), 0o644)
	cases := []struct {
		name string
		args []string
		rc   int
	}{
		{"version", []string{"--version"}, 0},
		{"help", []string{"--help"}, 0},
		{"capabilities", []string{"--capabilities"}, 0},
		{"status", []string{"--vm", conf, "--status"}, 0},
		{"status-json", []string{"--vm", conf, "--status", "--format", "json"}, 0},
		{"doctor", []string{"--vm", conf, "--doctor"}, 0},
		{"dry-run", []string{"--vm", conf, "--dry-run"}, 0},
		{"snapshot-info", []string{"--vm", conf, "--snapshot=info"}, 0},
		{"snapshot-bad", []string{"--vm", conf, "--snapshot=nope"}, 1},
		{"bad-flag", []string{"--bogus"}, 1},
		{"no-args", []string{}, 2},
		{"pause", []string{"--vm", conf, "--pause"}, 1},
		{"resume", []string{"--vm", conf, "--resume"}, 1},
		{"stop", []string{"--vm", conf, "--stop"}, 0},
		{"kill", []string{"--vm", conf, "--kill"}, 0},
		// Dead VM: monitor_send_cmd → socket missing → 1; type_text
		// ignores per-key rc → 0; send_keys propagates vm_control → 1.
		{"monitor-cmd", []string{"--vm", conf, "--monitor-cmd", "info vms"}, 1},
		{"reconnect-disks", []string{"--vm", conf, "--reconnect-disks"}, 1},
		{"type", []string{"--vm", conf, "--type", "hi"}, 0},
		{"send-keys", []string{"--vm", conf, "--send-keys", "ret"}, 1},
		{"screenshot", []string{"--vm", conf, "--screenshot"}, 1},
		{"publicdir", []string{"--vm", conf, "--publicdir"}, 1},
		{"vnc", []string{"--vm", conf, "--vnc"}, 1},
		{"serial-console", []string{"--vm", conf, "--serial-console"}, 1},
		{"monitor-console", []string{"--vm", conf, "--monitor-console"}, 1},
		{"hotplug-usb", []string{"--vm", conf, "--hotplug-usb", "05ac:12a8"}, 0},
		{"hotunplug", []string{"--vm", conf, "--hotunplug", "x"}, 0},
		{"migrate-conf", []string{"--vm", conf, "--migrate-conf"}, 0},
		{"stats", []string{"--vm", conf, "--stats"}, 1},
		{"events", []string{"--vm", conf, "--events"}, 0},
		{"plugins", []string{"--vm", conf, "--plugins"}, 0},
		{"op-list", []string{"--vm", conf, "--op-list"}, 0},
		{"inspect-conf", []string{"--vm", conf, "--inspect-conf"}, 0},
		{"list-vms", []string{"--list-vms"}, 0},
		{"host-info", []string{"--host-info"}, 0},
		{"inventory", []string{"--inventory"}, 0},
		{"vfio-scan", []string{"--vfio-scan"}, 0},
		{"fix", []string{"--vm", conf, "--fix"}, 0},
		{"delete-plan", []string{"--vm", conf, "--delete-plan"}, 0},
		{"start", []string{"--vm", conf, "--start"}, 0},
		{"echo", []string{"--vm", conf, "--echo"}, 0},
		{"json-events", []string{"--vm", conf, "--events", "--format", "json"}, 0},
		{"clone", []string{"--vm", conf, "--clone", "c2"}, 0},
		{"rename", []string{"--vm", conf, "--rename", "r2"}, 0},
		{"backup", []string{"--vm", conf, "--backup"}, 0},
		{"export", []string{"--vm", conf, "--export"}, 0},
		{"trash-list", []string{"--vm", conf, "--trash-list"}, 0},
		{"backup-list", []string{"--vm", conf, "--backup-list"}, 0},
		{"disk-compact", []string{"--vm", conf, "--disk-compact"}, 0},
		{"ignore-msrs", []string{"--ignore-msrs-always"}, -1},
		{"display-opt", []string{"--vm", conf, "--display", "sdl", "--status"}, 0},
		{"ssh-port", []string{"--vm", conf, "--ssh-port", "2222", "--status"}, 0},
		{"shutdown", []string{"--vm", conf, "--shutdown"}, -1},
		{"reset", []string{"--vm", conf, "--reset"}, -1},
		{"restart", []string{"--vm", conf, "--restart"}, -1},
		{"status-quo", []string{"--vm", conf, "--status-quo"}, -1},
		{"delete-disk", []string{"--vm", conf, "--delete-disk"}, -1},
		{"delete-vm", []string{"--vm", conf, "--delete-vm"}, -1},
		{"move", []string{"--vm", conf, "--move", "/tmp/x"}, -1},
		{"linked-clone", []string{"--vm", conf, "--linked-clone", "lc"}, -1},
		{"autostart", []string{"--vm", conf, "--autostart"}, -1},
		{"shortcut", []string{"--vm", conf, "--shortcut"}, -1},
		{"delete-shortcut", []string{"--vm", conf, "--delete-shortcut"}, -1},
		{"trash", []string{"--vm", conf, "--trash"}, -1},
		{"trash-empty", []string{"--vm", conf, "--trash-empty"}, -1},
		{"trash-restore", []string{"--vm", conf, "--trash-restore", "m1"}, -1},
		{"import", []string{"--vm", conf, "--import", "x.tar.gz"}, -1},
		{"backup-restore", []string{"--vm", conf, "--backup-restore", "f"}, -1},
		{"backup-verify", []string{"--vm", conf, "--backup-verify", "f"}, -1},
		{"backup-prune", []string{"--vm", conf, "--backup-prune", "2"}, -1},
		{"disk-resize", []string{"--vm", conf, "--disk-resize", "20G"}, -1},
		{"disk-convert", []string{"--vm", conf, "--disk-convert", "raw"}, -1},
		{"disk-sub-convert", []string{"--vm", conf, "--disk", "convert", "raw"}, -1},
		{"disk-sub-resize", []string{"--vm", conf, "--disk", "resize", "20G"}, -1},
		{"disk-sub-compact", []string{"--vm", conf, "--disk", "compact"}, -1},
		{"disk-sub-check", []string{"--vm", conf, "--disk", "check"}, -1},
		{"disk-sub-unknown", []string{"--vm", conf, "--disk", "frobnicate"}, 1},
		{"snapshot-tree", []string{"--vm", conf, "--snapshot-tree"}, -1},
		{"snapshot-verify", []string{"--vm", conf, "--snapshot-verify"}, -1},
		{"op-status", []string{"--vm", conf, "--op-status", "op1"}, -1},
		{"op-watch", []string{"--vm", conf, "--op-watch", "op1"}, -1},
		{"plugin", []string{"--vm", conf, "--plugin", "p1", "a"}, -1},
		{"check", []string{"--vm", conf, "--check"}, -1},
		{"snapshot-tag", []string{"--vm", conf, "--snapshot=create", "t1"}, -1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, rc := runMain(t, c.args...)
			if c.rc >= 0 && rc != c.rc {
				t.Fatalf("rc=%d want %d out=%s", rc, c.rc, out)
			}
		})
	}
}

func TestDoctorFixtures(t *testing.T) {
	stubTools(t)
	vd := withConf(t, "")
	name := vmname()
	// corrupt runtime.json (no schemaVersion key)
	os.WriteFile(filepath.Join(vd, name+".runtime.json"), []byte("{}"), 0o644)
	// stale pidfile (impossible pid)
	os.WriteFile(filepath.Join(vd, name+".pid"), []byte("999999999"), 0o644)
	// stale lock dir holding dead owner pid
	lk := filepath.Join(vd, name+".lock")
	os.MkdirAll(lk, 0o755)
	os.WriteFile(filepath.Join(lk, "pid"), []byte("999999999"), 0o644)
	// stale socket: real unix socket with no live pid
	sock := filepath.Join(vd, name+".socket")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets: " + err.Error())
	}
	defer l.Close()
	// truncated events log
	os.WriteFile(filepath.Join(vd, name+".events.jsonl"),
		[]byte("{\"a\":1}\n{\"b\":2"), 0o644)
	// orphan op: state=running with dead workerPid
	os.MkdirAll(filepath.Join(vd, "ops"), 0o755)
	os.WriteFile(filepath.Join(vd, "ops", "o1.json"),
		[]byte(`{"state":"running","workerPid":999999999}`), 0o644)

	old := cli.outFmt
	cli.outFmt = "json"
	defer func() { cli.outFmt = old }()
	qeDoctor(false) // report only — findings survive
	// fix pass actually repairs.
	qeDoctor(true)
	if _, err := os.Stat(filepath.Join(vd, name+".pid")); !os.IsNotExist(err) {
		t.Fatal("stale pidfile not removed")
	}
	if _, err := os.Stat(lk); !os.IsNotExist(err) {
		t.Fatal("stale lock not reclaimed")
	}
	if b, _ := os.ReadFile(filepath.Join(vd, "ops", "o1.json")); !strings.Contains(string(b), "interrupted") {
		t.Fatal("orphan op not marked interrupted")
	}
	cli.outFmt = "text"
	qeDoctor(true)
}

func TestStatsAndSnapshots(t *testing.T) {
	stubTools(t)
	vd := withConf(t, "")
	// actStats needs the qmp socket to exist (content irrelevant).
	sock := qmpSock()
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets")
	}
	defer l.Close()
	old := cli.outFmt
	cli.outFmt = "json"
	defer func() { cli.outFmt = old }()
	if rc := actStats(); rc != 0 {
		t.Fatalf("stats rc=%d", rc)
	}
	cli.outFmt = "text"
	if rc := actStats(); rc != 0 {
		t.Fatalf("stats text rc=%d", rc)
	}
	l.Close()
	os.Remove(sock)
	if rc := actStats(); rc != 1 {
		t.Fatal("stats without qmp should fail")
	}

	// snapshot dispatch — stub quickemu-vm answers 0 for everything.
	d := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]
	os.WriteFile(filepath.Join(d, "quickemu-vm"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	for _, act := range []string{"info", "list", "tree", "verify", "create",
		"apply", "delete", "consolidate", "bogus"} {
		cli.snapshotAct = act
		cli.externalFlag = act == "create"
		rc := actSnapshotCmd()
		if act == "bogus" {
			if rc != 1 {
				t.Fatal("bogus snapshot act should fail")
			}
		} else if rc != 0 {
			t.Fatalf("snapshot %s rc=%d", act, rc)
		}
	}
	cli.snapshotAct = ""
	_ = vd
}

func TestMigrateConfAndHotplug(t *testing.T) {
	stubTools(t)
	withConf(t, "guest_os=\"linux\"\nram=\"2G\"\n")
	// stub quickemu-toml emitting TOML.
	d := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]
	os.WriteFile(filepath.Join(d, "quickemu-toml"),
		[]byte("#!/bin/sh\necho 'guest_os = \"linux\"'\n"), 0o755)

	old := cli.dryRunFlag
	cli.dryRunFlag = true
	if rc := actMigrateConf(); rc != 0 {
		t.Fatalf("migrate dry-run rc=%d", rc)
	}
	cli.dryRunFlag = false
	if rc := actMigrateConf(); rc != 0 {
		t.Fatalf("migrate rc=%d", rc)
	}
	// second run → toml exists → fail.
	if rc := actMigrateConf(); rc != 1 {
		t.Fatal("existing toml should fail")
	}
	cli.dryRunFlag = old

	// hotplug: cli.extra map + stubbed qmp → success paths.
	for k, v := range map[string]string{
		"hotplug-usb": "05ac:12a8", "hotunplug": "hotusb05ac12a8"} {
		cli.extra[k] = v
	}
	cli.persistFlag = true
	if rc := actHotplugUSB(); rc != 0 {
		t.Fatalf("hotplug-usb rc=%d", rc)
	}
	cli.extra["hotplug-usb"] = "zz:zz"
	if rc := actHotplugUSB(); rc != 1 {
		t.Fatal("bad usb id should fail")
	}
	f := filepath.Join(t.TempDir(), "d.qcow2")
	os.WriteFile(f, []byte("x"), 0o644)
	cli.extra["hotplug-disk"] = f
	if rc := actHotplugDisk(); rc != 0 {
		t.Fatalf("hotplug-disk rc=%d", rc)
	}
	cli.extra["hotplug-disk"] = "/nonexistent.iso"
	if rc := actHotplugDisk(); rc != 1 {
		t.Fatal("missing disk should fail")
	}
	if rc := actHotunplug(); rc != 0 {
		t.Fatalf("hotunplug rc=%d", rc)
	}
	cli.persistFlag = false

	// opsOp/qmpOp via stubs.
	if rc := opsOp("list")(); rc != 0 {
		t.Fatalf("opsOp rc=%d", rc)
	}
	if rc := qmpOp(func() string { return "query-status" },
		func() string { return "ok" })(); rc != 0 {
		t.Fatalf("qmpOp rc=%d", rc)
	}
	// monitorSendCmd with no socket → warn + 1 (monitor_send_cmd
	// socket gate); a unix listener flips it to the send path.
	monitorSendCmd("sendkey ret")
}

func TestDoctorBranches(t *testing.T) {
	stubTools(t)
	// Relative disk_img keeps vmdir inside the conf dir — an absolute
	// path would make vmdir()="/" and pidfile/runtime checks would be
	// impossible to stage without root.
	vd := withConf(t, "iso=\"/nonexistent.iso\"\nboot=\"efi\"\nram=\"1G\"\ntpm=\"on\"\nnetwork=\"no-such-br\"\ndisk_img=\"nonexistent.qcow2\"\ndisk_size=\"16G\"\n")
	old := cli.doctorFix
	cli.doctorFix = true
	defer func() { cli.doctorFix = old }()
	if rc := actDoctor(); rc != 0 {
		t.Fatalf("doctor rc=%d", rc)
	}
	// invariant: pidfile alive but missing runtime.json → false.
	livePID(t, vd)
	os.Remove(filepath.Join(vd, vmname()+".runtime.json"))
	if vmVerifyInvariants() {
		t.Fatal("running without runtime.json should violate invariant")
	}
}

func TestStartViewerVariants(t *testing.T) {
	d := stubTools(t)
	// Marker stubs record their argv so the detached launches can be
	// asserted — the spawn is async, so poll for the log line.
	log := filepath.Join(d, "viewer.log")
	for _, b := range []string{"spicy", "remote-viewer"} {
		os.WriteFile(filepath.Join(d, b),
			[]byte("#!/bin/sh\necho \""+b+" $@\" >> \""+log+"\"\n"), 0o755)
	}
	waitLog := func(want string) {
		t.Helper()
		for i := 0; i < 50; i++ {
			if b, _ := os.ReadFile(log); strings.Contains(string(b), want) {
				return
			}
			time.Sleep(40 * time.Millisecond)
		}
		t.Fatalf("viewer log never contained %q", want)
	}
	vd := withConf(t, "")
	get := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	// unix socket path from .spice file.
	os.WriteFile(filepath.Join(vd, vmname()+".spice"),
		[]byte("/tmp/spice.sock\n"), 0o644)
	startViewer(get(map[string]string{"viewer": "spicy", "display": "spice"}))
	waitLog("spicy --uri=spice+unix:///tmp/spice.sock")
	startViewer(get(map[string]string{"viewer": "remote-viewer", "display": "spice"}))
	waitLog("remote-viewer spice+unix:///tmp/spice.sock")
	// port in .spice.
	os.WriteFile(filepath.Join(vd, vmname()+".spice"), []byte("5931\n"), 0o644)
	startViewer(get(map[string]string{"viewer": "spicy", "display": "spice"}))
	waitLog("spicy --port 5931")
	startViewer(get(map[string]string{"viewer": "remote-viewer", "display": "spice"}))
	waitLog("remote-viewer spice://localhost:5931")
	// no .spice: local access socket path, remote access port, plus
	// macos/fullscreen/cli.extra-args/shared-dir branches.
	os.Remove(filepath.Join(vd, vmname()+".spice"))
	startViewer(get(map[string]string{"viewer": "spicy", "display": "spice",
		"access": "local"}))
	waitLog("spice+unix://" + filepath.Join(vd, ".s", "spice"))
	startViewer(get(map[string]string{"viewer": "remote-viewer", "display": "spice",
		"access": "remote", "spice_port": "5932"}))
	waitLog("remote-viewer spice://localhost:5932")
	startViewer(get(map[string]string{"viewer": "spicy", "display": "spice",
		"guest_os": "macos", "fullscreen": "on", "public_dir": "/tmp",
		"viewer_extra_args": "--foo bar"}))
	waitLog("--foo bar")
	// viewer not on PATH → silent return (asserted: no new log line).
	before, _ := os.ReadFile(log)
	startViewer(get(map[string]string{"viewer": "no-such-viewer", "display": "spice"}))
	time.Sleep(150 * time.Millisecond)
	after, _ := os.ReadFile(log)
	if len(after) != len(before) {
		t.Error("missing viewer should not spawn")
	}
}

func TestIgnoreMSRs(t *testing.T) {
	// sudo stub fails fast → deterministic failure path.
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "sudo"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	t.Setenv("PATH", d+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Deterministic per host state: an already-enabled config returns
	// 0; anything else hits the failing sudo stub → 1.
	want := 1
	if conf, _ := os.ReadFile("/etc/modprobe.d/kvm-quickemu.conf"); strings.Contains(string(conf), "ignore_msrs=Y") {
		want = 0
	}
	if rc := actIgnoreMSRsAlways(); rc != want {
		t.Errorf("actIgnoreMSRsAlways rc=%d want %d", rc, want)
	}
}

// A vm name with glob metacharacters ([bc], *, ?) is legal on POSIX —
// doctor must match its files literally, never interpret the name as
// a pattern that hits a sibling VM's runtime artifacts.
func TestDoctorGlobMetaName(t *testing.T) {
	stubTools(t)
	parent := t.TempDir()
	// vmdir comes from disk_img here, so the state dir itself is
	// metachar-free while vmname still carries glob syntax — the
	// doctor patterns then fire for real.
	vd := filepath.Join(parent, "state")
	os.MkdirAll(vd, 0o755)
	old := cli.vmConf
	cli.vmConf = filepath.Join(parent, "a[bc].conf")
	os.WriteFile(cli.vmConf, []byte("guest_os=\"linux\"\ndisk_img=\""+filepath.Join(vd, "d.qcow2")+"\"\n"), 0o644)
	t.Cleanup(func() { cli.vmConf = old })

	// Foreign VM socket inside the state dir: pattern a[bc]*.socket
	// also matches ab* — doctor must not unlink what is not ours.
	fs := filepath.Join(vd, "ab-foreign.socket")
	l, err := net.Listen("unix", fs)
	if err != nil {
		t.Skip("unix sockets: " + err.Error())
	}
	defer l.Close()
	// Another VM's lock dir must not be reclaimed either.
	flk := filepath.Join(vd, "ab.lock.shared", "99999999")
	os.MkdirAll(flk, 0o755)

	qeDoctor(true)
	if _, err := os.Stat(fs); err != nil {
		t.Fatal("doctor removed a foreign socket")
	}
	if _, err := os.Stat(flk); err != nil {
		t.Fatal("doctor removed a foreign lock")
	}
}

// A pidfile whose pid was recycled by an unrelated qemu-looking
// process must not count as this VM: the comm check accepts any
// "qemu*" name, so a stale pid + pid reuse would make `stop --force`
// SIGKILL another VM (or any foreign qemu). Ownership needs a harder
// proof than comm.
func TestVMIdentityRejectsRecycledQemuPid(t *testing.T) {
	parent := t.TempDir()
	vd := filepath.Join(parent, "state")
	os.MkdirAll(vd, 0o755)
	old := cli.vmConf
	cli.vmConf = filepath.Join(parent, "vm.conf")
	os.WriteFile(cli.vmConf, []byte("disk_img=\""+filepath.Join(vd, "d.qcow2")+"\"\n"), 0o644)
	t.Cleanup(func() { cli.vmConf = old })

	// A REAL qemu whose drive lives outside the vmdir — genuinely
	// foreign to this VM, comm=qemu-foreign for real.
	cmd := realVMProc(t, parent, "qemu-foreign")
	if !strings.HasPrefix(procComm(cmd.Process.Pid), "qemu") {
		t.Skipf("real qemu comm %q unexpected", procComm(cmd.Process.Pid))
	}
	os.WriteFile(filepath.Join(vd, "vm.pid"),
		[]byte(strconv.Itoa(cmd.Process.Pid)), 0o644)

	if vmPidAlive() {
		t.Fatal("recycled qemu-looking pid accepted as this VM — " +
			"stop --force would SIGKILL a foreign process")
	}
}

// QE-011/012: --version is format-aware in either argument order, and
// human mode keeps the bare string scripts parse.
func TestVersionJSONUnified(t *testing.T) {
	stubTools(t)
	// Bare version: unchanged bare string, no envelope noise.
	out, rc := runMain(t, "--version")
	if rc != 0 {
		t.Fatalf("rc=%d out=%s", rc, out)
	}
	if strings.Contains(out, "{") || strings.Contains(out, "schemaVersion") {
		t.Fatalf("human version must stay bare: %s", out)
	}
	// JSON in either order: same envelope.
	for _, args := range [][]string{
		{"--version", "--format", "json"},
		{"--format", "json", "--version"},
	} {
		out, rc = runMain(t, args...)
		if rc != 0 {
			t.Fatalf("%v rc=%d out=%s", args, rc, out)
		}
		var env map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
			t.Fatalf("%v not one envelope: %v — %s", args, err, out)
		}
		if env["success"] != true || env["command"] != "cli.version" {
			t.Fatalf("%v envelope wrong: %v", args, env)
		}
		data := env["data"].(map[string]any)
		if data["version"] == "" || data["schemaVersion"] != float64(1) || data["tool"] != "quickemu" {
			t.Fatalf("%v data wrong: %v", args, data)
		}
	}
}
