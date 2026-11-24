package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// --- dialog-driven serial installs -----------------------------------
//
// dialogStep is one wait→type turn of an interactive installer:
// wait for the pattern, settle, then send reply. An empty reply waits
// without sending (e.g. let a long-running phase finish).
type dialogStep struct {
	pattern string        // regex to wait for in serial.log
	reply   string        // bytes to send once seen; "" = wait only
	timeout time.Duration // 0 → 5m default
}

// driveSerialDialog walks a question/answer list on the serial console
// — for installers with no answer file whose prompts are predictable
// (VyOS `install image`, RouterOS first login). Idempotent across
// resume like driveSerialScript: once the log shows the finish marker
// we just wait for poweroff.
func driveSerialDialog(ctx context.Context, r *runCtx, steps []dialogStep,
	finishMarker string) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	log := filepath.Join(r.artDir, "serial.log")
	if finishMarker != "" {
		if b, err := os.ReadFile(log); err == nil &&
			strings.Contains(string(b), finishMarker) {
			r.e.progress("await-install", "install already ran — waiting for poweroff")
			return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
		}
	}
	if err := walkDialog(ctx, r, steps); err != nil {
		return err
	}
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
}

// walkDialog is the wait/reply loop without the terminal poweroff
// wait — providers whose middle questions vary by release interleave
// their own loops between fixed step runs.
func walkDialog(ctx context.Context, r *runCtx, steps []dialogStep) error {
	for i, st := range steps {
		to := st.timeout
		if to == 0 {
			to = 5 * time.Minute
		}
		if err := r.waitSerialPattern(ctx, st.pattern, to); err != nil {
			return fmt.Errorf("dialog step %d (%s): %w", i, st.pattern, err)
		}
		if st.reply == "" {
			continue
		}
		time.Sleep(1500 * time.Millisecond) // let the prompt finish drawing
		if err := r.ser.write(st.reply); err != nil {
			return fmt.Errorf("dialog step %d send: %w", i, err)
		}
	}
	return nil
}

// --- VyOS serial `install image` --------------------------------------
//
// vyosLive: the live ISO boots to a vyos/vyos login; there is no
// answer file, but the whole install is the `install image` script's
// fixed question sequence — a dialog we can drive blind. The trick
// that makes SSH work afterwards: we configure the LIVE system first
// (eth0 dhcp, ssh service, our pubkey under `system login`), then let
// the installer's "copy live config?" step carry it into the image.
// Kernel/initrd are extracted (live/vmlinuz, live/initrd.img) so
// console=ttyS0 lands the login on the serial socket.
type vyosLive struct{}

func (y *vyosLive) id() string                 { return "vyos-live" }
func (y *vyosLive) needsSecondBoot() bool      { return true }
func (y *vyosLive) interactive() bool          { return false }
func (y *vyosLive) completion() completion     { return completion{kind: completePoweroff} }
func (y *vyosLive) postInstallFiles() []string { return nil }
func (y *vyosLive) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}

// sshUser: the profile user is created in the live config below (the
// installer copies it into the image), so SSH lands on it — not on
// the stock vyos account — and the env user-* checks see the profile
// identity they assert.
func (y *vyosLive) sshUser(p *Profile) string {
	if p.Identity.Username != "" {
		return p.Identity.Username
	}
	return "vyos"
}

func (y *vyosLive) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a VyOS ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	got, err := extractCandidates(iso, r.vmDir, [][]string{
		{"live", "vmlinuz", "initrd.img"},
		{"boot", "vmlinuz", "initrd.img"},
	})
	if err != nil {
		return fmt.Errorf("vyos boot files: %w", err)
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = firstOf(got, "vmlinuz")
	edits["initrd"] = firstOf(got, "initrd.img")
	// The live env mounts the attached ISO — console=ttyS0 puts the
	// getty on the serial socket.
	edits["boot_args"] = "console=ttyS0 boot=live components hostname=vyos username=vyos"
	return confSet(r.confPath, edits)
}

