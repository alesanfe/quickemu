package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// provider_serial_netbsd.go — serial-console installer driver. (named *_fbsd/_netsets: bare _freebsd/_netbsd filename suffixes are GOOS build constraints)

// shellRowRe finds the option letter sysinst drew on the shell row of
// a menu ("c: Run /bin/sh"), so the driver can press the right letter
// regardless of how the release ordered its menu.
var shellRowRe = regexp.MustCompile(`([a-z])\s*:\s*[^\n:]{0,24}(bin/|shell)`)

// stripSerialEscapes removes ANSI/VT ACS sequences and NUL padding
// from captured serial output, leaving the text the guest meant to
// draw — needed to read option letters out of curses menu redraws.
func stripSerialEscapes(b []byte) []byte {
	re := regexp.MustCompile("\x1b\\[[0-9;?]*[a-zA-Z]|\x1b[()][0-9A-B]|\x00")
	return re.ReplaceAll(b, nil)
}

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

// NetBSD base carries no sudo/doas — the provision channel logs in
// as root over the key install.sh wrote (PermitRootLogin
// prohibit-password permits keys), same model as openbsdAutoinstall.
func (n *netbsdSets) sshUser(p *Profile) string { return "root" }

func (n *netbsdSets) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a NetBSD ISO VM?", r.confPath)
	}
	// The serial build of the same release lives next to the catalog
	// ISO on the CDN — deterministic name per release. "latest" has no
	// CDN dir, so resolve the version the fetch actually landed from
	// the ISO filename (NetBSD-<rel>-amd64.iso).
	rel := netbsdISORelease(iso, r.p.System.Release)
	com := filepath.Join(r.vmDir, "netbsd-boot-com.iso")
	if _, err := os.Stat(com); err != nil {
		url := fmt.Sprintf("https://cdn.netbsd.org/pub/NetBSD/NetBSD-%s/"+
			"amd64/installation/cdrom/boot-com.iso", rel)
		if err := fetchFile(url, com); err != nil {
			return fmt.Errorf("netbsd boot-com.iso: %w", err)
		}
	}
	// boot-com.iso is only the serial installer env — it carries no
	// binary sets. The catalog ISO stays attached as the payload
	// media so the script can untar sets straight off the CD.
	// The launcher puts iso= at ide index=2 (guest cd1) and
	// fixed_iso= at index=1 (guest cd0) — and SeaBIOS boots index=1
	// first, so boot-com must ride fixed_iso to be the boot device
	// (verified live: iso=boot-com at index=2 leaves the guest on the
	// main ISO's VGA console with a dead serial).
	mainISO := resolveConfPath(r.confPath, iso)
	if filepath.Base(mainISO) == filepath.Base(com) {
		if fixed := confGet(r.confPath, "fixed_iso"); fixed != "" {
			mainISO = resolveConfPath(r.confPath, fixed)
		}
	}
	if filepath.Base(mainISO) == filepath.Base(com) {
		// Both pointers corrupted to boot-com by an older prepare —
		// recover the payload by filename convention (the catalog
		// ISO lives next to boot-com in the vm dir).
		if m, _ := filepath.Glob(filepath.Join(r.vmDir, "NetBSD-*.iso")); len(m) > 0 {
			mainISO = m[0]
		}
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	// HTTP fallback for the sets payload: the guest's mount_cd9660 of
	// the second cdrom is not guaranteed (seen on 11.0 where every cd
	// probe failed silently and the install produced an unbootable
	// disk with no sets extracted). Extracting the sets here keeps a
	// working path inside the same run — the script prefers the CD
	// and only pulls over slirp when the media won't yield them.
	var setNames []string
	if ns, serr := extractISODir(mainISO, "sets",
		filepath.Join(r.artDir, "sets")); serr == nil {
		setNames = ns
	} else {
		r.e.progress("prepare",
			"could not stage sets from the install ISO — CD mount is the only path left: "+serr.Error())
	}
	if len(setNames) > 0 {
		_ = os.WriteFile(filepath.Join(r.artDir, "sets.list"),
			[]byte(strings.Join(setNames, "\n")+"\n"), 0o644)
	} else {
		r.e.progress("prepare",
			"no binary sets extracted from "+filepath.Base(mainISO)+
				" — guest HTTP fallback will 404")
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderNetbsdInstall(r.p, hash, keys, port)), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	// index=2 iso: payload media the guest mounts as cd1 for sets.
	// index=1 fixed_iso: boot-com — the slot SeaBIOS boots first.
	edits["iso"] = mainISO
	edits["fixed_iso"] = com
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
	// first asks for a terminal type and may show a language menu —
	// the order and presence of those pre-prompts varies by release,
	// so each match is answered in turn until the main menu shows.
	// Main menu items take single-letter shortcuts that HIGHLIGHT
	// the row — Enter activates it. 'e' = Utility menu; the shell
	// row's letter is read off the submenu the release draws.
	menu := `Install NetBSD to hard disk|Utility menu|sysinst`
	deadline := time.Now().Add(15 * time.Minute)
	for {
		line, err := r.waitSerialMatch(ctx,
			`Terminal type|Installation messages|`+menu,
			time.Until(deadline))
		if err != nil {
			return err
		}
		switch {
		case strings.Contains(line, "Terminal type"):
			if err := r.ser.write("\n"); err != nil {
				return fmt.Errorf("serial term: %w", err)
			}
		case strings.Contains(line, "Installation messages"):
			// 'a' (English) is already the highlighted row — Enter
			// activates it either way. Sending the bare letter is a
			// no-op when the menu wants activation-by-Enter, and
			// "a\n" would pick Install if the letter hotkey-fired.
			if err := r.ser.write("\n"); err != nil {
				return fmt.Errorf("serial lang: %w", err)
			}
		default:
			goto atMenu
		}
	}
atMenu:
	time.Sleep(3 * time.Second)
	// sysinst letters only highlight a row — Enter activates it.
	// 'e' then CR opens the Utility menu; waiting for the row text
	// alone would match the highlight without the submenu opening.
	if err := r.ser.write("e\r"); err != nil {
		return fmt.Errorf("serial nav: %w", err)
	}
	if err := r.waitSerialPattern(ctx,
		`bin/sh|Shell|timezone`, 2*time.Minute); err != nil {
		return err
	}
	time.Sleep(time.Second)
	// The submenu's shell row letter varies across releases — read
	// which letter the menu drew next to the shell entry, press
	// it plus CR. Default 'e' covers the common layout.
	letter := "e"
	if b, err := os.ReadFile(log); err == nil {
		row := stripSerialEscapes(b)
		if m := shellRowRe.FindSubmatch(row); len(m) > 0 {
			letter = string(m[1])
		}
	}
	if err := r.ser.write(letter + "\r"); err != nil {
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

// netbsdISORelease recovers the release from the ISO's CDN filename
// (NetBSD-<rel>-amd64.iso) — "latest" confs have no CDN dir, so the
// boot-com URL must key on what actually landed, not the alias.
func netbsdISORelease(iso, fallback string) string {
	if m := regexp.MustCompile(`NetBSD-([0-9]+(?:\.[0-9]+)*)-amd64`).
		FindStringSubmatch(iso); m != nil {
		return m[1]
	}
	return fallback
}
