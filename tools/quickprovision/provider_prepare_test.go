package main

// provider_prepare_test.go — prepare() tests for the providers
// whose fixtures need a real conf + seed ISO: ultramarine-live,
// the seed-boot alternate layouts, hardenedbsd-shell, nocloud-image
// and ubuntu-autoinstall.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUltramarineLivePrepare(t *testing.T) {
	u := &ultramarineLive{}
	// missing iso key → descriptive error (no ISO needed).
	r2, _ := testRunCtx(t)
	if err := u.prepare(r2); err == nil || !strings.Contains(err.Error(), "iso=") {
		t.Fatalf("no-iso %v", err)
	}
	geniso, err := exec.LookPath("genisoimage")
	if err != nil {
		t.Skip("genisoimage not installed — Rock Ridge ISO names required")
	}

	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("r", "vm", dir, dir, true)
	// The no-cdrom kickstart branch keys on System.OS — a real
	// ultramarine profile carries it from the catalog.
	r.p.System.OS = "ultramarine"
	t.Cleanup(func() {
		if r.seedSrv != nil {
			r.seedSrv.Close()
		}
	})
	srcDir := filepath.Join(dir, "isoroot")
	if err := os.MkdirAll(filepath.Join(srcDir, "boot"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"vmlinuz":       "kernel",
		"initramfs.img": "initrd",
	} {
		if err := os.WriteFile(filepath.Join(srcDir, "boot", name),
			[]byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	iso := filepath.Join(dir, "ultra.iso")
	if out, err := exec.Command(geniso, "-o", iso, "-V", "ULT-40",
		"-r", "-J", "-quiet", srcDir).CombinedOutput(); err != nil {
		t.Fatalf("genisoimage: %v\n%s", err, out)
	}
	if err := confSet(r.confPath, map[string]string{"iso": iso}); err != nil {
		t.Fatal(err)
	}
	if err := u.prepare(r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(r.confPath)
	s := string(b)
	for _, want := range []string{
		`kernel="`, `initrd="`,
		`boot_args="root=live:CDLABEL=ULT-40 rd.live.image console=ttyS0"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("conf missing %s:\n%s", want, s)
		}
	}
	// The answer file is rendered and the seed ISO edit is dropped —
	// the live image needs no cidata, only the served ks.cfg.
	if strings.Contains(s, "seed=") {
		t.Fatalf("seed= must be removed for live-anaconda:\n%s", s)
	}
	ks, err := os.ReadFile(filepath.Join(dir, "ks.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	// SSH keys ride %post authorized_keys, not the sshkey directive
	// (old pykickstart trees crash on it — see answerfiles_rpm.go).
	for _, want := range []string{"rootpw --lock", "authorized_keys", "poweroff"} {
		if !strings.Contains(string(ks), want) {
			t.Fatalf("ks.cfg missing %s:\n%s", want, ks)
		}
	}
	// ultramarine is a netinst-class OS → no cdrom source line.
	if strings.Contains(string(ks), "\ncdrom\n") {
		t.Fatal("ultramarine ks must not source packages from cdrom")
	}
	// install.sh is rendered after the seed server binds so it can
	// embed the dynamic port — driveInstall curls it back over
	// 10.0.2.2 and the guest powers off itself on __UM_INSTALL_DONE__.
	inst, err := os.ReadFile(filepath.Join(dir, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("PORT=%d", r.artPort),
		"anaconda -T -C",
		"rpm --root",
		"__UM_INSTALL_D''ONE__",
		// Fedora-live hybrids with a loop-mounted LiveOS/rootfs.img
		// (risios) take the clone path: dd the image, static grub.cfg,
		// offline wants-symlinks instead of systemctl enable (which
		// would write into the live overlay via the bind-mounted /run).
		"rootfs.img",
		"__UM_MODE__",
		"linkunit sshd.service",
		"linkunit serial-getty@ttyS0.service",
	} {
		if !strings.Contains(string(inst), want) {
			t.Fatalf("install.sh missing %s", want)
		}
	}
}

// prepareSeedBoot's alts fallback: layouts are tried in order —
// primary first, then each alt until extractBootfiles succeeds. The
// synthetic spec uses 8.3-safe names because diskfs fixtures cannot
// represent stems >8 chars (a real live-anaconda ISO's initramfs.img
// needs Rock Ridge — the genisoimage-gated TestUltramarineLivePrepare
// covers the real provider path).
func TestPrepareSeedBootAltLayouts(t *testing.T) {
	mkRun := func(t *testing.T, files map[string]string) *runCtx {
		r, dir := testRunCtx(t)
		r.artDir = dir
		r.e = newEmitter("r", "vm", dir, dir, true)
		t.Cleanup(func() {
			if r.seedSrv != nil {
				r.seedSrv.Close()
			}
		})
		mapped := map[string]string{}
		for inIso, body := range files {
			src := filepath.Join(dir, "src"+strings.ReplaceAll(inIso, "/", "_"))
			if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			mapped[inIso] = src
		}
		iso := filepath.Join(dir, "dvd.iso")
		if err := writeFilesISO(iso, "DVD", mapped); err != nil {
			t.Fatal(err)
		}
		if err := confSet(r.confPath, map[string]string{"iso": iso}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	spec := seedBootSpec{
		noISO:   "test iso?",
		isoDir:  "images/pxeboot",
		kernel:  "vmlinuz",
		initrd:  "initrd.img",
		alts:    []seedBootLayout{{isoDir: "boot", kernel: "vmlinuz", initrd: "initrd.img"}},
		bootErr: "test boot files",
		answer:  "answer.txt",
		label:   "test",
		render:  func(p *Profile, hash string, keys []string) string { return "ANSWER" },
		bootArgs: func(url string) string {
			return "url=" + url
		},
	}

	// Alt-only ISO: images/pxeboot absent → boot/ layout wins.
	r := mkRun(t, map[string]string{
		"/boot/vmlinuz":    "ak",
		"/boot/initrd.img": "ai",
	})
	if err := prepareSeedBoot(r, spec); err != nil {
		t.Fatalf("alt layout: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(r.vmDir, "initrd.img"))
	if string(b) != "ai" {
		t.Fatalf("alt initrd content %q", b)
	}
	cb, _ := os.ReadFile(r.confPath)
	if !strings.Contains(string(cb), "url=http://10.0.2.2:") {
		t.Fatalf("boot_args lacks answer url:\n%s", cb)
	}
	if _, err := os.Stat(filepath.Join(r.artDir, "answer.txt")); err != nil {
		t.Fatal("answer file not rendered")
	}

	// Both layouts present → primary images/pxeboot wins; alts are
	// fallback only, never an override.
	r2 := mkRun(t, map[string]string{
		"/images/pxeboot/vmlinuz":    "pk",
		"/images/pxeboot/initrd.img": "pi",
		"/boot/vmlinuz":              "ak",
		"/boot/initrd.img":           "ai",
	})
	if err := prepareSeedBoot(r2, spec); err != nil {
		t.Fatalf("primary layout: %v", err)
	}
	b2, _ := os.ReadFile(filepath.Join(r2.vmDir, "initrd.img"))
	if string(b2) != "pi" {
		t.Fatalf("primary initrd content %q — alt shadowed it", b2)
	}

	// Neither layout → the spec's bootErr surfaces, not a raw extract error.
	r3 := mkRun(t, map[string]string{"/other/vmlinuz": "x"})
	if err := prepareSeedBoot(r3, spec); err == nil ||
		!strings.Contains(err.Error(), "test boot files") {
		t.Fatalf("missing layouts: %v", err)
	}
}

// hardenedBSDShell.prepare: only the conf's iso= key matters (the ISO
// stays attached as boot media AND /usr/freebsd-dist source); the
// rendered install.sh and the headless conf edits are the contract.
func TestHardenedBSDShellPrepare(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("r", "vm", dir, dir, true)
	t.Cleanup(func() {
		if r.seedSrv != nil {
			r.seedSrv.Close()
		}
	})
	if err := confSet(r.confPath, map[string]string{"iso": "/x/hbsd.iso"}); err != nil {
		t.Fatal(err)
	}
	h := &hardenedBSDShell{}
	if err := h.prepare(r); err != nil {
		t.Fatal(err)
	}
	sh, err := os.ReadFile(filepath.Join(dir, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(sh)
	for _, want := range []string{
		"__HBSD_INSTALL_DONE__", "__HBSD_INSTALL_FAIL__",
		"gpart", "freebsd-dist", "authorized_keys", "sshd_enable",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("install.sh missing %s", want)
		}
	}
	// The run key + profile keys must be baked into authorized_keys.
	if !strings.Contains(s, strings.TrimSpace(r.kp.pub)) {
		t.Fatal("install.sh lacks the run public key")
	}
	b, _ := os.ReadFile(r.confPath)
	cs := string(b)
	if strings.Contains(cs, "seed=") {
		t.Fatalf("seed= must be removed — install.sh is fetched, not cidata:\n%s", cs)
	}
	if !strings.Contains(cs, `iso="`) {
		t.Fatalf("iso must stay for first boot:\n%s", cs)
	}
	if h.sshUser(r.p) != "root" {
		t.Fatal("hardenedbsd shell installs as root — no sudo exists")
	}
	// missing iso key → descriptive error.
	r2, _ := testRunCtx(t)
	if err := h.prepare(r2); err == nil || !strings.Contains(err.Error(), "iso=") {
		t.Fatalf("no-iso %v", err)
	}
}

// pickAlpineFlavor must discover the kernel suffix the image ships —
// alpine-virt carries vmlinuz-virt (the e2e failure that motivated
// this), standard/extended carry vmlinuz-lts. Feeds the exact names
// the ISO reader returns; diskfs test images cannot represent the
// '-' filenames (8.3 base name truncates them to VMLINUZ_).

// --- providers' prepare (real conf + seed ISO) ------------------------------

func TestNoCloudPrepare(t *testing.T) {
	r, dir := testRunCtx(t)
	n := &noCloudImage{}
	if err := n.prepare(r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(r.confPath)
	s := string(b)
	for _, want := range []string{
		`display="vnc"`, `vnc_listen="127.0.0.1:`, `seed="`, `port_forwards="2222:22"`, `ram="4G"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("conf missing %s:\n%s", want, s)
		}
	}
	ud, _ := os.ReadFile(filepath.Join(dir, "user-data"))
	for _, want := range []string{"#cloud-config", "hostname: h1", "name: u1",
		"ssh_authorized_keys", "passwd:",
		// portability: no /bin/bash (Alpine lacks it), sudo installed
		// via cloud-init so provision never races its absence —
		// qemu-guest-agent rides along for clean host shutdown.
		"shell: /bin/sh", "packages: [sudo, qemu-guest-agent]"} {
		if !strings.Contains(string(ud), want) {
			t.Fatalf("user-data missing %s:\n%s", want, ud)
		}
	}
	md, _ := os.ReadFile(filepath.Join(dir, "meta-data"))
	if !strings.Contains(string(md), `"instance-id":"run-1"`) {
		t.Fatalf("meta-data %s", md)
	}
	if st, _ := os.Stat(filepath.Join(dir, "seed.iso")); st == nil {
		t.Fatal("seed.iso missing")
	}
	// locale fields render when set.
	r2, dir2 := testRunCtx(t)
	r2.p.Locale.Timezone = "UTC"
	r2.p.Locale.Lang = "en_US.UTF-8"
	r2.p.Identity.AllowPwAuth = true
	if err := n.prepare(r2); err != nil {
		t.Fatal(err)
	}
	ud2, _ := os.ReadFile(filepath.Join(dir2, "user-data"))
	if !strings.Contains(string(ud2), "timezone: UTC") ||
		!strings.Contains(string(ud2), "ssh_pwauth: true") {
		t.Fatalf("locale/pwauth:\n%s", ud2)
	}
}

func TestUbuntuPrepare(t *testing.T) {
	r, dir := testRunCtx(t)
	// casper ISO fixture so extractBootfiles succeeds.
	iso := NewTestISO(t, map[string]string{
		"/casper/vmlinuz": "k", "/casper/initrd": "i"})
	confSet(r.confPath, map[string]string{"iso": iso})
	u := &ubuntuAutoinstall{}
	if err := u.prepare(r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(r.confPath)
	s := string(b)
	for _, want := range []string{`kernel="`, `initrd="`, `boot_args="autoinstall`, `seed="`} {
		if !strings.Contains(s, want) {
			t.Fatalf("conf missing %s:\n%s", want, s)
		}
	}
	ud, _ := os.ReadFile(filepath.Join(dir, "user-data"))
	for _, want := range []string{"autoinstall:", "shutdown: poweroff",
		"username: u1", "install-server: true", "authorized-keys"} {
		if !strings.Contains(string(ud), want) {
			t.Fatalf("user-data missing %s:\n%s", want, ud)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "vmlinuz")); err != nil {
		t.Fatal("kernel not extracted")
	}
	// missing iso key → descriptive error.
	r2, _ := testRunCtx(t)
	if err := u.prepare(r2); err == nil || !strings.Contains(err.Error(), "iso=") {
		t.Fatalf("no-iso %v", err)
	}
	// locale + pwauth branches.
	r3, dir3 := testRunCtx(t)
	confSet(r3.confPath, map[string]string{"iso": iso})
	r3.p.Locale.Lang = "es_ES.UTF-8"
	r3.p.Locale.Keyboard = "es"
	r3.p.Locale.Timezone = "Europe/Madrid"
	r3.p.Identity.Password = "pw"
	if err := u.prepare(r3); err != nil {
		t.Fatal(err)
	}
	ud3, _ := os.ReadFile(filepath.Join(dir3, "user-data"))
	for _, want := range []string{"locale: es_ES.UTF-8", "layout: es",
		"timezone: Europe/Madrid", "allow-pw: true"} {
		if !strings.Contains(string(ud3), want) {
			t.Fatalf("user-data missing %s:\n%s", want, ud3)
		}
	}
}

// The apkovl's /etc overlay lands on the installed system — lbu
// commits it to the boot media and setup-disk copies the live etc —
// so auto-provision.start would re-run on the first real boot: a
// fast setup-alpine failure followed by the script's trailing
// poweroff kills the guest seconds after sshd comes up (observed
// live: SSH answer → RST + QEMU exit ~4 s later). The post-install
// section must remove its own hook, the answers file, the local
// runlevel link and any *.apkovl* copy on the target's boot media.
func TestAlpineAutoStartSelfCleanup(t *testing.T) {
	for _, want := range []string{
		"/mnt/tgt/etc/local.d/auto-provision.start",
		"/mnt/tgt/etc/answers",
		"/mnt/tgt/etc/runlevels/default/local",
		"*.apkovl*",
	} {
		if !strings.Contains(alpineAutoStart, want) {
			t.Fatalf("auto-provision.start must scrub %s from the target:\n%s",
				want, alpineAutoStart)
		}
	}
}