func (y *vyosLive) driveInstall(ctx context.Context, r *runCtx) error {
	pw := r.p.Identity.Password
	if pw == "" {
		pw = "vyos" // installer requires a password; profile default
	}
	host := r.p.Identity.Hostname
	if host == "" {
		host = "vyos"
	}
	u := r.p.Identity.Username
	if u == "" {
		u = "vyos"
	}
	steps := []dialogStep{
		{pattern: `vyos login:|login:`, reply: "vyos\n", timeout: 15 * time.Minute},
		{pattern: `Password:`, reply: "vyos\n"},
		{pattern: `vyos@vyos.*~\$`, reply: "configure\n"},
		// Entering configure prints "[edit]" ONCE then the '#'-tailed
		// prompt — the banner never re-prints, so each set waits for
		// the re-prompt instead. (Serial matching is ordered: a stale
		// [edit] behind the cursor can never satisfy a later wait.)
		{pattern: `\[edit\]`, reply: "set interfaces ethernet eth0 address dhcp\n"},
		// Configure the LIVE env: dhcp + ssh + our key — install
		// image copies this config into the installed image.
		{pattern: `vyos@vyos#`, reply: "set service ssh\n"},
		{pattern: `vyos@vyos#`, reply: "set system host-name " + host + "\n"},
		{pattern: `vyos@vyos#`, reply: "set system login user vyos authentication public-keys qp type ssh-ed25519\n"},
		// The `key` node takes just the base64 blob — passing the full
		// "type blob comment" pubkey string fails validation on 1.5+.
		{pattern: `vyos@vyos#`, reply: "set system login user vyos authentication public-keys qp key " + pubKeyBlob(r.kp.pub) + "\n"},
	}
	// Profile user as a real login account (admin level → sudo
	// group) — the installer copies the whole live config into the
	// image, so the provisioned system carries the identity the
	// profile asked for. Skipped when it already IS the vyos login.
	if u != "vyos" {
		steps = append(steps,
			dialogStep{pattern: `vyos@vyos#`, reply: "set system login user " + u + " authentication public-keys qp type ssh-ed25519\n"},
			dialogStep{pattern: `vyos@vyos#`, reply: "set system login user " + u + " authentication public-keys qp key " + pubKeyBlob(r.kp.pub) + "\n"},
			dialogStep{pattern: `vyos@vyos#`, reply: "set system login user " + u + " level admin\n"},
		)
	}
	steps = append(steps, []dialogStep{
		{pattern: `vyos@vyos#`, reply: "commit\n"},
		{pattern: `vyos@vyos#`, reply: "save\n", timeout: 3 * time.Minute},
		// discard clears any staged-but-uncommittable changes so the
		// exit below always lands in op mode — without it a failed
		// commit leaves us in [edit] where `install image` runs as
		// coreutils and the whole flow derails.
		{pattern: `vyos@vyos#`, reply: "discard\n"},
		{pattern: `vyos@vyos#`, reply: "exit\n"},
		// op prompt is 'vyos@vyos:~$' — [edit] ends in '#' so require
		// the '~$' tail or a stuck configure block is never caught.
		{pattern: `~\$`, reply: "install image\n"},
		{pattern: `Would you like to continue`, reply: "y\n"},
	}...)
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	log := filepath.Join(r.artDir, "serial.log")
	if b, err := os.ReadFile(log); err == nil &&
		strings.Contains(string(b), "install image") {
		r.e.progress("await-install", "install already ran — waiting for poweroff")
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
	}
	if err := walkDialog(ctx, r, steps); err != nil {
		return err
	}
	// The installer's questions vary by release — rolling adds an
	// image-name prompt, console/drive/GRUB picks shuffle — so the
	// loop classifies the question the guest is VISIBLY waiting on
	// (the buffer tail), not the line a pattern happened to land in:
	// questions never queue (each waits for input), so the last
	// printed prompt is always the live one. Answers: the password
	// for pw-shaped prompts, y for [y/N]/[Y/n] confirmations (Enter
	// picks the printed default — on "delete all data" that's N and
	// the install aborts), n for the reboot offer (we power off
	// ourselves), Enter for every "(Default: X)" pick. Ends when the
	// live shell prompt returns.
	deadline := time.Now().Add(timeout)
questions:
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if pid := int(r.qemuPID.Load()); pid > 0 && !pidAlive(pid) {
			break // guest powered off mid-install
		}
		b, _ := os.ReadFile(log)
		if int64(len(b)) <= r.serMark {
			time.Sleep(time.Second)
			continue
		}
		tail := string(b[r.serMark:])
		if len(tail) > 400 {
			tail = tail[len(tail)-400:]
		}
		t := strings.TrimRight(tail, "\r\n\x00")
		tc := strings.TrimRight(t, " ")
		var reply string
		switch {
		case strings.HasSuffix(tc, "vyos@vyos:~$"):
			if err := r.ser.write("sudo poweroff\n"); err != nil {
				return fmt.Errorf("poweroff: %w", err)
			}
			r.serMark = int64(len(b))
			break questions
		case strings.Contains(t, "assword for"),
			strings.Contains(t, "onfirm password"),
			strings.Contains(t, "etype"),
			strings.Contains(t, "Non-empty value required"):
			reply = pw + "\n"
		case strings.Contains(t, "eboot"):
			reply = "n\n"
		case strings.Contains(t, "[y/N]"),
			strings.Contains(t, "[Y/n]"),
			strings.Contains(t, "delete all data"),
			strings.Contains(t, "destroy all data"):
			reply = "y\n"
		case strings.HasSuffix(t, "? "),
			strings.HasSuffix(t, ") "),
			strings.HasSuffix(t, "] "),
			strings.HasSuffix(t, ": "):
			reply = "\n"
		default:
			time.Sleep(time.Second)
			continue
		}
		r.serMark = int64(len(b))
		time.Sleep(500 * time.Millisecond)
		if err := r.ser.write(reply); err != nil {
			return fmt.Errorf("install answer: %w", err)
		}
	}
	if time.Now().After(deadline) {
		return fmt.Errorf("vyos install questions not finished within %v", timeout)
	}
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
}

