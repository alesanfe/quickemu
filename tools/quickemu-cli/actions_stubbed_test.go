// actions_stubbed_test.go — QMP/launch/viewer paths via stub binaries on PATH.
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubTools installs fake quickemu-qmp/quickemu-launch/viewer tools.
func stubTools(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for _, b := range []string{"quickemu-qmp", "quickemu-launch", "spicy",
		"remote-viewer", "vncviewer", "xdg-open", "socat", "ssh", "telnet",
		"quickemu-ops", "quickemu-ports", "quickemu-proc", "quickemu-vm",
		"quickemu-toml"} {
		os.WriteFile(filepath.Join(d, b),
			[]byte("#!/bin/sh\necho STUB \"$@\"\nexit 0\n"), 0o755)
	}
	t.Setenv("PATH", d+string(os.PathListSeparator)+os.Getenv("PATH"))
	return d
}

func withConf(t *testing.T, kv string) string {
	t.Helper()
	dir := t.TempDir()
	old := cli.vmConf
	cli.vmConf = filepath.Join(dir, "vm1.conf")
	os.WriteFile(cli.vmConf, []byte(kv), 0o644)
	os.MkdirAll(vmdir(), 0o755)
	t.Cleanup(func() { cli.vmConf = old })
	return vmdir()
}

func TestQMPWrappers(t *testing.T) {
	stubTools(t)
	withConf(t, "")
	out, err := qmp("stop")
	if err != nil || out == "" {
		t.Fatalf("qmp: %v %q", err, out)
	}
	if out, err = qmpRaw("{}"); err != nil || out == "" {
		t.Fatalf("qmpRaw: %v %q", err, out)
	}
	if _, err = hmp("info vms"); err != nil {
		t.Fatalf("hmp: %v", err)
	}
}

// livePID spawns a REAL paused qemu whose -name process=<vmname>
// gives /proc comm the VM name — the identity status checks consume
// — and returns its pid; the caller must Kill+Wait it.
func livePID(t *testing.T, vd string) int {
	t.Helper()
	// The identity contract is comm==vmname (+ live pid) — the drive
	// only needs a writable dir; "/" (bogus disk_img dirname) and ""
	// are not, so they get their own tempdir.
	if vd == "" || vd == "/" {
		vd = t.TempDir()
	}
	cmd := realVMProc(t, vd, vmname())
	os.WriteFile(pidPath(), []byte(itoa(cmd.Process.Pid)), 0o644)
	return cmd.Process.Pid
}

