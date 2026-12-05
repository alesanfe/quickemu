// anaconda_updates.go — runtime patch payload for TCG installs.
//
// Under emulation anaconda's Storage module regularly exceeds the
// private dbus-daemon's service_start_timeout (stock 600000ms in
// /usr/share/anaconda/dbus/anaconda-bus.conf, inside the stage2
// squashfs — not editable at boot-arg level). Every arm64 TCG
// anaconda case in the campaign died the same way:
//
//	Service org.fedoraproject.Anaconda.Modules.Storage has failed to
//	start: Failed to activate service
//	'org.fedoraproject.Anaconda.Modules.Storage': timed out
//	(service_start_timeout=600000ms) → Pane is dead
//
// inst.updates=<url> overlays files onto the installer root before
// anaconda's bus daemon starts (dracut anaconda-updates hook). A
// drop-in under confs/ alone is NOT enough: the stock config sits
// <includedir>confs</includedir> BEFORE its own <limit> block, so
// dbus-daemon processes drop-ins first and the stock
// service_start_timeout=600000 wins last-write. The overlay must
// therefore replace anaconda-bus.conf outright — the file is
// byte-identical across anaconda's rhel-8/rhel-9/master branches,
// so one verbatim copy with the timeout raised serves every media.
package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// anacondaBusConf is the stock anaconda dbus policy (verbatim from
// rhinstaller/anaconda, identical on the rhel-8, rhel-9 and master
// branches) with a single change: service_start_timeout 600000 →
// 3600000, the only limit TCG needs relaxed.
const anacondaBusConf = `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <!-- Anaconda's special dbus session -->
  <type>org.fedoraproject.Anaconda</type>

  <!-- If we fork, keep the user's original umask to avoid affecting
       the behavior of child processes. -->
  <keep_umask/>

  <listen>unix:tmpdir=/tmp</listen>

  <auth>EXTERNAL</auth>

  <servicedir>services</servicedir>

  <policy context="default">
    <!-- All users can connect to system bus -->
    <allow user="*"/>

    <!-- Holes must be punched in service configuration files for
         name ownership and sending method calls -->
    <deny own="*"/>
    <deny send_type="method_call"/>

    <!-- Signals and reply messages (method returns, errors) are allowed
         by default -->
    <allow send_type="signal"/>
    <allow send_requested_reply="true" send_type="method_return"/>
    <allow send_requested_reply="true" send_type="error"/>

    <!-- All messages may be received by default -->
    <allow receive_type="method_call"/>
    <allow receive_type="method_return"/>
    <allow receive_type="error"/>
    <allow receive_type="signal"/>

    <!-- Allow anyone to talk to the message bus -->
    <allow send_destination="org.freedesktop.DBus"
           send_interface="org.freedesktop.DBus" />
    <allow send_destination="org.freedesktop.DBus"
           send_interface="org.freedesktop.DBus.Introspectable"/>
    <allow send_destination="org.freedesktop.DBus"
           send_interface="org.freedesktop.DBus.Properties"/>
    <!-- But disallow some specific bus services -->
    <deny send_destination="org.freedesktop.DBus"
          send_interface="org.freedesktop.DBus"
          send_member="UpdateActivationEnvironment"/>
    <deny send_destination="org.freedesktop.DBus"
          send_interface="org.freedesktop.DBus.Debug.Stats"/>
    <deny send_destination="org.freedesktop.DBus"
          send_interface="org.freedesktop.systemd1.Activator"/>
  </policy>

  <!-- Only systemd, which runs as root, may report activation failures. -->
  <policy user="root">
    <allow send_destination="org.freedesktop.DBus"
           send_interface="org.freedesktop.systemd1.Activator"/>
  </policy>

  <!-- Only root can update ActivationEnvironment -->
  <policy user="root">
    <allow send_destination="org.freedesktop.DBus"
           send_interface="org.freedesktop.DBus"
           send_member="UpdateActivationEnvironment"/>
  </policy>

  <!-- root may monitor the system bus. -->
  <policy user="root">
    <allow send_destination="org.freedesktop.DBus"
           send_interface="org.freedesktop.DBus.Monitoring"/>
  </policy>

  <!-- If the Stats interface was enabled at compile-time, root may use it. -->
  <policy user="root">
    <allow send_destination="org.freedesktop.DBus"
           send_interface="org.freedesktop.DBus.Debug.Stats"/>
  </policy>

  <!-- Config files are placed here that among other things,
       further restrict the above policy for specific services. -->
  <includedir>confs</includedir>

  <include if_selinux_enabled="yes" selinux_root_relative="yes">contexts/dbus_contexts</include>

  <limit name="max_incoming_bytes">1000000000</limit>
  <limit name="max_incoming_unix_fds">250000000</limit>
  <limit name="max_outgoing_bytes">1000000000</limit>
  <limit name="max_outgoing_unix_fds">250000000</limit>
  <limit name="max_message_size">1000000000</limit>
  <!-- We do not override max_message_unix_fds here since the in-kernel
       limit is also relatively low -->
  <limit name="service_start_timeout">3600000</limit>
  <limit name="auth_timeout">240000</limit>
  <limit name="pending_fd_timeout">150000</limit>
  <limit name="max_completed_connections">100000</limit>
  <limit name="max_incomplete_connections">10000</limit>
  <limit name="max_connections_per_user">100000</limit>
  <limit name="max_pending_service_starts">10000</limit>
  <limit name="max_names_per_connection">50000</limit>
  <limit name="max_match_rules_per_connection">50000</limit>
  <limit name="max_replies_per_connection">50000</limit>

</busconfig>
`

