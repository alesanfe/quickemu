// provider_serial_liveclone_test.go — offline contract tests for the
// generic live-ISO clone provider: the rendered install script must
// be syntactically valid POSIX sh, carry every hard FAIL marker and
// the completion marker, and inferProvider must route every mapped
// live family to it while leaving the documented non-Linux gaps on
// visual.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestLiveCloneScriptParses runs the rendered install script through
// `sh -n` — a syntax slip inside a heredoc only surfaces at guest
// runtime otherwise.
func TestLiveCloneScriptParses(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "u1"
	p.Identity.Hostname = "h1"
	p.Identity.Password = "pw"
	script := renderLiveCloneInstall(p, "$6$x$deadbeef",
		[]string{"ssh-ed25519 AAAATEST run"}, "archiso", "http://10.0.2.2:8000/install.sh")
	f := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(f, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}
}

// TestLiveCloneScriptInvariants pins the failure markers the serial
// driver keys on plus the sections a clone cannot skip — an install
// that silently misses one reads as success when it must fail.
func TestLiveCloneScriptInvariants(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "u1"
	p.Identity.Hostname = "h1"
	script := renderLiveCloneInstall(p, "$6$x$deadbeef",
		[]string{"ssh-ed25519 AAAATEST run"}, "archiso", "http://10.0.2.2:8000/install.sh")
	for _, want := range []string{
		"__LIVECLONE_DONE__",
		"nosquashfs", "sqmount", "nopart", "cp",
		"nosshd", "sshdlink", "nogrub", "grubinstall", "nogrubcfg",
		"noinitramfs",
		"filesystem.squashfs", "squashfs.img", "rootfs.img",
		"airootfs.sfs", "linuxfs", ".xzm",
		"mkfs.ext4", "grub-install --target=i386-pc",
		"authorized_keys", "serial-getty@ttyS0", "console=ttyS0",
		"update-initramfs", "dracut", "mkinitcpio",
		"qemu-guest-agent",
		// D24/D25 de-live scrub: live-config re-runs on installed
		// boots, live-named mkinitcpio presets and dracut live
		// modules would poison the regenerated initramfs.
		"live-config.service", "live/config.d", "rc.local",
		"mkinitcpio.d", "dracut.conf.d", "livenet",
		"demo guest slax porteus",
		// fedora-43: GRUB_ENABLE_BLSCFG=true makes grub2-mkconfig emit
		// a cfg whose only entry is the UEFI firmware menu — the real
		// entries are BLS snippets the flat clone doesn't carry. Force
		// inline entries, and let the static synthesis fire whenever
		// entries are missing (not only when no cfg exists at all),
		// in both the pre-regen and post-regen passes.
		"GRUB_ENABLE_BLSCFG=false",
		"HASENT",
		"static grub.cfg synthesized",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("install script missing %q", want)
		}
	}
	// The post-regen re-synthesis must exist: the generator re-run can
	// clobber the pre-regen static entries with another entry-less cfg.
	if strings.Count(script, "menuentry 'linux-$V' {") < 2 {
		t.Fatal("static-entry synthesis must guard both grub passes")
	}
}

// TestLiveCloneInitramfsGate pins the D24/D25 strictness: live-bound
// families must regenerate the initramfs or fail loudly — a cloned
// live ramdisk still expects the medium and would only surface as a
// wait-ssh timeout. Modular guests keep their own initrfs by design.
func TestLiveCloneInitramfsGate(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "u1"
	p.Identity.Hostname = "h1"
	arch := renderLiveCloneInstall(p, "$6$x$deadbeef",
		[]string{"k"}, "archiso", "http://10.0.2.2:8000/install.sh")
	if !strings.Contains(arch, `"archiso" = modular`) ||
		!strings.Contains(arch, "noinitramfs") {
		t.Fatal("archiso script must gate initramfs regen on non-modular")
	}
	mod := renderLiveCloneInstall(p, "$6$x$deadbeef",
		[]string{"k"}, "modular", "http://10.0.2.2:8000/install.sh")
	if !strings.Contains(mod, `"modular" = modular`) {
		t.Fatal("modular script lost its initrfs exemption")
	}
}