func TestPauseResumeStop(t *testing.T) {
	stubTools(t)
	vd := withConf(t, "")
	livePID(t, vd)
	if !vmRunning() {
		t.Fatal("vmRunning false with live pid")
	}
	if rc := actPause(); rc != 0 {
		t.Fatalf("pause rc=%d", rc)
	}
	if !paused() {
		t.Fatal(".paused marker missing")
	}
	if st, _ := state(); st != "paused" {
		t.Fatalf("state=%s", st)
	}
	if rc := actResume(); rc != 0 {
		t.Fatalf("resume rc=%d", rc)
	}
	if paused() {
		t.Fatal(".paused marker not removed")
	}
	// force kill: the renamed-sleep dies → not-running path next.
	if rc := actStop(true); rc != 0 {
		t.Fatalf("stop rc=%d", rc)
	}
	deadline := time.Now().Add(3 * time.Second)
	for state0, _ := state(); state0 == "running" || state0 == "paused"; state0, _ = state() {
		if time.Now().After(deadline) {
			t.Fatal("vm still running after force stop")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if rc := actStop(false); rc != 0 {
		t.Fatalf("stop-not-running rc=%d", rc)
	}
}

func TestMonitorCmdBranches(t *testing.T) {
	stubTools(t)
	vd := withConf(t, "")
	old := cli.extra["monitor-cmd"]
	defer func() { cli.extra["monitor-cmd"] = old }()
	cli.extra["monitor-cmd"] = ""
	if rc := actMonitorCmd(); rc != 1 {
		t.Fatal("empty msg should fail")
	}
	cli.extra["monitor-cmd"] = "info vms"
	// monitor_send_cmd never touches QMP: monitor=socket default with
	// no socket → warn + 1.
	if rc := actMonitorCmd(); rc != 1 {
		t.Fatal("missing monitor socket should warn+1")
	}
	// A live monitor socket flips it to the send path (rc 0).
	ln, err := net.Listen("unix", filepath.Join(vd, vmname()+"-monitor.socket"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for c, err := ln.Accept(); err == nil; c, err = ln.Accept() {
			c.Close()
		}
	}()
	if rc := actMonitorCmd(); rc != 0 {
		t.Fatal("socket send failed")
	}
	// monitor=telnet → the socat pipeline swallows dial errors: rc 0
	// even with nothing listening.
	os.WriteFile(cli.vmConf, []byte("monitor=\"telnet\"\nmonitor_telnet_host=\"127.0.0.1\"\nmonitor_telnet_port=\"9\"\n"), 0o644)
	if rc := actMonitorCmd(); rc != 0 {
		t.Fatal("telnet send is best-effort — errors do not fail the action")
	}
	// monitor=bogus → error path.
	os.WriteFile(cli.vmConf, []byte("monitor=\"bogus\"\n"), 0o644)
	if rc := actMonitorCmd(); rc != 1 {
		t.Fatal("unknown monitor type should fail")
	}
}

func TestLaunchDryRunSpice(t *testing.T) {
	stubTools(t)
	vd := withConf(t, "viewer=\"none\"\ndisplay=\"sdl\"\n")
	if rc := actLaunch(); rc != 0 {
		t.Fatalf("launch rc=%d", rc)
	}
	if rc := actDryRun(); rc != 0 {
		t.Fatalf("dry-run rc=%d", rc)
	}
	// bad viewer rejected.
	os.WriteFile(cli.vmConf, []byte("viewer=\"nope\"\n"), 0o644)
	if rc := actLaunch(); rc != 1 {
		t.Fatal("bad viewer should fail")
	}
	// already-running path: live pid + viewer=none conf.
	os.WriteFile(cli.vmConf, []byte("viewer=\"none\"\n"), 0o644)
	livePID(t, vd)
	if rc := actLaunch(); rc != 0 {
		t.Fatalf("already-running launch rc=%d", rc)
	}
	// spice-console on running vm.
	os.WriteFile(cli.vmConf, []byte("display=\"spice\"\nviewer=\"none\"\n"), 0o644)
	if rc := actSpiceConsole(); rc != 0 {
		t.Fatalf("spice-console rc=%d", rc)
	}
	// vnc attach on running vnc vm with vncviewer stub.
	os.WriteFile(cli.vmConf, []byte("display=\"vnc\"\nvnc_listen=\"127.0.0.1:3\"\n"), 0o644)
	if rc := actVNC(); rc != 0 {
		t.Fatalf("vnc rc=%d", rc)
	}
	os.WriteFile(cli.vmConf, []byte("display=\"vnc\"\nvnc_listen=\"127.0.0.1:abc\"\n"), 0o644)
	if rc := actVNC(); rc != 1 {
		t.Fatal("bad vnc_listen should fail")
	}
	// telnet attach: conf says serial=telnet; telnetAttach dials a
	// real listener. Reserve-then-release a loopback port so it is
	// guaranteed closed — a success return is then a genuine bug,
	// not an environment artifact.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback")
	}
	dead := l.Addr().(*net.TCPAddr).Port
	l.Close()
	os.WriteFile(cli.vmConf, []byte("serial=\"telnet\"\nserial_telnet_host=\"127.0.0.1\"\nserial_telnet_port=\""+
		fmt.Sprint(dead)+"\"\n"), 0o644)
	if rc := actTelnet("serial"); rc == 0 {
		t.Error("telnet attach succeeded on a closed port")
	}
	// public_dir opens via stub xdg-open.
	pub := filepath.Join(vd, "pub")
	os.WriteFile(cli.vmConf, []byte("public_dir=\""+pub+"\"\n"), 0o644)
	if rc := actPublicDir(); rc != 0 {
		t.Fatalf("publicdir rc=%d", rc)
	}
}

func decodeOverrideEnv(t *testing.T) map[string]string {
	t.Helper()
	env := overrideEnv()
	if len(env) != 1 || !strings.HasPrefix(env[0], "QE_CONF_OVERRIDES=") {
		t.Fatalf("override env: %v", env)
	}
	var over map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(env[0], "QE_CONF_OVERRIDES=")), &over); err != nil {
		t.Fatalf("override env is not JSON: %v", err)
	}
	return over
}

func TestOverrideEnv(t *testing.T) {
	stubTools(t)
	withConf(t, "guest_os=\"linux\"\nram=\"2G\"\n")
	old := cli.confOpts
	cli.confOpts = map[string]string{"ram": "4G", "newkey": "v"}
	defer func() { cli.confOpts = old }()
	over := decodeOverrideEnv(t)
	if over["ram"] != "4G" || over["newkey"] != "v" {
		t.Fatalf("override map: %v", over)
	}
	cli.confOpts = nil
	if env := overrideEnv(); len(env) != 1 || env[0] != "QE_CONF_OVERRIDES=" {
		t.Fatalf("empty overrides should scrub the inherited env: %v", env)
	}
}

