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

// squashWS strips whitespace so a console-wrapped echo still matches:
// serial.log records "install.s\r\nh |\r\nsh" when the 80-col wrap
// lands inside the command, and the resume check must still see it.
func squashWS(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		}
		return r
	}, s)
}

// serial machinery shared by every driver in provider_serial_*.go —
// the serialDriver contract, the prompt spec and the script pump.
type serialDriver interface {
	driveInstall(ctx context.Context, r *runCtx) error
}

// archPacstrap: the arch ISO drops to a root shell on console — there
// is no unattended boot param. We extract the kernel+initramfs, boot
// with console=ttyS0 so the shell lives on the serial socket, wait for
// the archiso prompt, type a fetch-and-run of the install script the
// embedded HTTP server is holding, and let the script's `poweroff`
// be the completion signal. pacstrap rather than archinstall: the
// latter's config schema moves between releases, base+linux+pacstrap
// is stable since forever.
type archPacstrap struct{}

func (a *archPacstrap) id() string                 { return "arch-pacstrap" }
func (a *archPacstrap) needsSecondBoot() bool      { return true }
func (a *archPacstrap) interactive() bool          { return false }
func (a *archPacstrap) completion() completion     { return completion{kind: completePoweroff} }
func (a *archPacstrap) postInstallFiles() []string { return nil }
func (a *archPacstrap) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (a *archPacstrap) sshUser(p *Profile) string { return p.Identity.Username }