// TestLiveCloneBootSpec pins the per-family kernel args — the whole
// family-detection point is picking an entry mode whose live
// framework actually assembles the rootfs.
func TestLiveCloneBootSpec(t *testing.T) {
	if s := liveBootSpec("archiso", false, "", "h", "arch"); !s.merged ||
		!strings.Contains(s.args, "archisodevice") {
		t.Fatalf("archiso spec %+v", s)
	}
	if s := liveBootSpec("archiso", true, "", "h", "arch"); !s.merged ||
		!strings.Contains(s.args, "misobasedir=manjaro") {
		t.Fatalf("miso spec %+v", s)
	}
	// Garuda's miso fork: detected basedir + the vendor's own
	// root=miso:LABEL= line (KERNELS.CFG) — not misodevice.
	if s := liveBootSpec("archiso", true, "GARUDA_XFCE_TEMERAIRE", "h", "garuda"); !s.merged ||
		!strings.Contains(s.args, "misobasedir=garuda") ||
		!strings.Contains(s.args, "root=miso:LABEL=GARUDA_XFCE_TEMERAIRE") {
		t.Fatalf("garuda miso spec %+v", s)
	}
	// Respin basedirs must reach the cmdline or the initramfs looks
	// for /arch/ and strands us in a shell.
	if s := liveBootSpec("archiso", false, "", "h", "sysresccd"); !strings.Contains(s.args, "archisobasedir=sysresccd") {
		t.Fatalf("custom basedir spec %+v", s)
	}
	if s := liveBootSpec("debianlive", false, "", "h", ""); s.merged ||
		!strings.Contains(s.args, "boot=live") ||
		!strings.Contains(s.args, "init=/bin/sh") {
		t.Fatalf("debian-live spec %+v", s)
	}
	if s := liveBootSpec("casper", false, "", "h", ""); s.merged ||
		!strings.Contains(s.args, "boot=casper") {
		t.Fatalf("casper spec %+v", s)
	}
	if s := liveBootSpec("modular", false, "", "h", ""); !s.merged ||
		strings.Contains(s.args, "init=/bin/sh") {
		t.Fatalf("modular spec must boot merged, got %+v", s)
	}
	if s := liveBootSpec("generic", false, "LIVE", "h", ""); s.merged ||
		!strings.Contains(s.args, "root=live:CDLABEL=LIVE") ||
		!strings.Contains(s.args, "rd.retry") {
		t.Fatalf("dracut spec %+v", s)
	}
}

// TestLiveCloneInference pins the static map for every family class
// and keeps the honest non-Linux gaps on visual.
func TestLiveCloneInference(t *testing.T) {
	clone := []string{
		"manjaro", "garuda", "cachyos", "archman", "antergos", "biglinux",
		"eznixos", "nemesis", "nyarch", "hefftorlinux", "justbrowsing",
		"deepin", "openkylin", "pardus", "pureos", "siduction", "solydxk",
		"sparkylinux", "spirallinux", "syslinuxos", "emmabuntus", "lliurex",
		"loc-os", "lmde", "minios", "q4os", "predator-os", "peppermint",
		"peppermintos", "lernstick", "grml", "finnix", "robolinux",
		"nobara", "openmandriva", "rosa", "rosalinux", "pclinuxos", "fuduntu",
		"geckolinux", "kamarada", "regataos", "vicibox",
		"antix", "mxlinux", "slackel", "slax", "porteus", "adelie",
		"chimeralinux", "mocaccinoos", "pentoo", "altlinux", "pisilinux",
		"clearndr", "armbian", "gnulinex", "guadalinex",
		"hannahmontana", "kurumin", "molinux", "minino", "nova", "cuerdos",
		// probe-verified additions (remote ISO9660 layout check)
		"endeavouros", "archbang", "archcraft", "archstrike",
		"crystal-linux", "nwg-shell", "ctlos", "blackarch", "instantos",
		"bunsenlabs", "crunchbang++", "gparted-live", "xebian", "matriux",
		"blankon", "dynebolic", "septor", "metamorphose", "feren-os",
		// second batch — flavored archiso pairs + custom basedirs
		"omarchy", "ultimate-edition", "athenaos", "rebornos",
		"systemrescue", "raspberrypios-desktop", "neptune", "vanillaos",
		"amogos",
	}
	for _, osName := range clone {
		var p Profile
		p.System.OS = osName
		if got := inferProvider(&p); got != "live-clone" {
			t.Fatalf("%s → %q, want live-clone", osName, got)
		}
	}
	casper := []string{"popos", "rhino-linux", "rescuezilla", "galliumos",
		"gecos", "pinguy", "caelinux", "caine",
		// probe-verified additions (remote ISO9660 layout check)
		"wubuntu", "rebeccablackos", "vitalinux", "linkat", "primtux",
		"blackbuntu", "osgeolive", "boot-repair", "openartist", "apodio",
		"drweb", "nodezero"}
	for _, osName := range casper {
		var p Profile
		p.System.OS = osName
		if got := inferProvider(&p); got != "casper-clone" {
			t.Fatalf("%s → %q, want casper-clone", osName, got)
		}
	}
	// Documented honest gaps — no POSIX userspace for the pipeline's
	// SSH contract, or the medium is not an installable rootfs.
	visual := []string{"android", "lineageos", "remixos", "reactos",
		"haiku", "kolibrios", "redoxos", "openindiana", "ghostbsd",
		"furybsd", "supergrub2", "tails", "tinycore", "t2sde",
		"endless", "daphile"}
	for _, osName := range visual {
		var p Profile
		p.System.OS = osName
		if got := inferProvider(&p); got != "visual" {
			t.Fatalf("%s → %q, want visual (documented gap)", osName, got)
		}
	}
}