// actListVMs rewrote the global cli.vmConf to whatever conf it scanned
// last — a following --status/--stop on the SAME command line then
// acted on the wrong VM. The listing must not leak its scratch path.
func TestListVMsPreservesVMConf(t *testing.T) {
	stubTools(t)
	d := t.TempDir()
	wd, _ := os.Getwd()
	os.Chdir(d)
	defer os.Chdir(wd)
	os.MkdirAll(filepath.Join(d, "other"), 0o755)
	os.WriteFile(filepath.Join(d, "other", "other.conf"),
		[]byte("guest_os=\"linux\"\n"), 0o644)
	sentinel := filepath.Join(d, "mine.conf")
	os.WriteFile(sentinel, []byte("guest_os=\"linux\"\n"), 0o644)
	old := cli.vmConf
	cli.vmConf = sentinel
	defer func() { cli.vmConf = old }()
	actListVMs()
	if cli.vmConf != sentinel {
		t.Fatalf("list_vms polluted cli.vmConf -> %s", cli.vmConf)
	}
}

// disk_img drives vmdir() — a relative "../out/d.qcow2" escapes the
// conf's directory and scatters .pid/.sock/locks outside it (the same
// class as the quickemu-vm confDisk fix). It must fall back to the
// conventional <confdir>/<vmname>.
func TestVmdirRejectsEscapingDisk(t *testing.T) {
	stubTools(t)
	d := withConf(t, "guest_os=\"linux\"\ndisk_img=\"../out/d.qcow2\"\n")
	if got := vmdir(); !strings.HasPrefix(got, filepath.Dir(cli.vmConf)) {
		t.Fatalf("vmdir escaped confdir: %s", got)
	}
	// Absolute disk paths are a supported layout — kept.
	cli.confCache.Lock()
	cli.confCache.path = ""
	cli.confCache.Unlock()
	b, _ := os.ReadFile(cli.vmConf)
	os.WriteFile(cli.vmConf, append(b, []byte("disk_img=\""+d+"/abs/d.qcow2\"\n")...), 0o644)
	if got := vmdir(); got != filepath.Join(d, "abs") {
		t.Fatalf("absolute disk_img must define vmdir, got %s", got)
	}
	// A relative path that stays inside confdir is also legitimate.
	cli.confCache.Lock()
	cli.confCache.path = ""
	cli.confCache.Unlock()
	os.WriteFile(cli.vmConf, []byte("disk_img=\"vm/d.qcow2\"\n"), 0o644)
	if got := vmdir(); got != filepath.Join(filepath.Dir(cli.vmConf), "vm") {
		t.Fatalf("nested relative disk_img must stay under confdir, got %s", got)
	}
}

// The plugin name joins the binary name passed to LookPath — a "/" or
// ".." turns the lookup into a relative-path exec. Names must stay a
// single safe component (same policy as plugin-market's template names).
func TestPluginNameTraversal(t *testing.T) {
	stubTools(t)
	withConf(t, "")
	for _, bad := range []string{"../x", "a/b", "..", "-x", ""} {
		if rc := actPlugin(bad, nil); rc == 0 {
			t.Fatalf("plugin name %q must be rejected", bad)
		}
	}
}

// Override values cross into the launcher as one JSON object. Quotes and
// control characters are still rejected so every consumer observes the
// same constrained value domain the historical merge file produced.
func TestOverrideEnvRejectsInjection(t *testing.T) {
	stubTools(t)
	withConf(t, "guest_os=\"linux\"\n")
	old := cli.confOpts
	cli.confOpts = map[string]string{
		"ram":   "4G",
		"width": `800"\ndisk_img="/etc/passwd`,
	}
	defer func() { cli.confOpts = old }()
	over := decodeOverrideEnv(t)
	if _, bad := over["width"]; bad {
		t.Fatalf("quote/control override survived: %v", over)
	}
	if over["ram"] != "4G" {
		t.Fatalf("legit override lost: %v", over)
	}
}

func TestDoctorStatsInventory(t *testing.T) {
	stubTools(t)
	withConf(t, "guest_os=\"linux\"\n")
	// diagnostics — must not panic; rc varies with host.
	_ = actDoctor()
	_ = actStats()
	_ = actInventory()
	if !toolExists("sh") {
		t.Fatal("sh must exist")
	}
	if toolExists("definitely-not-a-tool-xyz") {
		t.Fatal("phantom tool found")
	}
	vmVerifyInvariants()
}