func (a *archPacstrap) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this an Arch ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	// Modern archiso: arch/boot/x86_64/{vmlinuz-linux,initramfs-linux.img}.
	// Parabola's 2019 fork: parabola/boot/x86_64/{vmlinuz,parabolaiso.img}
	// with parabolaiso_* boot params instead of archiso_*.
	par := r.p.System.OS == "parabola"
	want := []string{"vmlinuz-linux", "initramfs-linux.img"}
	dir := "arch/boot/x86_64"
	if par {
		want = []string{"vmlinuz", "parabolaiso.img"}
		dir = "parabola/boot/x86_64"
	}
	got, err := extractBootfiles(iso, dir, r.vmDir, want)
	if err != nil {
		return fmt.Errorf("archiso boot files: %w", err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	script := renderArchInstall(r.p, hash, keys)
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte(script), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port // driveInstall builds the fetch URL from this
	r.e.progress("prepare",
		fmt.Sprintf("install script at http://10.0.2.2:%d/install.sh", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	// SeaBIOS unless the profile asks otherwise: the install script
	// partitions a single bootable MBR slice with no ESP, so under
	// OVMF the bootctl path dies and the second boot falls through
	// to PXE (real KVM: archlinux-latest sat at "Start PXE over
	// IPv4" forever). grub-install i386-pc is the path that works.
	if r.p.Machine.Boot == "" {
		edits["boot"] = "legacy"
	}
	edits["kernel"] = got["vmlinuz-linux"]
	if edits["kernel"] == "" {
		edits["kernel"] = got["vmlinuz"]
	}
	edits["initrd"] = got["initramfs-linux.img"]
	if edits["initrd"] == "" {
		edits["initrd"] = got["parabolaiso.img"]
	}
	// *isobasedir+*isodevice let initramfs mount the attached ISO as
	// the live root (parabola renames the archiso param prefix);
	// console=ttyS0 puts the root shell on the serial socket.
	if par {
		edits["boot_args"] = "console=ttyS0 parabolaisobasedir=parabola parabolaisodevice=/dev/sr0"
	} else {
		edits["boot_args"] = "console=ttyS0 archisobasedir=arch archisodevice=/dev/sr0"
	}
	return confSet(r.confPath, edits)
}

// driveInstall → shared serial-script driver below.
func (a *archPacstrap) driveInstall(ctx context.Context, r *runCtx) error {
	// archiso's zsh prompt wraps "root" in bold-red ANSI escapes, so a
	// literal "root@archiso" never matches the raw serial buffer —
	// .{0,40} tolerates the colour sequences. The hostname differs per
	// spin (archiso/parabolaiso) — match the getty's bare login: and
	// any root prompt rather than the distro's hostname.
	return driveSerialScript(ctx, r, serialPrompt{
		loginHint: `login:`, loginReply: "root\n", prompt: `root.{0,60}@.{0,60}#|]#`})
}

// slirpLinkUp is the shared "bring up the guest NIC" preamble for
// serial-driven installers: QEMU presents ens10/enp0s10 (and worse)
// on some profiles, so a hardcoded eth0/ens3/enp0s3/enp1s0 list left
// the link DOWN and the seed fetch timed out before install.sh ever
// arrived (nobara liveclone). Enumerate /sys/class/net instead —
// first non-lo iface that accepts `ip link set up` wins, exactly the
// old fixed-list semantics.
const slirpLinkUp = "for q in $(ls /sys/class/net | grep -v '^lo$'); do " +
	"ip link set $q up 2>/dev/null && break; done; "

// serialPrompt configures driveSerialScript's console dance.
type serialPrompt struct {
	loginHint  string // regex that identifies a getty login prompt
	loginReply string // bytes sent at login (may carry a password line)
	// passwordHint + passwordReply split the credential exchange into
	// two writes: some gettys flush pending tty input at the
	// login→password transition, so a "user\npass\n" blob loses the
	// password line and Password: idles into "login: timed out"
	// (void-live, real run). When set, after loginReply the driver
	// waits for passwordHint and sends passwordReply separately.
	// passwordHint empty = legacy single-blob behaviour.
	passwordHint  string
	passwordReply string
	prompt        string // regex for the ready root shell
	fetch         string // downloader prefix; empty = "curl -sf"
	pre           string // extra shell run BEFORE the fetch on the same
	// line (e.g. DHCP bring-up) — chained with ';' so it stays a
	// single serial write and the resume echo-check still sees
	// "install.sh|sh".
	doneMarker string // serial regex that must appear AFTER the fetch
	// before poweroff counts as success — empty keeps the legacy
	// bare-poweroff wait. Providers whose install script can fail
	// AND still power off (EXIT traps, unconditional shutdowns)
	// need this or a half-install reads as complete.
	// failMarker is matched alongside doneMarker: if IT fires
	// instead (e.g. the PID1-shell prompt returning after the
	// install child exits early, or an explicit FAILED trace), the
	// wait aborts immediately instead of burning the full install
	// timeout on a guest that will never power off. Only output
	// past the last consumed marker is scanned, so a prompt that
	// preceded the command cannot false-positive.
	failMarker string
	// elevate + rootPrompt handle media that autologin an
	// UNPRIVILEGED user instead of root (NixOS ≥26 boots straight to
	// `[nixos@nixos ~]$`): when the first prompt regex matched a
	// user shell but rootPrompt has not, elevate is typed once
	// (passwordless sudo on the live media) and the driver waits for
	// rootPrompt before sending the fetch. Empty = root expected.
	elevate    string
	rootPrompt string
	// doneReboots switches completion from "guest powered off" to
	// "guest printed doneMarker then began rebooting" —
	// flatcar-install ends in `reboot`, the SAME qemu would loop the
	// live installer kernel (-kernel/-append are process args) and
	// hold the pidfile launch-installed needs. The marker match is
	// proof the disk is written; the driver kills the guest there
	// exactly like awaitSerialMarker's completeSerial path.
	doneReboots bool
}

// driveSerialScript is the shared live-ISO steering for providers
// whose guests expose a root shell on the serial console: wait for
// the prompt (answering a bare login: if that's what shows), type the
// fetch-and-run of install.sh over slirp, then treat the script's
// poweroff as completion. Idempotent across resume — if the sent
// command already echoes in the log we go straight to waiting for
// poweroff instead of wiping a half-installed disk.
func driveSerialScript(ctx context.Context, r *runCtx, sp serialPrompt) error {
	timeout := time.Duration(r.p.Automation.InstallTimeoutMin) * time.Minute
	fetch := sp.fetch
	var line string
	if fetch == "" {
		// Minimal live/installer envs ship no curl (gparted-live,
		// gnulinex): fall back through wget/busybox before declaring
		// no route. python3 closes the chain — void-live ships NO
		// fetcher of any kind (curl/wget/busybox all absent) but does
		// ship python3, whose urllib is a self-contained http client
		// immune to the rolling-repo dependency rot that killed the
		// xbps-bootstrapped curl (probe-verified on 20250202: live
		// libssh2 too old for repo curl, transaction hell).
		// The download lands in a FILE before execution: streaming
		// `curl | sh` leaves sh blocked mid-script forever when the
		// slirp connection stalls silently (probe-verified on
		// mxlinux-25.4: trace died after blockdev with the disk
		// untouched — wr_bytes=4096 total). --speed-time/--speed-limit
		// cut stalls at 15s so the next fetcher in the chain can try.
		// The whole chain sits inside a bounded retry loop: the command
		// is typed the moment the shell prompt appears, but minimal
		// installers finish DHCP seconds to minutes later — a single
		// shot fails every fetcher in silence (curl -sf) and the run
		// dies as "no network route" even though the network was simply
		// late (nixos-unstable e2e flake pattern, 2026-12). Retrying
		// in-guest is strictly stronger than host-side resends, which
		// only cover serial input loss. The loop is sh-portable — no
		// bashisms, no seq — and a \x03 from the host resend path still
		// interrupts it cleanly if the typed line itself fragments.
		line = fmt.Sprintf(
			`sh -c 'f=/tmp/qp-install.sh; for i in 1 2 3 4 5 6; do rm -f $f; `+
				`curl -sf --speed-time 15 --speed-limit 100 -o $f "$1" || `+
				`wget -q -T 25 -O $f "$1" || `+
				`busybox wget -T 25 -q -O $f "$1" || `+
				`python3 -c "import sys,urllib.request;open(sys.argv[2],\"wb\").write(urllib.request.urlopen(sys.argv[1],timeout=30).read())" "$1" $f; `+
				`[ -s $f ] && break; sleep 10; done; `+
				`[ -s $f ] && exec sh $f' _ http://10.0.2.2:%d/install.sh`, r.artPort)
	} else {
		line = fmt.Sprintf(
			"%s http://10.0.2.2:%d/install.sh | sh", fetch, r.artPort)
	}
	if sp.pre != "" {
		line = sp.pre + "; " + line
	}
	cmd := line + "\n"
	log := filepath.Join(r.artDir, "serial.log")
	// AUT-SER-001: "install already started" needs BOTH the echoed
	// command AND the seed-server fetch — a dropped keystroke
	// ('curl'→'ur') echoes a line that contains "install.sh|sh"
	// yet never fetches anything, which used to read as started.
	// The download-to-file line echoes qp-install.sh instead —
	// either shape corroborates.
	b, err := os.ReadFile(log)
	sq := squashWS(string(b))
	echoed := strings.Contains(sq, "install.sh|sh") ||
		strings.Contains(sq, "qp-install.sh")
	if err == nil && echoed && seedFetchedInstall(r.artDir) {
		r.e.progress("await-install", "install already started — waiting for poweroff")
		return r.awaitSerialDone(ctx, sp, timeout)
	}
	if err := r.waitSerialPattern(ctx, sp.loginHint+`|`+sp.prompt,
		15*time.Minute); err != nil {
		return err
	}
	// The login/prompt specs are regexes — strings.Contains can never
	// match "artixiso login:|login:" literally (the reply was silently
	// skipped → install hung at the getty) nor "root.{0,40}@…#" (the
	// prompt check was dead → a spurious "root\n" hit ready shells).
	loginRe := regexp.MustCompile(sp.loginHint)
	promptRe := regexp.MustCompile(sp.prompt)
	if b, _ := os.ReadFile(log); loginRe.Match(b) &&
		!promptRe.Match(b) && sp.loginReply != "" {
		if err := answerSerialLogin(ctx, r, sp); err != nil {
			return err
		}
	}
	// Autologin-user media (NixOS ≥26): the shell is up but owned by an
	// unprivileged account — promote with sudo before typing the
	// install line or it dies on the first privileged syscall.
	if sp.elevate != "" && sp.rootPrompt != "" &&
		!regexp.MustCompile(sp.rootPrompt).Match(func() []byte {
			b, _ := os.ReadFile(log)
			return b
		}()) {
		if err := r.ser.write(sp.elevate); err != nil {
			return fmt.Errorf("serial elevate: %w", err)
		}
		if err := r.waitSerialPattern(ctx, sp.rootPrompt,
			2*time.Minute); err != nil {
			return fmt.Errorf("root prompt after elevate: %w", err)
		}
	}
	// Let the shell settle past the motd, then send the command.
	time.Sleep(2 * time.Second)
	if err := r.ser.write(cmd); err != nil {
		return fmt.Errorf("serial send: %w", err)
	}
	r.e.progress("await-install", "install command sent — installer running")
	// AUT-SER-001: the echo proves nothing — serial input drops
	// characters at prompt boundaries. The seed log is ground truth:
	// no /install.sh fetch within the grace window means the command
	// never ran, so resend it once before burning the install timeout.
	// A bare leading \n does NOT recover the real loss mode: when the
	// first send fragments, the shell can sit at a continuation prompt
	// (open quote/brace — mxlinux sweep run probe-verified: fragment
	// executed, "bash: syntax error", then the resend was absorbed
	// into the broken multiline input and nothing ever ran). \x03
	// aborts any continuation or partial line in every shell state —
	// THEN the retyped command starts from a clean prompt.
	if !r.awaitSeedFetch(ctx, seedFetchGrace) {
		r.e.progress("await-install",
			"no install.sh fetch seen — resending command once")
		if err := r.ser.write("\x03\n" + cmd); err != nil {
			return fmt.Errorf("serial resend: %w", err)
		}
		if !r.awaitSeedFetch(ctx, seedFetchGrace) {
			return fmt.Errorf("guest never fetched install.sh — " +
				"serial input lost or guest has no network route to the seed")
		}
	}
	return r.awaitSerialDone(ctx, sp, timeout)
}

// answerSerialLogin types the login reply then waits for the ready
// prompt, resending once on miss. When sp.passwordReply is set the
// password goes as its own write after passwordHint fires — a
// "user\npass\n" blob loses the password line to the getty's
// login→password input flush (void-live's Password: idled 60s into
// "login: timed out"). A leading \n on resend aborts any partial
// login first, same as the legacy single-blob path.
func answerSerialLogin(ctx context.Context, r *runCtx, sp serialPrompt) error {
	attempt := func(prefix string) error {
		if err := r.ser.write(prefix + sp.loginReply); err != nil {
			return fmt.Errorf("serial login: %w", err)
		}
		if sp.passwordReply != "" &&
			r.waitSerialPattern(ctx, sp.passwordHint, 30*time.Second) == nil {
			if err := r.ser.write(sp.passwordReply); err != nil {
				return fmt.Errorf("serial password: %w", err)
			}
		}
		return r.waitSerialPattern(ctx, sp.prompt, 2*time.Minute)
	}
	if err := attempt(""); err != nil {
		// Credentials typed at the exact getty-boundary are flushed
		// by agetty's vhangup (real KVM: void's root\n vanished
		// wholesale — no echo, no Password: prompt).
		if err2 := attempt("\n"); err2 != nil {
			return err2
		}
	}
	return nil
}

// seedFetchGrace is how long the guest gets to pull install.sh after
// the command is typed before it is resent once — a var so tests can
// shrink it (AUT-SER-001).
var seedFetchGrace = 90 * time.Second

// seedFetchedInstall reports whether the guest ever pulled
// install.sh from the seed server — the only trustworthy proof the
// typed fetch-and-run actually executed (AUT-SER-001).
func seedFetchedInstall(artDir string) bool {
	b, err := os.ReadFile(filepath.Join(artDir, "http.log"))
	return err == nil && strings.Contains(string(b), "/install.sh 200")
}

// awaitSeedFetch polls the seed request log until install.sh shows a
// 200 or the deadline hits.
func (r *runCtx) awaitSeedFetch(ctx context.Context, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if seedFetchedInstall(r.artDir) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
		}
	}
	return false
}

// awaitSerialDone finishes a serial-driven install: with a doneMarker
// the guest must print it before its poweroff counts — a guest that
// exits without it is a failed install, not a completed one. Without
// one, legacy bare-poweroff semantics apply. doneReboots instead
// treats the marker as final proof, then stops the guest itself —
// the installer was about to reboot the SAME qemu back into the
// live media (-kernel/-append are process args) while holding the
// pidfile launch-installed needs.
func (r *runCtx) awaitSerialDone(ctx context.Context, sp serialPrompt, timeout time.Duration) error {
	doneMarker := sp.doneMarker
	if doneMarker == "" {
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
	}
	pat := doneMarker
	if sp.failMarker != "" {
		pat = doneMarker + "|" + sp.failMarker
	}
	line, err := r.waitSerialMatch(ctx, pat, timeout)
	if err != nil {
		return err
	}
	if sp.failMarker != "" && regexp.MustCompile(sp.failMarker).MatchString(line) {
		return fmt.Errorf("install exited early — serial shows %q before %q", line, doneMarker)
	}
	if sp.doneReboots {
		r.e.progress("await-install", "serial marker matched — installer reboots; stopping guest")
		r.shutdownVM()
		return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, 3*time.Minute)
	}
	r.e.progress("await-install", "serial marker matched — waiting for poweroff")
	return waitPIDGone(ctx, r.e, r.vmDir, r.vmName, timeout)
}