// TestLiveCloneGated pins the edition-aware routes: installer
// editions keep their native answer-file provider, live editions
// clone — the same rule the old comments already stated.
func TestLiveCloneGated(t *testing.T) {
	cases := []struct{ os, rel, ed, want string }{
		{"debian", "", "netinst", "debian-preseed"},
		{"debian", "", "gnome", "live-clone"},
		{"devuan", "", "netinst", "debian-preseed"},
		{"devuan", "", "", "live-clone"},
		{"trisquel", "", "netinst", "debian-preseed"},
		{"trisquel", "", "mate", "live-clone"},
		{"fedora", "", "Server", "anaconda-kickstart"},
		{"fedora", "", "Workstation", "live-clone"},
		{"fedora", "", "KDE", "live-clone"},
		// Atomic spins are ostree — a cloned rootfs cannot boot the
		// rpm-ostree chain; visual stays the honest answer there.
		{"fedora", "", "Silverblue", "visual"},
		{"fedora", "", "Kinoite", "visual"},
		{"mageia", "", "DVD", "mageia-autoinst"},
		{"mageia", "", "Plasma", "live-clone"},
		{"gentoo", "", "livegui", "live-clone"},
		{"gentoo", "", "minimal", "gentoo-stage3"},
		{"voyager", "", "lts", "casper-clone"},
		{"voyager", "", "debian", "live-clone"},
		{"altlinux", "", "server", "visual"},
		{"altlinux", "", "workstation", "live-clone"},
		{"rosa", "", "server", "live-clone"},
		{"rosa", "", "plasma5", "live-clone"},
	}
	for _, c := range cases {
		var p Profile
		p.System.OS, p.System.Release, p.System.Edition = c.os, c.rel, c.ed
		if got := inferProvider(&p); got != c.want {
			t.Fatalf("%s/%s/%s → %q, want %q", c.os, c.rel, c.ed, got, c.want)
		}
	}
}

// TestLiveCloneRegistered: providerCtors must resolve the token —
// the prepare-matrix test then covers prepare() itself.
func TestLiveCloneRegistered(t *testing.T) {
	ctor, ok := providerCtors["live-clone"]
	if !ok {
		t.Fatal("live-clone not in providerCtors")
	}
	prov := ctor()
	if prov.id() != "live-clone" || !prov.needsSecondBoot() || prov.interactive() {
		t.Fatalf("bad contract: id=%s secondBoot=%v interactive=%v",
			prov.id(), prov.needsSecondBoot(), prov.interactive())
	}
	var pf Profile
	pf.Identity.Username = "qp"
	if got := prov.sshUser(&pf); got != "qp" {
		t.Fatalf("sshUser → %q", got)
	}
}

// TestLiveCloneSlackwareLive pins the slackware-live path
// (slackel/slax/wifislax/porteus): sysvinit lives have no serial
// getty, so the spec drops to rdinit=/bin/sh, the script assembles
// the .slm/.sb/.xzm module union, re-enters via chroot when the
// initramfs lacks disk tools, skips borrowing the live union-mount
// initrd, and disables host firewalls that would blackhole :22.
func TestLiveCloneSlackwareLive(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "u1"
	p.System.OS = "slackel"
	script := renderLiveCloneInstall(p, "$6$x$deadbeef",
		[]string{"k"}, "modular", "http://10.0.2.2:8000/install.sh")
	for _, want := range []string{
		`OSNAME="slackel"`,
		"command -v sfdisk", "chroot \"$SRC\" /bin/sh",
		"qp-install.sh", "mount --bind /mnt/iso",
		"slackel|slax|wifislax|porteus",
		"mkinitrd -c -k",
		"firewalld", "shorewall", "netfilter-persistent",
		".slm",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("slackware-live script missing %q", want)
		}
	}
	if strings.Contains(script, "OSNAME_HERE") || strings.Contains(script, "SEEDURL_HERE") {
		t.Fatal("placeholders leaked into rendered script")
	}
}

