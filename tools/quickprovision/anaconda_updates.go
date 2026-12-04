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
// anaconda's bus daemon starts (dracut anaconda-updates hook), and
// the stock bus config carries <includedir>confs</includedir> — a
// drop-in conf raising only service_start_timeout is honored without
// replacing the media's own anaconda-bus.conf, so versions whose
// stock config lacks the includedir degrade to today's behaviour
// rather than a broken bus.
package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// anacondaDBusTimeoutConf is the drop-in honoured by the stock
// anaconda-bus.conf <includedir>confs</includedir> directive —
// service_start_timeout is the only limit TCG needs relaxed.
const anacondaDBusTimeoutConf = `<busconfig>
  <limit name="service_start_timeout">3600000</limit>
</busconfig>
`

// updatesDropinPath is the updates.img-internal path for the drop-in —
// anaconda overlays updates.img contents at the installer root, and
// anaconda-bus.conf's relative <includedir> resolves under its own
// directory.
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
// mountable filesystem image — carrying the dbus timeout drop-in and
// its leading directories.
func anacondaUpdatesImg() ([]byte, error) {
	var raw bytes.Buffer
	for _, dir := range []string{
		"usr", "usr/share", "usr/share/anaconda",
		"usr/share/anaconda/dbus", "usr/share/anaconda/dbus/confs",
	} {
		cpioNewc(&raw, dir, nil, 0o40755)
	}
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

// tcgAnacondaUpdates stages updates.img into the artifacts dir and
// returns the inst.updates= arg appending it to anaconda boot args,
// or "" when the guest will not emulate. Served like ks.cfg through
// the same seed HTTP — the guest fetches it off 10.0.2.2.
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
	return " inst.updates=" + base + "/updates.img", nil
}