// updatesBusConfPath is the updates.img-internal path that replaces
// the media's own anaconda-bus.conf.
const updatesBusConfPath = "usr/share/anaconda/dbus/anaconda-bus.conf"

// anacondaDBusTimeoutConf is a confs/ drop-in shipped alongside the
// full config: belt for any anaconda build whose stock file orders
// <includedir> after its limits, at zero cost when the replacement
// above is the one that lands.
const anacondaDBusTimeoutConf = `<busconfig>
  <limit name="service_start_timeout">3600000</limit>
</busconfig>
`

const updatesDropinPath = "usr/share/anaconda/dbus/confs/99-qp-service-timeout.conf"

// cpioNewc appends one SVR4 "newc" entry (header + name pad + body
// pad to 4) for a regular file.
func cpioNewc(buf *bytes.Buffer, name string, body []byte, mode int) {
	fmt.Fprintf(buf, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
		0,    // ino
		mode, // mode: type + perms
		0, 0, // uid, gid
		1,         // nlink
		0,         // mtime
		len(body), // filesize
		0, 0,      // devmajor, devminor
		0, 0, // rdevmajor, rdevminor
		len(name)+1, // namesize
		0,           // check (newc: always 0)
	)
	buf.WriteString(name)
	buf.WriteByte(0)
	pad4(buf)
	buf.Write(body)
	pad4(buf)
}

func pad4(buf *bytes.Buffer) {
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
}

// anacondaUpdatesImg builds a gzipped newc cpio — the updates.img
// shape anaconda's dracut hook unpacks when the payload isn't a
// mountable filesystem image — carrying the replacement bus config,
// the timeout drop-in and their leading directories.
func anacondaUpdatesImg() ([]byte, error) {
	var raw bytes.Buffer
	for _, dir := range []string{
		"usr", "usr/share", "usr/share/anaconda",
		"usr/share/anaconda/dbus", "usr/share/anaconda/dbus/confs",
	} {
		cpioNewc(&raw, dir, nil, 0o40755)
	}
	cpioNewc(&raw, updatesBusConfPath, []byte(anacondaBusConf), 0o100644)
	cpioNewc(&raw, updatesDropinPath, []byte(anacondaDBusTimeoutConf), 0o100644)
	cpioNewc(&raw, "TRAILER!!!", nil, 0)
	for raw.Len()%512 != 0 {
		raw.WriteByte(0)
	}
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	if _, err := gz.Write(raw.Bytes()); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, fmt.Errorf("updates.img: %w", err)
	}
	return out.Bytes(), nil
}

// installRunsTCG reports whether the install VM will emulate — the
// two TCG paths: an explicit accel probe (guestEmulates covers
// qemu_accel=tcg and missing /dev/kvm on Linux), or an aarch64 conf
// on a non-aarch64 host, which can only run under TCG.
func installRunsTCG(r *runCtx) bool {
	if guestEmulates(r.confPath) {
		return true
	}
	return isARM64Conf(r.confPath) && runtime.GOARCH != "arm64"
}

// tcgFloorCPUs raises the vCPU floor for emulated installs: MTTCG
// runs one host thread per vCPU, and anaconda-class installers
// starve at the 2-vCPU default (the Storage module's dbus activation
// still has to finish inside the raised timeout). Capped to 4 and
// only when the host can host the extra threads.
func tcgFloorCPUs(r *runCtx) int {
	n := r.p.Machine.CPUs
	if n < 4 && installRunsTCG(r) && runtime.NumCPU() >= 6 {
		return 4
	}
	return n
}

// tcgAnacondaUpdates stages updates.img into the artifacts dir and
// returns the TCG-specific boot-arg suffix for anaconda installs,
// or "" when the guest will not emulate. Two payloads ride the same
// gate:
//
//   - inst.updates=<url> — the raised dbus service_start_timeout
//     (served like ks.cfg through seed HTTP, fetched off 10.0.2.2).
//   - nompath — skip multipathd entirely: upstream (RH bug 1911300,
//     almalinux mantis 53) traces this exact Storage-activation hang
//     to multipathd spinning on udev/uio uids during the udisks2
//     probe, and our TCG guests use plain virtio disks that can
//     never be multipathed anyway.
func tcgAnacondaUpdates(r *runCtx, base string) (string, error) {
	if !installRunsTCG(r) {
		return "", nil
	}
	img, err := anacondaUpdatesImg()
	if err != nil {
		return "", err
	}
	p := filepath.Join(r.artDir, "updates.img")
	if err := os.WriteFile(p, img, 0o644); err != nil {
		return "", fmt.Errorf("write updates.img: %w", err)
	}
	args := " inst.updates=" + base + "/updates.img nompath"
	// inst.syslog streams the installer's full log set to the host —
	// the only window into module crashes that leave a bare "exited
	// with status" on the dead pane (seen live on alma-9-boot-arm64
	// after nompath cured the multipathd hang).
	if port, err := startSyslogSink(r.artDir); err == nil {
		args += fmt.Sprintf(" inst.syslog=10.0.2.2:%d", port)
	}
	return args, nil
}
