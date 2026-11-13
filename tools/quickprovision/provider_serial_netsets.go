package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// provider_serial_netbsd.go — serial-console installer driver. (named *_fbsd/_netsets: bare _freebsd/_netbsd filename suffixes are GOOS build constraints)

// --- NetBSD serial sysinst → shell → sets ----------------------------
//
// netbsdSets follows the documented headless path: the boot-com ISO
// is NetBSD's serial-console build of the same installer — fetched as
// a companion from the release's images dir (quickget's catalog ISO
// is the VGA build). Serial sysinst → Utility menu → /bin/sh gives a
// shell; the script partitions via GPT wedges, untars the sets off
// the CD, writes bootblocks/rc.conf and powers off.
type netbsdSets struct{}

func (n *netbsdSets) id() string                 { return "netbsd-sets" }
func (n *netbsdSets) needsSecondBoot() bool      { return true }
func (n *netbsdSets) interactive() bool          { return false }
func (n *netbsdSets) completion() completion     { return completion{kind: completePoweroff} }
func (n *netbsdSets) postInstallFiles() []string { return nil }
func (n *netbsdSets) dropConfKeys() []string {
	return []string{"iso", "fixed_iso"}
}
func (n *netbsdSets) sshUser(p *Profile) string { return p.Identity.Username }

func (n *netbsdSets) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a NetBSD ISO VM?", r.confPath)
	}
	// The serial build of the same release lives next to the catalog
	// ISO on the CDN — deterministic name per release. "latest" has no
	// CDN dir, so resolve the version the fetch actually landed from
	// the ISO filename (NetBSD-<rel>-amd64.iso).
	rel := r.p.System.Release
	if m := regexp.MustCompile(`NetBSD-([0-9]+(?:\.[0-9]+)*)-amd64`).
		FindStringSubmatch(iso); m != nil {
		rel = m[1]
	}
	com := filepath.Join(r.vmDir, "netbsd-boot-com.iso")
	if _, err := os.Stat(com); err != nil {
		url := fmt.Sprintf("https://cdn.netbsd.org/pub/NetBSD/NetBSD-%s/"+
			"amd64/installation/cdrom/boot-com.iso", rel)
		if err := fetchFile(url, com); err != nil {
			return fmt.Errorf("netbsd boot-com.iso: %w", err)
		}
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderNetbsdInstall(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["iso"] = com // the serial build replaces the VGA media for this boot
	return confSet(r.confPath, edits)
}

func (n *netbsdSets) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	log := filepath.Join(r.artDir, "serial.log")
	if b, err := os.ReadFile(log); err == nil &&
		strings.Contains(string(b), "install.sh") {
		r.e.progress("await-install", "install already started — waiting for poweroff")
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
	}
	// boot-com boots straight into sysinst on com0, but on serial it
	// first asks for a terminal type and then shows a language menu —
	// answer both only when they fired without the main menu being
	// drawn yet (an 'a' at the main menu would pick Install, not
	// English). Main menu items then take single-letter shortcuts:
	// 'e' = Utility menu, 'a' = Run /bin/sh. Letter layouts held
	// steady across 9/10/11; a menu reshuffle fails loudly at the
	// next pattern wait.
	menu := `Install NetBSD to hard disk|Utility menu|sysinst`
	menuRe := regexp.MustCompile(menu)
	if err := r.waitSerialPattern(ctx,
		`Terminal type|Installation messages|`+menu, 15*time.Minute); err != nil {
		return err
	}
	time.Sleep(time.Second)
	if b, _ := os.ReadFile(log); bytes.Contains(b, []byte("Terminal type")) &&
		!menuRe.Match(b) {
		if err := r.ser.write("\n"); err != nil {
			return fmt.Errorf("serial term: %w", err)
		}
		time.Sleep(1500 * time.Millisecond)
	}
	if err := r.waitSerialPattern(ctx,
		`Installation messages|`+menu, 2*time.Minute); err != nil {
		return err
	}
	time.Sleep(time.Second)
	if b, _ := os.ReadFile(log); bytes.Contains(b, []byte("Installation messages")) &&
		!menuRe.Match(b) {
		if err := r.ser.write("a"); err != nil {
			return fmt.Errorf("serial lang: %w", err)
		}
	}
	if err := r.waitSerialPattern(ctx, menu, 3*time.Minute); err != nil {
		return err
	}
	time.Sleep(3 * time.Second)
	if err := r.ser.write("e"); err != nil {
		return fmt.Errorf("serial nav: %w", err)
	}
	if err := r.waitSerialPattern(ctx,
		`Utility menu|/bin/sh`, 2*time.Minute); err != nil {
		return err
	}
	time.Sleep(time.Second)
	if err := r.ser.write("a"); err != nil {
		return fmt.Errorf("serial nav: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `#`, 2*time.Minute); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	// Bring slirp up statically (the installer env has no DHCP client
	// running yet): virtio-net is vioif0, e1000 would be wm0 — try
	// both, then ftp(1) pulls the script (NetBSD ftp does HTTP).
	cmd := fmt.Sprintf(
		"ifconfig vioif0 inet 10.0.2.15 netmask 255.255.255.0 up "+
			"|| ifconfig wm0 inet 10.0.2.15 netmask 255.255.255.0 up; "+
			"route add default 10.0.2.2 2>/dev/null; "+
			"ftp -o - http://10.0.2.2:%d/install.sh | sh\n", r.artPort)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "install command sent — netbsd install running")
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
}
