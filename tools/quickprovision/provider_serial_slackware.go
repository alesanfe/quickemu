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

// provider_serial_slackware.go — serial-console installer driver.

// --- Slackware serial install ----------------------------------------
//
// slackwareLive: the install media boots to a bare `slackware login:`
// (root, no password); the script partitions, installpkg's every
// series from the mounted CD (Slackware's recommended full install),
// writes lilo.conf/elilo.conf, and enables sshd+DHCP by hand — no
// dialog tools needed.
type slackwareLive struct{}

func (s *slackwareLive) id() string            { return "slackware-live" }
func (s *slackwareLive) needsSecondBoot() bool { return true }
func (s *slackwareLive) interactive() bool     { return false }

// completion is serial, not poweroff: the guest script echoes
// __SLACKWARE_SETUP_DONE__ only after installpkg+config+lilo all
// succeed, then powers off via an EXIT trap that also fires on
// failure — a mid-install failure powers off WITHOUT the marker and
// await-install reports the dead guest instead of a false success.
func (s *slackwareLive) completion() completion {
	return completion{kind: completeSerial, serialRegex: "__SLACKWARE_SETUP_DONE__"}
}
func (s *slackwareLive) postInstallFiles() []string { return nil }
func (s *slackwareLive) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (s *slackwareLive) sshUser(p *Profile) string { return p.Identity.Username }

func (s *slackwareLive) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a Slackware ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	// The ISO nests the kernel under kernels/<variant>/bzImage and
	// every isolinux label boots it with SLACK_KERNEL=<variant> —
	// the initramfs only carries modules for that flavour, so the
	// extracted kernel and boot_args must name the same variant.
	// 15.0 ships huge.s alone (hugesmp is gone); older media may
	// only carry hugesmp.s, so probe in preference order.
	var kern map[string]string
	variant := ""
	var err error
	for _, v := range []string{"huge.s", "hugesmp.s"} {
		if kern, err = extractBootfiles(iso, "kernels/"+v, r.vmDir,
			[]string{"bzimage"}); err == nil {
			variant = v
			break
		}
	}
	if err != nil {
		return fmt.Errorf("slackware kernel: %w", err)
	}
	initrd, err := extractBootfiles(iso, "isolinux", r.vmDir,
		[]string{"initrd.img"})
	if err != nil {
		return fmt.Errorf("slackware initrd: %w", err)
	}
	got := map[string]string{"bzImage": kern["bzimage"], "initrd.img": initrd["initrd.img"]}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderSlackwareInstall(r.p, hash, keys)), 0o644); err != nil {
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
	edits["kernel"] = got["bzImage"]
	edits["initrd"] = got["initrd.img"]
	// Mirrors the ISO's isolinux append line minus the initrd key the
	// launcher adds itself.
	edits["boot_args"] = "console=ttyS0 load_ramdisk=1 prompt_ramdisk=0 rw " +
		"printk.time=0 SLACK_KERNEL=" + variant
	return confSet(r.confPath, edits)
}

func (s *slackwareLive) driveInstall(ctx context.Context, r *runCtx) error {
	// The installer init asks for a keyboard map before getty starts
	// ("Enter 1 to select a keyboard map:") — answer Enter for the US
	// default or the boot stalls there forever: the real KVM run sat
	// on this prompt for the whole 15m login wait.
	if err := s.answerKeyboardPrompt(ctx, r); err != nil {
		return err
	}
	// slackware login: root (no password on the install media). The
	// installer initramfs ships wget but NOT curl (verified in
	// initrd.img) — the shared curl command died with "command not
	// found" on the real KVM run — and although udev auto-loads
	// virtio_net (eth0 is UP in the env), the env has NO
	// /usr/share/udhcpc/default.script: udhcpc obtains the 10.0.2.15
	// lease but never configures the interface, so the fetch died
	// with "Network is unreachable". Verified live on a scratch
	// boot: static slirp addressing (10.0.2.15/24 via 10.0.2.2,
	// DNS 10.0.2.3 — QEMU user-net defaults the launcher always
	// uses) turns the same wget into "Connection refused" against
	// a closed port, i.e. a working route. The prelude walks
	// /sys/class/net (mounted by rc.S), skips lo, and configures
	// the first real NIC before the fetch on the same line.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint:  `slackware login:|login:`,
		loginReply: "root\n",
		prompt:     `root@slackware|root@darkstar|/#`,
		fetch:      "wget -qO-",
		pre: "for i in /sys/class/net/*; do i=${i##*/}; " +
			"[ \"$i\" = lo ] && continue; " +
			"ifconfig $i 10.0.2.15 netmask 255.255.255.0 up " +
			"2>/dev/null && route add default gw 10.0.2.2 " +
			"2>/dev/null && break; done; " +
			"echo nameserver 10.0.2.3 > /etc/resolv.conf",
		doneMarker: "__SLACKWARE_SETUP_DONE__"})
}

var (
	slackKbdRe    = regexp.MustCompile(`Enter 1 to select a keyboard map:`)
	slackLoginRe  = regexp.MustCompile(`slackware login:|login:`)
	slackPromptRe = regexp.MustCompile(`root@slackware|root@darkstar|/#`)
)

// answerKeyboardPrompt watches NEW serial output (bytes past serMark,
// so a resumed run's stale prompt can't retrigger) for the installer's
// keyboard gate and answers it with Enter — US layout, the unattended
// default. It peeks without consuming: the login dance below still
// needs to see a fresh `slackware login:`. Bails early when the getty
// arrives first (media that skip the keyboard question) or the guest
// dies; a media that never asks just proceeds to the login wait.
func (s *slackwareLive) answerKeyboardPrompt(ctx context.Context, r *runCtx) error {
	log := filepath.Join(r.artDir, "serial.log")
	// Resume guard — same check driveSerialScript makes: if the install
	// command already went out, the console belongs to the installer;
	// a stray newline could answer one of its dialogs.
	if b, err := os.ReadFile(log); err == nil &&
		strings.Contains(squashWS(string(b)), "install.sh|sh") {
		return nil
	}
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		if pid := int(r.qemuPID.Load()); pid > 0 && !pidAlive(pid) {
			return fmt.Errorf("guest exited before login")
		}
		if b, err := os.ReadFile(log); err == nil && int64(len(b)) > r.serMark {
			fresh := b[r.serMark:]
			if slackKbdRe.Match(fresh) {
				r.e.progress("await-install", "answering keyboard-map prompt (US)")
				if err := r.ser.write("\n"); err != nil {
					return fmt.Errorf("serial keyboard answer: %w", err)
				}
				return nil
			}
			if slackLoginRe.Match(fresh) || slackPromptRe.Match(fresh) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil
}