// TestLiveCloneDeepinCrimsonSeed pins the deepin apt-repo seeding
// contract: deepin 25's live ships /etc/apt/sources.list EMPTY, so
// the in-chroot script must seed the beige/crimson repo (the only
// deepin index carrying openssh-server) before the pm dance — but
// the seed guard must key on the beige repo PATH, never the bare
// host. Forensics on the 25.2.0 cloned disk showed two narrow
// fragments that each defeated a looser guard in turn:
// appstore.list carries a uniontech 'crimson' suite line, and
// driver.list (written by dde-printer) carries a
// community-packages.deepin.com/driver-25/ printer index — neither
// has openssh-server, yet both contain the host/suite strings a
// sloppy grep keys on. Two consecutive validation runs died at
// nosshd with the seed never written because of those lookalikes.
func TestLiveCloneDeepinCrimsonSeed(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "u1"
	p.System.OS = "deepin"
	script := renderLiveCloneInstall(p, "$6$x$deadbeef",
		[]string{"k"}, "modular", "http://10.0.2.2:8000/install.sh")
	for _, want := range []string{
		"grep -rsq 'community-packages.deepin.com/beige'",
		"deb https://community-packages.deepin.com/beige/ crimson main commercial community",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("deepin script missing %q", want)
		}
	}
	// The regression shape: a bare-host guard matches the live's
	// driver-25 printer repo and the seed never lands — pin it away.
	if strings.Contains(script, "grep -rsq 'community-packages.deepin.com'") {
		t.Fatal("bare-host crimson guard is back — driver.list false-positives it")
	}

	// Non-deepin live payloads keep their own repos untouched.
	p2 := &Profile{}
	p2.Identity.Username = "u1"
	p2.System.OS = "archiso"
	other := renderLiveCloneInstall(p2, "$6$x$deadbeef",
		[]string{"k"}, "modular", "http://10.0.2.2:8000/install.sh")
	if strings.Contains(other, "community-packages.deepin.com") {
		t.Fatal("crimson seed leaked into a non-deepin script")
	}
}

// TestLiveCloneStaticGrubFallback pins the immutable-family grub
// contract: deepin 25 replaces 10_linux with 15_immutable, whose
// deepin-immutable-grub-generate only writes entries for /ostree/deploy
// deployments — the flat clone carries /ostree/repo but no deployment,
// so grub-mkconfig dies with "no deploy dirs found" and the install
// failed nogrubcfg even though the clone boots fine flat (probe-verified:
// direct kernel boot of the cloned disk reaches sshd end-to-end). The
// fallback must synthesize static entries keyed on the deterministic
// filesystem label, gated on the cfg being absent so working generation
// is never overwritten.
func TestLiveCloneStaticGrubFallback(t *testing.T) {
	p := &Profile{}
	p.Identity.Username = "u1"
	p.System.OS = "deepin"
	script := renderLiveCloneInstall(p, "$6$x$deadbeef",
		[]string{"k"}, "modular", "http://10.0.2.2:8000/install.sh")
	for _, want := range []string{
		// The trigger widened from "no cfg at all" to "no cfg carries a
		// linux entry" — fedora's blscfg-only output is structurally
		// present yet boots nothing (fedora-43 nogrubentry).
		"HASENT=",
		"if [ -z \"$HASENT\" ]; then",
		"menuentry 'linux-$V' {",
		"root=LABEL=livecloneroot rw console=ttyS0",
		`echo "  initrd $INIR"`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("static grub fallback missing %q", want)
		}
	}
	// The fallback is inside the chroot heredoc and keyed to kernel
	// pairs — pin the pairing loop so an empty /boot never emits
	// entries for a missing initrd.
	if !strings.Contains(script, `[ -n "$INIR" ] || continue`) {
		t.Fatal("initrd pairing guard gone — entries could reference absent ramdisks")
	}
}