// --- OpenWrt serial first-boot config ---------------------------------
//
// openwrtSerial: the x86 image is already-installed — "installing" is
// really first-boot provisioning. The image's own bootloader enables
// ttyS0 (cloud-oriented build), the console shows "Please press Enter
// to activate this console" → root shell, no login. We fetch and run a
// script that sets hostname, injects our pubkey into dropbear,
// switches lan to dhcp (slirp), enables ssh and powers off — the
// sealed VM then boots straight to a reachable system.
type openwrtSerial struct{}

func (o *openwrtSerial) id() string                 { return "openwrt-serial" }
func (o *openwrtSerial) needsSecondBoot() bool      { return true }
func (o *openwrtSerial) interactive() bool          { return false }
func (o *openwrtSerial) completion() completion     { return completion{kind: completePoweroff} }
func (o *openwrtSerial) postInstallFiles() []string { return nil }
func (o *openwrtSerial) dropConfKeys() []string     { return nil }
func (o *openwrtSerial) sshUser(p *Profile) string  { return "root" }

func (o *openwrtSerial) prepare(r *runCtx) error {
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(renderOpenwrtConfig(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	r.e.progress("prepare",
		fmt.Sprintf("first-boot script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed") // no cloud-init — raw image, serial-driven
	return confSet(r.confPath, edits)
}

func (o *openwrtSerial) driveInstall(ctx context.Context, r *runCtx) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	log := filepath.Join(r.artDir, "serial.log")
	if b, err := os.ReadFile(log); err == nil &&
		strings.Contains(string(b), "install.sh") {
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
	}
	if err := r.waitSerialPattern(ctx,
		`press Enter to activate|root@OpenWrt|~ #`, 10*time.Minute); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	if err := r.ser.write("\n"); err != nil {
		return fmt.Errorf("serial wake: %w", err)
	}
	if err := r.waitSerialPattern(ctx, `root@.*#|~ #`, 2*time.Minute); err != nil {
		return err
	}
	time.Sleep(time.Second)
	// The stock lan iface is static 192.168.1.1 with no route to
	// slirp — re-point it at a static slirp address (udhcpc's backoff
	// can outrun any sane fetch deadline). install.sh rewrites the
	// whole config to dhcp for the sealed image anyway.
	pre := "uci set network.lan.proto='static'; " +
		"uci set network.lan.ipaddr='10.0.2.15'; " +
		"uci set network.lan.netmask='255.255.255.0'; " +
		"uci set network.lan.gateway='10.0.2.2'; " +
		"uci commit network; /etc/init.d/network restart\n"
	if err := r.ser.write(pre); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	time.Sleep(3 * time.Second)
	// Retry the fetch in-guest until the restarted interface is back —
	// staging to a file keeps a half-fetched body away from sh.
	cmd := fmt.Sprintf("for i in $(seq 30); do "+
		"wget -qO /tmp/qp.sh http://10.0.2.2:%d/install.sh && break; "+
		"sleep 2; done; sh /tmp/qp.sh\n", r.artPort)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "config script sent — openwrt first-boot running")
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
}

// --- MikroTik CHR serial config ---------------------------------------
//
// routerosChr: CHR is a raw cloud image with serial console enabled by
// default. First login as admin runs a fixed dialog (license prompt,
// optional password change) ending at the `[admin@MikroTik] >` CLI —
// we then fetch our pubkey + an .rsc script over slirp, import it,
// and `/system shutdown` seals the configured image.
type routerosChr struct{}

func (m *routerosChr) id() string                 { return "routeros-chr" }
func (m *routerosChr) needsSecondBoot() bool      { return true }
func (m *routerosChr) interactive() bool          { return false }
func (m *routerosChr) completion() completion     { return completion{kind: completePoweroff} }
func (m *routerosChr) postInstallFiles() []string { return nil }
func (m *routerosChr) dropConfKeys() []string     { return nil }
func (m *routerosChr) sshUser(p *Profile) string  { return "admin" }

func (m *routerosChr) prepare(r *runCtx) error {
	// RouterOS's /user ssh-keys import reads only the FIRST key line
	// of a file — and on 7.12 a multi-line file imports nothing at
	// all (verified live on CHR 7.12.1: a 2-key qp.pub yielded zero
	// authorized keys → wait-ssh auth failure). Ship exactly one key:
	// the ed25519 line, which every supported RouterOS release accepts.
	if err := os.WriteFile(filepath.Join(r.artDir, "qp.pub"),
		[]byte(r.kp.pubLines()[0]+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.artDir, "inst.rsc"),
		[]byte(renderRouterosConfig(r.p)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	r.e.progress("prepare",
		fmt.Sprintf("rsc script at http://10.0.2.2:%d/inst.rsc", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	return confSet(r.confPath, edits)
}

func (m *routerosChr) driveInstall(ctx context.Context, r *runCtx) error {
	pw := r.p.Identity.Password
	if pw == "" {
		pw = "Qp#" + r.vmName // RouterOS wants a non-empty admin password
	}
	// RouterOS's serial line editor submits on CR only — an LF leaves
	// the typed command in the input buffer. And the idle prompt must
	// be anchored to the end of the captured output: every typed char
	// redraws "<prompt><partial>" so a bare `MikroTik] >` wait fires
	// mid-typing and the next reply lands inside the unsubmitted line.
	// Match on 'admin@' — inst.rsc renames the identity, so the host
	// half of the prompt changes mid-dialog.
	prompt := `admin@[^]\n]*\] >\s*$`
	steps := []dialogStep{
		{pattern: `[Ll]ogin:`, reply: "admin\r", timeout: 15 * time.Minute},
		// CHR's stock admin account has a blank password — Enter.
		{pattern: `assword:`, reply: "\r"},
		// First-login flow varies by RouterOS release: license
		// prompt → optional forced password change → CLI prompt.
		// The password-change patterns are loose so a release that
		// skips them still lands at the CLI.
		{pattern: `software license|new password|MikroTik\] >`, reply: "n\r"},
		// The masked password prompts use CR-based line editing —
		// terminate the entries with CR or they never submit.
		{pattern: `new password|MikroTik\] >`, reply: pw + "\r"},
		{pattern: `repeat|confirm|MikroTik\] >`, reply: pw + "\r"},
		{pattern: prompt, reply: fmt.Sprintf(
			"/tool fetch url=\"http://10.0.2.2:%d/qp.pub\" dst-path=qp.pub\r", r.artPort)},
		// fetch prints a live status meter — 'finished'/'failed' is
		// the terminal frame, not the redraws while it downloads.
		{pattern: `status: (finished|failed)|no such|cannot`, reply: ""},
		{pattern: prompt, reply: fmt.Sprintf(
			"/tool fetch url=\"http://10.0.2.2:%d/inst.rsc\" dst-path=inst.rsc\r", r.artPort)},
		{pattern: `status: (finished|failed)|no such|cannot`, reply: ""},
		{pattern: prompt, reply: "/import file-name=inst.rsc\r", timeout: 3 * time.Minute},
		{pattern: prompt, reply: "/system shutdown\r"},
		{pattern: `[yY]/[nN]|confirm`, reply: "y\r"},
	}
	return driveSerialDialog(ctx, r, steps, "/system shutdown")
}