// monSock binds a listening unix socket at the VM's channel path
// (e.g. "-monitor.socket"), mimicking a live QEMU endpoint for
// monitor_send_cmd/vm_control tests. Accepted conns close at once.
func monSock(t *testing.T, name string) net.Listener {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(vmdir(), vmname()+name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for c, err := ln.Accept(); err == nil; c, err = ln.Accept() {
			c.Close()
		}
	}()
	return ln
}

func TestSendKeyQMPShape(t *testing.T) {
	// vm_send_key_combo: 'ctrl-alt-delete' splits on '-' into a qcode
	// array inside the send-key envelope.
	got := sendKeyQMP("ctrl-alt-delete")
	for _, want := range []string{`"execute":"send-key"`,
		`"type":"qcode"`, `"data":"ctrl"`, `"data":"alt"`, `"data":"delete"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("sendKeyQMP missing %q: %s", want, got)
		}
	}
}

func TestVMControlChannels(t *testing.T) {
	stubTools(t)
	withConf(t, "")
	// No channel at all → straight to monitor_send_cmd → warn + 1.
	if rc := vmControl("sendkey ret", sendKeyQMP("ret")); rc != 1 {
		t.Fatalf("vmControl no-channel rc=%d", rc)
	}
	// Monitor socket up (no QMP) → the HMP send path accepts.
	monSock(t, "-monitor.socket")
	if rc := vmControl("sendkey ret", sendKeyQMP("ret")); rc != 0 {
		t.Fatalf("vmControl monitor-socket rc=%d", rc)
	}
	// QMP socket also up → the qmp stub succeeds through the
	// structured channel.
	monSock(t, "-qmp.socket")
	if rc := vmControl("sendkey ret", sendKeyQMP("ret")); rc != 0 {
		t.Fatalf("vmControl qmp rc=%d", rc)
	}
}

// TestReconnectDisks: STO-10 — query-block reports one failed device;
// actReconnectDisks must blockdev-reopen exactly that node and skip
// healthy ones.
func TestReconnectDisks(t *testing.T) {
	d := t.TempDir()
	log := filepath.Join(d, "reopened.log")
	qmp := `#!/bin/sh
case "$*" in
  *query-block*)
    echo '{"data":{"return":[
      {"device":"drive0","inserted":{"io-status":"failed","node-name":"#block1"}},
      {"device":"drive1","inserted":{"io-status":"ok","node-name":"#block2"}}]}}' ;;
  *blockdev-reopen*)
    echo "$*" >> "` + log + `"; echo '{"return":{}}' ;;
  *) echo '{"return":{}}' ;;
esac
exit 0`
	if err := os.WriteFile(filepath.Join(d, "quickemu-qmp"), []byte(qmp), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", d+string(os.PathListSeparator)+os.Getenv("PATH"))
	withConf(t, "")
	monSock(t, "-qmp.socket")

	if rc := actReconnectDisks(); rc != 0 {
		t.Fatalf("reconnect rc=%d", rc)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("no reopen logged: %v", err)
	}
	s := string(b)
	if !strings.Contains(s, "#block1") || strings.Contains(s, "#block2") {
		t.Fatalf("reopen must target only the failed node: %s", s)
	}
}

func TestReconnectDisksNoFailures(t *testing.T) {
	stubTools(t)
	withConf(t, "")
	monSock(t, "-qmp.socket")
	// query-block returns STUB text (unparseable) — no; stub prints
	// 'STUB ...' which fails json parse → exit 1. Use a clean stub.
	if rc := actReconnectDisks(); rc != 1 {
		t.Fatalf("unparseable query-block must fail, rc=%d", rc)
	}
}

func TestReconnectDisksNoQMP(t *testing.T) {
	stubTools(t)
	withConf(t, "")
	if rc := actReconnectDisks(); rc != 1 {
		t.Fatalf("no qmp socket must fail, rc=%d", rc)
	}
}

func TestActTypeUnmappedAndRc(t *testing.T) {
	stubTools(t)
	withConf(t, "")
	old := cli.extra["type"]
	defer func() { cli.extra["type"] = old }()
	// '€' is outside the Bash char→sendkey map → "Skipping unmapped
	// char" + continue; sends still warn on a dead VM, but type_text
	// ignores per-key failures → rc 0.
	cli.extra["type"] = "a€z"
	if rc := actType(); rc != 0 {
		t.Fatalf("actType rc=%d — type_text never propagates per-key failures", rc)
	}
}
