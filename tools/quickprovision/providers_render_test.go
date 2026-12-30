// providers_render_test.go — offline tests of the mainstream-OS
// providers: autounattend/preseed/desktop-autoinstall rendering,
// provider selection per catalog OS, completion modes, interactive
// step trimming and the serial-marker wait.
package main

import (
	"encoding/json"
	xmlenc "encoding/xml"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// --- inference + metadata ----------------------------------------------
func TestRenderAutounattend(t *testing.T) {
	var p Profile
	p.System.OS, p.System.Release = "windows-server", "2022"
	p.Identity.Hostname = "srv&x" // '&' is not NetBIOS-valid — stripped by winNetBIOSName before escaping
	p.Identity.Username = "dev"
	p.Identity.Password = ""
	p.Locale.Lang = "es_ES.UTF-8"
	doc := renderAutounattend(&p, "ssh-ed25519 AAAA key")
	// The DriverPaths block emits one entry per optical-drive letter
	// (D:–H:) — 50 PathAndCredentials must still parse as XML.
	dec := xmlenc.NewDecoder(strings.NewReader(doc))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("autounattend is not well-formed XML: %v", err)
		}
	}
	for _, want := range []string{
		"<ComputerName>srvx</ComputerName>",
		"<Name>dev</Name>",
		"Quickemu#2026", // default compliant password
		"E:\\viostor\\2k22\\amd64",
		"es-ES",
		"WX4NM-KYWYW-QJJR4-XV3QB-6VM33", // Server 2022 GVLK
		"BypassTPMCheck",
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("autounattend missing %q", want)
		}
	}
	// The provisioning chain lives in provision-chain.ps1 on the ISO —
	// the inline transports failed three independent ways on real media
	// — so the xml now carries only the qemu-ga install, the script
	// invocation, and the safety poweroff. The chain script's own
	// content is pinned in TestWinProvisionChainScriptContent.
	scripts := commandLines(t, doc)
	joined := strings.Join(scripts, "\n")
	for _, want := range []string{
		"guest-agent\\qemu-ga-x86_64.msi",
		"provision-chain.ps1",
		"shutdown /s /t 5",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("FirstLogonCommands missing %q", want)
		}
	}
	// The chain invocation must reference the script on an optical
	// drive — a hardcoded letter broke when the media mix shifted.
	if !strings.Contains(joined, "$s=$d+':\\provision-chain.ps1'") {
		t.Fatalf("chain invocation lost drive discovery:\n%s", joined)
	}
	// No inline mega-commands may come back — the OpenSSH download,
	// the keys write and the loop logic all belong to the .ps1.
	for _, banned := range []string{
		"OpenSSH-Win64", "administrators_authorized_keys",
		"Test-NetConnection github.com",
	} {
		if strings.Contains(joined, banned) {
			t.Fatalf("inline chain content is back in the xml — belongs to the ps1: %q", banned)
		}
	}
	// driver dir per release
	var w Profile
	w.System.OS, w.System.Release = "windows", "10"
	if !strings.Contains(renderAutounattend(&w, "k"), `w10\amd64`) {
		t.Fatal("win10 driver dir")
	}
}

func TestRenderAutounattendEvalDropsKeys(t *testing.T) {
	var p Profile
	p.System.OS, p.System.Release = "windows", "10"
	p.System.WindowsEval = true
	p.Identity.Hostname, p.Identity.Username = "win10-eval", "dev"
	doc := renderAutounattend(&p, "ssh-ed25519 AAAA key")
	if strings.Contains(doc, "<ProductKey>") {
		t.Fatalf("eval unattend must omit every ProductKey element")
	}
	dec := xmlenc.NewDecoder(strings.NewReader(doc))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("eval autounattend is not well-formed XML: %v", err)
		}
	}
	// Non-eval keeps both keys — guards the conditional itself.
	p.System.WindowsEval = false
	if doc := renderAutounattend(&p, "k"); !strings.Contains(doc, "<ProductKey>") {
		t.Fatal("non-eval unattend lost its ProductKey elements")
	}
}

func TestWinHelpers(t *testing.T) {
	if winDriverDir("windows", "11") != "w11" ||
		winDriverDir("windows-server", "2019") != "2k19" {
		t.Fatal("driver dir")
	}
	if debianSuite("12.15.0") != "bookworm" || debianSuite("13.7.0") != "trixie" ||
		debianSuite("x") != "stable" {
		t.Fatal("debian suite")
	}
	if c, _ := winCulture("fr_FR.UTF-8"); c != "fr-FR" {
		t.Fatal("culture")
	}
	if c, _ := winCulture("xx"); c != "en-US" {
		t.Fatal("culture fallback")
	}
	if xmlEscape(`a<b"&`) != `a&lt;b&quot;&amp;` {
		t.Fatal("xmlEscape")
	}
}

func TestWinNetBIOSName(t *testing.T) {
	for in, want := range map[string]string{
		"windows":                       "windows",         // short names pass through
		"windows-server":                "windows-server",  // 14 chars — the case that already worked
		"windows-server-2019":           "windows-se-2019", // 19 chars: digit-preserving truncation
		"windows-server-2025":           "windows-se-2025",
		"windows-server-2016":           "windows-se-2016",
		"myhost.example.com":            "myhostexampleco", // dots stripped → 16 chars → truncated to 15
		"srv&x":                         "srvx",            // invalid chars stripped
		"-lead-trail-":                  "lead-trail",      // edge hyphens trimmed
		"":                              "quickemu-vm",     // empty falls back
		"123456":                        "quickemu-vm",     // all-digits invalid per DnsValidateName
		"averylonghostnamewithnodigits": "averylonghostna", // plain 15-char truncation
	} {
		if got := winNetBIOSName(in); got != want {
			t.Fatalf("winNetBIOSName(%q) = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"windows-server-2019", "averylonghostnamewithnodigits", "x"} {
		if n := winNetBIOSName(in); len(n) > 15 {
			t.Fatalf("winNetBIOSName(%q) = %q exceeds 15 bytes", in, n)
		}
	}
}

func TestRenderPreseed(t *testing.T) {
	var p Profile
	p.System.OS, p.System.Release = "debian", "12.15.0"
	p.Identity.Hostname = "deb1"
	p.Identity.Username = "dev"
	p.Locale.Timezone = "Europe/Madrid"
	cfg := renderPreseed(&p, "$6$salt$hash", []string{"ssh-ed25519 AAAA"})
	for _, want := range []string{
		"deb.debian.org", "/debian", "bookworm",
		"debian-installer/exit/poweroff boolean true",
		"dev ALL=(ALL) NOPASSWD:ALL",
		"ssh-ed25519 AAAA",
		"openssh-server sudo curl qemu-guest-agent",
		"Europe/Madrid",
		"passwd/user-password-crypted password $6$salt$hash",
		// d-i must be told the target disk + boot device or it stops
		// on interactive prompts even fully unattended (OMV e2e).
		"partman-auto/disk string /dev/vda",
		"grub-installer/bootdev string /dev/vda",
		"grub-installer/with_other_os boolean false",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("preseed missing %q", want)
		}
	}
	// prepare() stamps the guest device for non-default storage —
	// scsi/nvme disks must not get the virtio-blk default.
	p.System.DebianDiskDev = "/dev/nvme0n1"
	cfg = renderPreseed(&p, "$6$salt$hash", nil)
	if !strings.Contains(cfg, "partman-auto/disk string /dev/nvme0n1") ||
		!strings.Contains(cfg, "grub-installer/bootdev string /dev/nvme0n1") {
		t.Fatalf("non-virtio disk dev not propagated:\n%s", cfg)
	}
	p.System.DebianDiskDev = ""
	// kali variant: rolling mirror keys
	p.System.OS = "kali"
	cfg = renderPreseed(&p, "$6$x", nil)
	if !strings.Contains(cfg, "http.kali.org") ||
		!strings.Contains(cfg, "kali-rolling") {
		t.Fatalf("kali mirror keys:\n%s", cfg)
	}
	// devuan: releases are suite names; the merged mirror carries
	// them, and choose-init must be answered or d-i stops.
	p.System.OS, p.System.Release = "devuan", "daedalus"
	cfg = renderPreseed(&p, "$6$x", nil)
	if !strings.Contains(cfg, "deb.devuan.org") ||
		!strings.Contains(cfg, "/merged") ||
		!strings.Contains(cfg, "daedalus") {
		t.Fatalf("devuan mirror keys:\n%s", cfg)
	}
	if !strings.Contains(cfg, "choose-init") {
		t.Fatalf("devuan must preseed the init-system question:\n%s", cfg)
	}
	if !strings.Contains(cfg, "popularity-contest/participate boolean false") {
		t.Fatalf("preseed must answer the popcon question or d-i stops:\n%s", cfg)
	}
	if !strings.Contains(cfg, "grub-installer/force-efi-removable boolean true") {
		t.Fatalf("preseed must force the removable EFI path — efibootmgr entries alone leave OVMF with nothing to boot:\n%s", cfg)
	}
	// trisquel: numeric release → codename + trisquel mirror.
	p.System.OS, p.System.Release = "trisquel", "12.0"
	cfg = renderPreseed(&p, "$6$x", nil)
	if !strings.Contains(cfg, "archive.trisquel.info") ||
		!strings.Contains(cfg, "ecne") {
		t.Fatalf("trisquel mirror keys:\n%s", cfg)
	}
	// debian-edu: default answers for the edu metapackage question.
	p.System.OS, p.System.Release = "debian-edu", "latest"
	if cfg = renderPreseed(&p, "$6$x", nil); !strings.Contains(cfg,
		"debian-edu-install/profile") {
		t.Fatalf("debian-edu must preseed the profile question:\n%s", cfg)
	}
	// bosslinux 8.0: buster lives on archive.debian.org, and the d-i
	// build may default mirror/protocol to https which busybox wget
	// cannot speak — real KVM stalled at "Bad archive mirror".
	p.System.OS, p.System.Release = "bosslinux", "8.0"
	cfg = renderPreseed(&p, "$6$x", nil)
	for _, want := range []string{
		"archive.debian.org", "/debian", "buster",
		"d-i mirror/protocol select http",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("bosslinux preseed missing %q:\n%s", want, cfg)
		}
	}
	// canaima overrides protocol to https — the later line must win.
	p.System.OS, p.System.Release = "canaima", "kavanayen"
	cfg = renderPreseed(&p, "$6$x", nil)
	if strings.Index(cfg, "mirror/protocol select https") <
		strings.Index(cfg, "mirror/protocol select http\n") {
		t.Fatalf("canaima https override must come after the http default:\n%s", cfg)
	}
	// elastix's renamed netinst is Debian 10 buster (kernel
	// 4.19.0-18) — EOL suite must come from archive.debian.org or
	// d-i stalls at "Bad archive mirror" (real KVM).
	p.System.OS, p.System.Release = "elastix", "latest"
	cfg = renderPreseed(&p, "$6$x", nil)
	for _, want := range []string{
		"archive.debian.org", "buster",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("elastix preseed missing %q:\n%s", want, cfg)
		}
	}
	// freepbx 17 is SNGDEB Debian 12 — `stable` resolves to trixie
	// now and d-i rejects the version mismatch.
	p.System.OS, p.System.Release = "freepbx", "17"
	cfg = renderPreseed(&p, "$6$x", nil)
	if !strings.Contains(cfg, "bookworm") {
		t.Fatalf("freepbx preseed must pin bookworm:\n%s", cfg)
	}
}

func TestRenderUbuntuAutoinstallFocalWorkarounds(t *testing.T) {
	var p Profile
	p.System.OS, p.System.Release = "ubuntu-server", "20.04.6"
	p.Identity.Hostname = "focal1"
	p.Identity.Username = "dev"
	y := renderUbuntuAutoinstall(&p, "$6$salt$hash", "      - ssh-ed25519 K\n")
	for _, want := range []string{
		"  apt:\n    conf: |\n      Dpkg::Options {\n        \"--force-confdef\";\n        \"--force-confold\";\n      };\n    sources:\n      qp-focal-universe:\n        source: deb $MIRROR $RELEASE universe\n",
		"    - 'rm -f /target/etc/apt/apt.conf.d/94curtin-config /target/etc/apt/sources.list.d/qp-focal-universe.list'\n",
	} {
		if !strings.Contains(y, want) {
			t.Fatalf("focal autoinstall missing %q:\n%s", want, y)
		}
	}
	for _, unwanted := range []string{
		"99-qp-force-confold",
		"unattended-upgrades.real",
	} {
		if strings.Contains(y, unwanted) {
			t.Fatalf("focal autoinstall contains %q:\n%s", unwanted, y)
		}
	}

	p.System.Release = "24.04.2"
	y = renderUbuntuAutoinstall(&p, "$6$salt$hash", "      - ssh-ed25519 K\n")
	if strings.Contains(y, "qp-focal-universe") || strings.Contains(y, "force-confold") ||
		strings.Contains(y, "94curtin-config") {
		t.Fatalf("focal workarounds must stay focal-scoped:\n%s", y)
	}
}

func TestRenderDesktopAutoinstall(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "desk1"
	p.Identity.Username = "dev"
	y := renderDesktopAutoinstall(&p, "$6$salt$hash", "      - ssh-ed25519 K\n")
	for _, want := range []string{
		"autoinstall:",
		"interactive-sections: []",
		"hostname: desk1",
		"username: dev",
		"install-server: true",
		"ssh-ed25519 K",
		"name: direct",
	} {
		if !strings.Contains(y, want) {
			t.Fatalf("desktop autoinstall missing %q:\n%s", want, y)
		}
	}
	// no server-only keys the desktop schema would reject
	if strings.Contains(y, "late-commands") || strings.Contains(y, "shutdown:") {
		t.Fatal("desktop schema must not carry server-only keys")
	}
}

func TestRenderKickstart(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "rocky1"
	p.Identity.Username = "dev"
	p.Locale.Timezone = "Europe/Madrid"
	ks := renderKickstart(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"})
	for _, want := range []string{
		"poweroff",
		"user --name=dev --password=$6$salt$hash --iscrypted --groups=wheel",
		// SSH keys land via %post authorized_keys — the sshkey
		// directive re-declares the user per line and crashes old
		// pykickstart trees (nethserver F22).
		".ssh/authorized_keys",
		"ssh-ed25519 AAAA",
		"ssh-ed25519 BBBB",
		"services --enabled=sshd,qemu-guest-agent",
		"openssh-server",
		"Europe/Madrid --utc",
		"NOPASSWD:ALL",
		"cdrom",
	} {
		if !strings.Contains(ks, want) {
			t.Fatalf("kickstart missing %q:\n%s", want, ks)
		}
	}
	// Netinst editions carry no packages — the source command must be
	// omitted so anaconda uses the product's default mirror instead.
	// "minimal" is NOT here: minimal ISOs carry a small local repo
	// and get cdrom + mirror supplements instead.
	for _, ed := range []string{"boot", "netinst", "Everything",
		"netinstall"} {
		p.System.Edition = ed
		if strings.Contains(renderKickstart(&p, "$6$salt$hash", nil), "cdrom") {
			t.Fatalf("%s kickstart must not source packages from cdrom", ed)
		}
	}
	p.System.Edition = ""
}

// Profiles without an edition still ship netinst media — the ISO
// basename is the ground truth (springdale's catalog ISO hardcodes
// "netinst" in the URL; openeuler names its netinst media in the
// filename). DVD and minimal media keep cdrom — minimal ISOs carry
// a small local repo and get mirror repo supplements instead.
func TestRenderKickstartISOMedia(t *testing.T) {
	var p Profile
	p.Identity.Username = "dev"

	for _, iso := range []string{
		"Springdale Linux-9.2-x86_64-netinst.iso",
		"AlmaLinux-10-x86_64-netinstall.iso",
		"openEuler-22.03-LTS-SP4-netinst-x86_64.iso",
	} {
		ks := renderKickstartISO(&p, "$6$salt$hash", nil, iso)
		if strings.Contains(ks, "cdrom") {
			t.Fatalf("%s kickstart must not source packages from cdrom:\n%s",
				iso, ks)
		}
	}
	// Minimal media keeps cdrom (it has a local repo) — and for
	// products whose minimal repo misses AppStream packages, mirror
	// repo supplements are appended.
	p.System.OS = "rockylinux"
	ks := renderKickstartISO(&p, "$6$salt$hash", nil,
		"Rocky-10.1-x86_64-minimal.iso")
	if !strings.Contains(ks, "cdrom") {
		t.Fatalf("minimal kickstart lost the cdrom source:\n%s", ks)
	}
	for _, want := range []string{
		"repo --name=rockylinux-baseos --baseurl=https://dl.rockylinux.org/pub/rocky/10/BaseOS/x86_64/os/",
		"repo --name=rockylinux-appstream --baseurl=https://dl.rockylinux.org/pub/rocky/10/AppStream/x86_64/os/",
	} {
		if !strings.Contains(ks, want) {
			t.Fatalf("minimal kickstart missing %q:\n%s", want, ks)
		}
	}
	// TencentOS minimal: version "4.4" comes from the ISO name, not
	// the later build-date token.
	p.System.OS = "tencentos"
	ks = renderKickstartISO(&p, "$6$salt$hash", nil,
		"TencentOS-Server-4.4-20260625.4-x86_64-minimal.iso")
	if !strings.Contains(ks,
		"repo --name=tencentos-appstream --baseurl=https://mirrors.cloud.tencent.com/tencentos/4.4/AppStream/x86_64/os/") {
		t.Fatalf("tencentos minimal kickstart missing appstream repo:\n%s", ks)
	}
	// OS-name fallback for springdale even without basename hints —
	// its netinst ISO has no mirrorlist, but the compose os/ dir is
	// a real install tree (.treeinfo present) so url= is the source
	// the spoke accepts — bare repo= lines never satisfied it.
	p.System.OS = "springdale"
	ks = renderKickstartISO(&p, "$6$salt$hash", nil,
		"Springdale Linux-9.2-x86_64-netinst.iso")
	if strings.Contains(ks, "cdrom") {
		t.Fatal("springdale kickstart must not source packages from cdrom")
	}
	if !strings.Contains(ks,
		"url --url=http://springdale.princeton.edu/data/springdale/9.2/x86_64/os/") {
		t.Fatalf("springdale kickstart missing compose url source:\n%s", ks)
	}
	// openEuler netinst: same no-treeinfo trap — url= at the public
	// install tree, release token "24.03-LTS-SP2" from the ISO name.
	p.System.OS = "openeuler"
	ks = renderKickstartISO(&p, "$6$salt$hash", nil,
		"openEuler-24.03-LTS-SP2-netinst-x86_64-dvd.iso")
	if strings.Contains(ks, "cdrom") {
		t.Fatal("openeuler netinst must not source packages from cdrom")
	}
	if !strings.Contains(ks,
		"url --url=https://repo.openeuler.org/openEuler-24.03-LTS-SP2/OS/x86_64/") {
		t.Fatalf("openeuler kickstart missing repo url:\n%s", ks)
	}
	// Full DVD media keeps the cdrom source.
	p.System.OS = "rocky"
	p.System.Edition = "dvd"
	ks = renderKickstartISO(&p, "$6$salt$hash", nil,
		"Rocky-10.1-x86_64-dvd.iso")
	if !strings.Contains(ks, "cdrom") {
		t.Fatalf("DVD kickstart lost the cdrom source:\n%s", ks)
	}
}

// eurolinux repos carry no qemu-guest-agent package — anaconda aborts
// the install on "missing packages" if the kickstart asks for it, so
// the package set and the enabled-services line must both drop it.
func TestRenderKickstartEurolinuxNoQGA(t *testing.T) {
	var p Profile
	p.System.OS = "eurolinux"
	p.Identity.Username = "dev"
	ks := renderKickstartISO(&p, "$6$salt$hash", nil,
		"eurolinux-9-minimal-x86_64.iso")
	if strings.Contains(ks, "qemu-guest-agent") {
		t.Fatalf("eurolinux kickstart must not request qemu-guest-agent:\n%s", ks)
	}
	if !strings.Contains(ks, "services --enabled=sshd\n") {
		t.Fatalf("eurolinux kickstart lost sshd service:\n%s", ks)
	}
	// Sanity: a normal distro keeps the agent.
	p.System.OS = "rockylinux"
	ks = renderKickstartISO(&p, "$6$salt$hash", nil,
		"Rocky-10.1-x86_64-dvd.iso")
	if !strings.Contains(ks, "qemu-guest-agent") {
		t.Fatalf("rockylinux kickstart lost qemu-guest-agent:\n%s", ks)
	}
}

// The ultramarine live-anaconda image can mount the target at either
// /mnt/sysimage or /mnt/sysroot depending on the build — its %post
// must probe both and pin console=ttyS0 into the BLS entries so the
// installed system stays reachable on serial. Other anaconda distros
// keep the single-target form.
func TestRenderKickstartPostTarget(t *testing.T) {
	var p Profile
	p.Identity.Username = "dev"

	p.System.OS = "ultramarine"
	ks := renderKickstart(&p, "$6$salt$hash", nil)
	for _, want := range []string{
		"T=/mnt/sysimage",
		"/mnt/sysroot/etc/os-release",
		"$T/etc/sudoers.d",
		"boot/loader/entries/*.conf",
		"console=ttyS0",
	} {
		if !strings.Contains(ks, want) {
			t.Fatalf("ultramarine kickstart missing %q:\n%s", want, ks)
		}
	}

	// rocky gets the same unified %post — mount probe + sudoers + BLS
	// serial pin are generic to every Fedora-family kickstart consumer,
	// not ultramarine-only.
	p.System.OS = "rocky"
	ks = renderKickstart(&p, "$6$salt$hash", nil)
	for _, want := range []string{
		"T=/mnt/sysimage",
		"$T/etc/sudoers.d",
		"boot/loader/entries/*.conf",
		"console=ttyS0",
	} {
		if !strings.Contains(ks, want) {
			t.Fatalf("rocky kickstart missing %q:\n%s", want, ks)
		}
	}
}

// QP-REG-004 regression ledger — Ultramarine/Anaconda wedge:
// the live-session anaconda TUI died ~200ms in (RHSM DBus error)
// whenever it was backgrounded, output-redirected or log-tailed.
// Fix chain: aacff41 (foreground watchdog + rpm --root fallback),
// 5b3e619 + 358b327 (RPM cache search across all dnf dirs),
// ad5dc1b (foreground under `timeout`), 787e0fc (inherit serial tty,
// no anaconda.log/tail -f), 631eb98 (postmortem tail of anaconda's
// own /tmp logs on failure only). Permanent tests:
// TestRenderUltramarineInstall (render contract, QP-REG-001/003),
// TestUltramarineLiveDriveInstall{,Fail} (watchdog + fallback drive).
// completionKind typing (QP-REG-002) is pinned by the provider
// contract tests; the split FAIL marker (QP-REG-003) by the
// "fail marker must stay split" assertion below.
//
// renderUltramarineInstall emits the live-session script: ks.cfg is
// fetched back over the seed port, anaconda runs under a stall
// watchdog, then rpm --root finishes over the payload anaconda
// already resolved, plus bootloader/fstab/serial-console fixups,
// identity + sudo, __UM_INSTALL_DONE__ and poweroff. The FAIL marker
// stays split (F”AIL) so `set -x` output can never fake it in
// serial.log — a literal __UM_INSTALL_FAIL__ in the script would be
// echoed by the trace and false-positive the driver's failure grep.
func TestRenderUltramarineInstall(t *testing.T) {
	var p Profile
	p.Identity.Username = "dev"
	p.Identity.Hostname = "um1"
	p.Locale.Lang = "es_ES.UTF-8"
	p.Locale.Keyboard = "es"
	p.Locale.Timezone = "Europe/Madrid"
	s := renderUltramarineInstall(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"}, 4321)
	for _, want := range []string{
		"PORT=4321",
		`http://10.0.2.2:$PORT/ks.cfg`,
		// anaconda runs FOREGROUND under `timeout` inheriting the
		// serial tty — as a background job its TUI dies on
		// SIGTTIN/SIGTTOU, and redirecting output to a file kills it
		// the same way (the install "finished" in ~200ms with an RHSM
		// DBus error, twice). Progress lands on the serial console.
		// anaconda's libdnf5 transaction wedges at "Preparing
		// transaction" (single-core spin, zero disk writes), so it
		// only resolves+downloads: a watchdog kills it once the RPM
		// cache stops growing and rpm --root does the install.
		"timeout -k 30 2400 anaconda -T -C --kickstart /tmp/ks.cfg",
		"stable=$((stable+1))",
		"pgrep -f 'anaconda -T -C'",
		"nokernel",
		// anaconda partitions+mounts the target early and its ks
		// poweroff fails in the live env — detect a completed install
		// instead of wiping it, and lazily detach leftover vda mounts
		// before repartitioning.
		"__UM_ANACONDA_INSTALLED__",
		"findmnt -rn -o TARGET,SOURCE",
		"umount -l",
		// anaconda's Subscription module is only "optional" — that
		// tolerates start failures, not the RHSM DBus error its
		// install_with_tasks() raises at runtime in this live image
		// (no rhsm.service). conf.d forbids it outright.
		"/etc/anaconda/conf.d/99-quickprovision.conf",
		"forbidden_modules",
		"org.fedoraproject.Anaconda.Modules.Subscription",
		"__UM_ANACONDA_RC__",
		"RPMARGS=()",
		"/var/tmp/dnf.package.cache",
		"find /var/tmp /var/cache /tmp /run /root /home",
		"mklabel gpt",
		`rpm --root "$T" -ivh --replacepkgs --nosignature "${RPMARGS[@]}"`,
		"__UM_RPM_DONE__",
		"kernel-install add-all",
		"__UM_NO_BLS__",
		"BOOTX64.EFI",
		"nogrubcfg",
		"UUID=$RU / ext4",
		"terminal_input serial console",
		"console=ttyS0",
		`echo "um1" > "$T/etc/hostname"`,
		"LANG=es_ES.UTF-8",
		"KEYMAP=es",
		"Europe/Madrid",
		"useradd -m -s /bin/bash dev",
		"usermod -p '$6$salt$hash' dev",
		"ssh-ed25519 AAAA",
		"ssh-ed25519 BBBB",
		"dev ALL=(ALL) NOPASSWD:ALL",
		"passwd -l root",
		// systemctl enable would talk to the LIVE systemd over the
		// bind-mounted /run and write wants-links into the live
		// overlay — offline symlinks are the equivalent.
		"linkunit sshd.service multi-user.target.wants",
		"linkunit ssh.socket sockets.target.wants",
		"linkunit qemu-guest-agent.service multi-user.target.wants",
		"linkunit serial-getty@ttyS0.service getty.target.wants",
		// Fedora-live hybrids with a loop-mounted LiveOS/rootfs.img
		// (risios) take the clone path: dd the image to disk and boot
		// it with a static grub.cfg — no anaconda/repos involved.
		"rootfs.img",
		"__UM_MODE__",
		"dd if=\"$CLONE_SRC\"",
		"dracut --force --no-hostonly",
		"sync",
		"__UM_INSTALL_D''ONE__",
		"poweroff",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("install.sh missing %q", want)
		}
	}
	if strings.Contains(s, "__UM_INSTALL_FAIL__") {
		t.Fatal("fail marker must stay split — literal would self-match set -x")
	}
	if !strings.Contains(s, "__UM_INSTALL_F''AIL__") {
		t.Fatal("split fail marker missing")
	}

	// QP-REG-001: anaconda must stay FOREGROUND under `timeout` AND
	// inherit the serial tty — a trailing & puts it in a background
	// job whose TUI dies on SIGTTIN/SIGTTOU, and any output redirect
	// (anaconda.log + tail -f) kills it identically (787e0fc: the
	// install "finished" in ~200ms with an RHSM DBus error, twice).
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "anaconda -T -C --kickstart") {
			trimmed := strings.TrimSpace(line)
			if strings.HasSuffix(trimmed, "&") {
				t.Fatalf("anaconda must not run as a background job: %q", line)
			}
			// Any stdout/stderr redirect kills the TUI the same way —
			// the command line itself must be redirect-free. (The
			// later "for f in anaconda.log …" diagnostic tail is fine:
			// anaconda writes /tmp/anaconda.log itself.)
			if strings.Contains(line, ">") || strings.Contains(line, "|") {
				t.Fatalf("anaconda output must not redirect/pipe: %q", line)
			}
		}
	}
	if strings.Contains(s, "tail -f") || strings.Contains(s, "TPID") {
		t.Fatal("anaconda must not be tailed/backgrounded — kills the TUI")
	}
	if !strings.Contains(s, "timeout -k 30 2400 anaconda") {
		t.Fatal("anaconda timeout bound missing — wedge would burn the install window")
	}

	// Empty profile fields fall back to sane defaults.
	var p2 Profile
	p2.Identity.Username = "u"
	s2 := renderUltramarineInstall(&p2, "h", nil, 1)
	for _, want := range []string{"PORT=1", "en_US.UTF-8", "KEYMAP=us", "UTC"} {
		if !strings.Contains(s2, want) {
			t.Fatalf("defaults missing %q", want)
		}
	}
}

func TestRenderCombustion(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "mos1"
	p.Identity.Username = "dev"
	s := renderCombustion(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"})
	for _, want := range []string{
		"#!/bin/sh",
		"# combustion: network",
		"useradd -m -G wheel",
		"dev:$6$salt$hash",
		"ssh-ed25519 AAAA",
		"ssh-ed25519 BBBB",
		"systemctl enable sshd",
		"mos1",
		"NOPASSWD",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("combustion script missing %q:\n%s", want, s)
		}
	}
}

func TestRenderAutoInst(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "mga1"
	p.Identity.Username = "dev"
	s := renderAutoInst(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAAKEY", "ssh-ed25519 BBBKEY"})
	for _, want := range []string{
		"$o = {",
		"'useless_thing_accepted' => 1",
		"'auto_allocate' => 1",
		"'method' => 'cdrom'",
		"'enabled_media'",
		"'name' => 'dev'",
		"'pw' => '$6$salt$hash'",
		"'mga1'",
		"poweroff",
		"NOPASSWD:ALL",
		"openssh-server",
		// drakx users entries have no authorized_keys support — the
		// run key must land via postInstall inside the chroot.
		"/home/dev/.ssh/authorized_keys",
		"ssh-ed25519 AAAAKEY",
		"ssh-ed25519 BBBKEY",
		// net.ifcfg is the only network shape auto_install honors —
		// 'netc' keys are dropped by drakx's translator and easy_dhcp
		// lives in the interactive override auto_install never calls
		// (real KVM: installed system had zero ifcfg files).
		"'ifcfg' => { 'eth0' => { 'DEVICE' => 'eth0', 'BOOTPROTO' => 'dhcp'",
		// The minimal package set has NO network manager at all —
		// systemd-networkd ships disabled and nothing reads ifcfg-*
		// (real KVM: hostfwd port timed out forever, zero NIC config).
		// NM's ifcfg-rh plugin is what drakx's ifcfg answer targets.
		"'networkmanager'",
		// /run/sshds privsep dir is tmpfs and the openssh RPM ships
		// no tmpfiles.d entry; without it sshd can fail to start.
		"/etc/tmpfiles.d/sshd-qp.conf",
		// First-boot diag oneshot: three silent failure modes already
		// burned full install cycles — dump state to serial once.
		"qp-bootdiag.sh",
		"===QP-BOOTDIAG===",
		// postInstall must leave traces: set -x on serial, a marker
		// file on the sealed disk, serial-getty for console login,
		// and net.ifnames=0+console=ttyS0 pinned into grub.cfg.
		"set -x; echo QP-POSTINSTALL-RAN > /postinstall.ran",
		"QP-POSTINSTALL-NONROOTED",
		"serial-getty@ttyS0.service",
		"net.ifnames=0 console=ttyS0",
		// The perl reboot(2) poweroff never syncs filesystems and
		// virtio-blk shutdown does not flush the page cache — without
		// an explicit sync every postInstall write dies dirty in
		// memory (real KVM disk autopsy: authorized_keys, sudoers,
		// host keys and the grub.cfg sed all absent after poweroff).
		"sync; sleep 2; sync;",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("auto_inst missing %q:\n%s", want, s)
		}
	}
	if strings.Index(s, "sync; sleep 2; sync;") > strings.Index(s, "poweroff -f") {
		t.Fatal("postInstall must sync before the forced poweroff")
	}
	// The cfg is a perl snippet — it must at least pass a syntax check
	// when perl is around, since drakx feeds it straight to eval.
	if perl, err := exec.LookPath("perl"); err == nil {
		f := filepath.Join(t.TempDir(), "auto_inst.cfg.pl")
		if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(perl, "-cw", f).CombinedOutput(); err != nil {
			t.Fatalf("auto_inst.pl fails perl -cw: %v\n%s", err, out)
		}
	}
}

func TestAutoyastRepositorySetup(t *testing.T) {
	var p Profile
	p.Identity.Username = "dev"
	doc := renderAutoyast(&p, "hash", nil)
	_, script, ok := strings.Cut(doc, "<<'REPOS'\n")
	if !ok {
		t.Fatal("missing repository script")
	}
	script, _, ok = strings.Cut(script, "\nREPOS\n")
	if !ok {
		t.Fatal("unterminated repository script")
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"os-release":   "ID=opensuse-leap\nVERSION_ID=15.6\n",
		"dvd.repo":     "[dvd]\nenabled=1\nbaseurl=cd:/\n",
		"updates.repo": "[updates]\nenabled=1\nbaseurl=https://example.test/updates/\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script = strings.NewReplacer("/etc/os-release", filepath.Join(dir, "os-release"),
		"/etc/zypp/repos.d", dir).Replace(script)
	for i := 0; i < 2; i++ {
		if out, err := exec.Command("sh", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("repository setup: %v: %s", err, out)
		}
	}
	for name, want := range map[string]string{
		"dvd.repo":      "enabled=0",
		"updates.repo":  "enabled=1",
		"repo-oss.repo": "baseurl=https://download.opensuse.org/distribution/leap/15.6/repo/oss/",
	} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !strings.Contains(string(b), want) {
			t.Fatalf("%s: missing %q, error=%v", name, want, err)
		}
	}
}

func TestRenderAutoyast(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "suse1"
	p.Identity.Username = "dev"
	p.Locale.Lang = "es_ES.UTF-8"
	p.Locale.Timezone = "Europe/Madrid"
	xml := renderAutoyast(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"})
	for _, want := range []string{
		`<final_halt config:type="boolean">true</final_halt>`,
		"<username>dev</username>",
		"$6$salt$hash",
		"ssh-ed25519 AAAA",
		"ssh-ed25519 BBBB",
		"<service>sshd</service>",
		"<package>openssh</package>",
		"<language>es_ES</language>", // .UTF-8 stripped for YaST
		"Europe/Madrid",
		"NOPASSWD:ALL",
		"/dev/vda",
		"<dns>", // hostname must nest inside dns per the YaST rng schema
		"<hostname>suse1</hostname>",
		`<chrooted config:type="boolean">true</chrooted>`,
		"<package>iputils</package>",
		"<package>chrony</package>",
		"127.0.1.1 suse1",
		"baseurl=(cd|dvd):",
		"Before=sshd.service",
		"ExecStart=/bin/sh /usr/local/sbin/qp-repos.sh",
		`<add_crash_kernel config:type="boolean">true</add_crash_kernel>`,
		"<listentry>72M,low</listentry>",
		"<listentry>256M,high</listentry>",
		"baseurl=https://download.opensuse.org/distribution/leap/$VERSION_ID/repo/oss/",
		"gpgcheck=1",
	} {
		if !strings.Contains(xml, want) {
			t.Fatalf("autoyast missing %q:\n%s", want, xml)
		}
	}
}

func TestRenderArchInstall(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "arch1"
	p.Identity.Username = "dev"
	p.Locale.Timezone = "Europe/Madrid"
	sh := renderArchInstall(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"})
	for _, want := range []string{
		// -K is probed at runtime — parabola's older pacstrap rejects it.
		"pacstrap $KFLAG /mnt base linux linux-firmware",
		"pacstrap -K --version",
		"mkfs.vfat -F32 /dev/vda1", // ESP — OVMF can't boot a bare ext4 disk
		"mkfs.ext4 -F /dev/vda2",
		"mount /dev/vda1 /mnt/boot",
		"/sys/firmware/efi", // runtime firmware detection
		"grub-install --target=i386-pc",
		"useradd -m -G wheel",
		"usermod -p '$6$salt$hash' dev",
		"ssh-ed25519 AAAA",
		"ssh-ed25519 BBBB",
		"enable sshd dhcpcd",
		"Europe/Madrid",
		"NOPASSWD:ALL",
		"poweroff",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("install.sh missing %q:\n%s", want, sh)
		}
	}
}

func TestRenderProxmoxFiles(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "pve1"
	p.Identity.Username = "root"
	p.Locale.Keyboard = "es"
	p.Locale.Lang = "es_ES.UTF-8"
	p.Locale.Timezone = "Europe/Madrid"
	keys := []string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"}
	ans := renderProxmoxAnswer(&p, "$6$salt$hash", keys, 8080)
	for _, want := range []string{
		`fqdn = "pve1.local"`,
		`root-password-hashed = "$6$salt$hash"`,
		`ssh-ed25519 AAAA`,
		`ssh-ed25519 BBBB`,
		`reboot-mode = "power-off"`,
		`keyboard = "es"`,
		`country = "es"`, // derived from locale
		`Europe/Madrid`,
		`source = "from-dhcp"`,
		`filesystem = "ext4"`,
		`disk-list = ["vda"]`,
		`ordering = "network-online"`,
		`source = "from-iso"`,
		`http://10.0.2.2:8080/done`,
	} {
		if !strings.Contains(ans, want) {
			t.Fatalf("answer.toml missing %q:\n%s", want, ans)
		}
	}
	fb := renderProxmoxFirstboot(&p, keys)
	for _, want := range []string{
		"/root/.ssh/authorized_keys",
		"ssh-ed25519 AAAA",
		"pve1",
	} {
		if !strings.Contains(fb, want) {
			t.Fatalf("firstboot.sh missing %q:\n%s", want, fb)
		}
	}
}

// proxmoxKeyboard must only ever emit enum members — the installer
// rejects unknown variants, so every profile spelling (X11 keymap,
// console layout with decorations, aliases) maps or falls back.
func TestProxmoxKeyboardMapping(t *testing.T) {
	cases := map[string]string{
		"us":                    "en-us",
		"en-us":                 "en-us",
		"gb":                    "en-gb",
		"uk":                    "en-gb",
		"es":                    "es",
		"es-es":                 "es",
		"de":                    "de",
		"de-latin1-nodeadkeys":  "de",
		"de-ch":                 "de-ch",
		"fr":                    "fr",
		"fr-be":                 "fr-be",
		"fr-ca":                 "fr-ca",
		"pt":                    "pt",
		"br":                    "pt-br",
		"pt-br":                 "pt-br",
		"ca":                    "es", // Catalan → Spanish, not fr-ca
		"ch":                    "de-ch",
		"sv":                    "se",
		"se":                    "se",
		"jp":                    "jp",
		"ru":                    "en-us", // not in the enum → fallback
		"":                      "en-us",
		"not-a-keyboard': DROP": "en-us",
	}
	for in, want := range cases {
		if got := proxmoxKeyboard(in); got != want {
			t.Errorf("proxmoxKeyboard(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderNixosFiles(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "nix1"
	p.Identity.Username = "dev"
	p.Locale.Timezone = "Europe/Madrid"
	keys := []string{"ssh-ed25519 AAAA"}
	for _, efi := range []bool{false, true} {
		cfg := renderNixosConfig(&p, "$6$salt$hash", keys, efi)
		for _, want := range []string{
			`networking.hostName = "nix1"`,
			`users.users.dev`,
			`"$6$salt$hash"`,
			`"ssh-ed25519 AAAA"`,
			"services.openssh.enable = true",
			"services.qemuGuest.enable = true",
			"wheelNeedsPassword = false",
			"Europe/Madrid",
		} {
			if !strings.Contains(cfg, want) {
				t.Fatalf("configuration.nix efi=%v missing %q:\n%s", efi, want, cfg)
			}
		}
		boot := `boot.loader.grub.device = "/dev/vda"`
		if efi {
			boot = "boot.loader.systemd-boot.enable = true"
		}
		if !strings.Contains(cfg, boot) {
			t.Fatalf("configuration.nix efi=%v missing bootloader %q:\n%s", efi, boot, cfg)
		}
	}
	sh := renderNixosInstall(&p, 4242)
	for _, want := range []string{
		"mkfs.vfat -F32 /dev/vda1",
		"mkfs.ext4 -F /dev/vda2",
		"mount /dev/vda1 /mnt/boot",
		"/sys/firmware/efi",
		"nixos-generate-config --root /mnt",
		"http://10.0.2.2:4242/$C",
		"nixos-install",
		"poweroff",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("install.sh missing %q:\n%s", want, sh)
		}
	}
}

func TestRenderOpenBSDConf(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "obsd-dev"
	p.Identity.Username = "dev"
	p.Locale.Timezone = "Europe/Madrid"
	got := renderOpenBSDConf(&p, []string{"ssh-ed25519 AAAA run"}, 40123)
	for _, want := range []string{
		"System hostname = obsd-dev",
		"Setup a user = dev",
		"Public ssh key for user dev = http://10.0.2.2:40123/authorized_keys",
		"Public ssh key for root = ssh-ed25519 AAAA run",
		"What timezone = Europe/Madrid",
		"Use (W)hole disk or (E)dit the MBR = whole",
		"Location of sets = cd0",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("install.conf missing %q:\n%s", want, got)
		}
	}
}

func TestRenderIgnitions(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "fcos-dev"
	p.Identity.Username = "dev"
	p.Locale.Timezone = "Europe/Madrid"
	for name, got := range map[string]string{
		"flatcar": renderFlatcarIgnition(&p, "$6$h", []string{"ssh-ed25519 AAAA"}),
		"coreos":  renderCoreOSIgnition(&p, "$6$h", []string{"ssh-ed25519 AAAA"}),
	} {
		var v map[string]any
		if err := json.Unmarshal([]byte(got), &v); err != nil {
			t.Fatalf("%s ignition is not valid JSON: %v\n%s", name, err, got)
		}
		for _, want := range []string{
			`"name":"dev"`, `ssh-ed25519 AAAA`,
			`data:,fcos-dev`, "qemu-guest-agent",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("%s ignition missing %q", name, want)
			}
		}
	}
}

func TestRenderSerialInstallScripts(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "vm-dev"
	p.Identity.Username = "dev"
	p.Locale.Timezone = "Europe/Madrid"
	p.Locale.Lang = "es_ES.UTF-8"
	keys := []string{"ssh-ed25519 AAAA"}
	hash := "$6$rounds/h"
	for name, got := range map[string]string{
		"freebsd":     renderFreeBSDInstall(&p, hash, keys),
		"hardenedbsd": renderHardenedBSDInstall(&p, keys),
		"void":        renderVoidInstall(&p, hash, keys, false),
		"gentoo":      renderGentooInstall(&p, hash, keys, "https://distfiles.gentoo.org/releases/amd64/autobuilds/current-stage3-amd64-systemd/stage3-amd64-systemd-20261115T170104Z.tar.xz"),
		"flatcar":     renderFlatcarInstall(8443),
	} {
		for _, want := range []string{"#!/bin/sh", "dev"} {
			if !strings.Contains(got, want) {
				t.Fatalf("%s script missing %q", name, want)
			}
		}
	}
	if !strings.Contains(renderVoidInstall(&p, hash, keys, true), "/musl") {
		t.Fatal("musl repo path missing")
	}
	if !strings.Contains(renderFlatcarInstall(1234), "10.0.2.2:1234/ignition.json") {
		t.Fatal("flatcar script missing ignition URL")
	}
}

func TestRenderVoidInstallBaseHygiene(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "vm-dev"
	p.Identity.Username = "dev"
	sh := renderVoidInstall(&p, "$6$rounds/h", []string{"ssh-ed25519 AAAA"}, false)
	for _, want := range []string{
		"chroot /mnt ldconfig",
		"echo 'vm-dev' > /mnt/etc/hostname",
		"echo 'hostname=vm-dev' >> /mnt/etc/rc.conf",
		"127.0.1.1\\tvm-dev",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("void install missing %q:\n%s", want, sh)
		}
	}
}

// renderHardenedBSDInstall is a 70-line dist-set installer — the
// generic "#!/bin/sh" check can't see a dropped gpart branch or a
// missing ESP copy. Pin the invariants that make it work: UEFI/BIOS
// partition layouts, dist extraction BEFORE the ESP mount (tar must
// never write into FAT), the removable-media loader path OVMF needs,
// rc.conf/fstab/loader.conf content and both completion markers.
func TestRenderHardenedBSDInstall(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "hbsd1"
	p.Identity.Username = "dev"
	p.Locale.Timezone = "Europe/Madrid"
	got := renderHardenedBSDInstall(&p, []string{"ssh-ed25519 AAAA"})
	for _, want := range []string{
		// completion markers the serial driver waits on
		"__HBSD_INSTALL_DONE__", "__HBSD_INSTALL_FAIL__",
		// dist sets off the attached ISO
		"freebsd-dist/base.txz", "freebsd-dist/kernel.txz",
		// UEFI branch: ESP + loader.efi at the removable-media path
		"gpart add -t efi", "newfs_msdos", "bootx64.efi",
		"machdep.bootmethod",
		// BIOS branch: gptboot + pmbr bootcode
		"gpart add -t freebsd-boot", "gptboot", "pmbr",
		// ordering invariant: dist extraction precedes the ESP mount
		// rc.conf / fstab / loader.conf
		"sshd_enable", "ifconfig_vtnet0", "PermitRootLogin prohibit-password",
		"console=\"comconsole\"",
		// profile interpolation
		`hostname="hbsd1"`, "zoneinfo/Europe/Madrid", "ssh-ed25519 AAAA",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("hardenedbsd install missing %q", want)
		}
	}
	// The ESP mount must come AFTER the base+kernel extraction —
	// tar writing into a FAT filesystem corrupts long paths.
	extract := strings.Index(got, "freebsd-dist/base.txz")
	espMount := strings.Index(got, "mount -t msdosfs /dev/${DISK}p1 /mnt/boot/efi")
	if extract < 0 || espMount < 0 || extract > espMount {
		t.Fatal("dist extraction must precede the ESP mount")
	}
}

func TestRenderGuixConfig(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "guix1"
	p.Identity.Username = "dev"
	p.Locale.Timezone = "Europe/Madrid"
	for _, want := range []string{
		"(host-name \"guix1\")",
		"grub-efi-bootloader",
		"(type \"vfat\")",
		"openssh-service-type",
		"dhcp-client-service-type",
		"local-file \"/root/keys.pub\"",
		"password \"$6$salt$hash\"",
		"Europe/Madrid",
	} {
		if !strings.Contains(renderGuixConfig(&p, "$6$salt$hash", true), want) {
			t.Fatalf("guix efi config missing %q:\n%s", want,
				renderGuixConfig(&p, "$6$salt$hash", true))
		}
	}
	bios := renderGuixConfig(&p, "$6$salt$hash", false)
	if !strings.Contains(bios, "grub-bootloader") ||
		strings.Contains(bios, "vfat") {
		t.Fatalf("guix bios config must use grub mbr, no efi fs:\n%s", bios)
	}
}

func TestRenderGuixInstall(t *testing.T) {
	sh := renderGuixInstall(4444)
	for _, want := range []string{
		"herd start cow-store /mnt",
		"guix system init /mnt/etc/config.scm /mnt",
		"config-efi.scm", "config-bios.scm",
		"http://10.0.2.2:4444/",
		"mkfs.ext4 -F -L guix-root",
		"poweroff",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("guix install missing %q:\n%s", want, sh)
		}
	}
}

func TestRenderNetbsdInstall(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "nb1"
	p.Identity.Username = "dev"
	sh := renderNetbsdInstall(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"}, 40167)
	for _, want := range []string{
		"gpt add -a 1m -t ffs -l ROOT $DISK",
		"hw.disknames",
		"-t efi -l ESP",
		"dkctl $DISK listwedges",
		"/binary/sets",
		"installboot",
		"gpt biosboot",
		"bootx64.efi",
		"NAME=ROOT / ffs rw 1 1",
		"sshd=YES", "dhcpcd=YES", "hostname=nb1",
		"useradd -m -G wheel",
		"sed 's|^dev:[^:]*:|dev:$6$salt$hash:|'",
		"pwd_mkdb",
		"ssh-ed25519 AAAA",
		"poweroff",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("netbsd install missing %q:\n%s", want, sh)
		}
	}
}

func TestParseGrubCfgGuix(t *testing.T) {
	// A guix ISO grub.cfg menuentry carries linux/initrd under
	// /gnu/store/<hash>-… — parse must recover paths AND boot args.
	cfg := `set timeout=3
menuentry "GNU Guix installation 1.4.0" {
  linux /gnu/store/ab12cd-linux-libre-6.1.55/bzImage --root=GUIX_IMAGE --system=/gnu/store/xy-system --load=/gnu/store/xy-system/boot
  initrd /gnu/store/wz34-initrd/initrd
}`
	kPath, kArgs, iPath := "", "", ""
	if m := grubLinuxRe.FindStringSubmatch(cfg); m != nil {
		kPath, kArgs = m[1], strings.TrimSpace(m[2])
	}
	if m := grubInitrdRe.FindStringSubmatch(cfg); m != nil {
		iPath = m[1]
	}
	if kPath != "/gnu/store/ab12cd-linux-libre-6.1.55/bzImage" {
		t.Fatalf("kernel path %q", kPath)
	}
	if iPath != "/gnu/store/wz34-initrd/initrd" {
		t.Fatalf("initrd path %q", iPath)
	}
	if !strings.Contains(kArgs, "--root=GUIX_IMAGE") ||
		!strings.Contains(kArgs, "--system=") {
		t.Fatalf("kernel args %q", kArgs)
	}
	if got := path.Base(path.Dir(kPath)); got != "ab12cd-linux-libre-6.1.55" {
		t.Fatalf("store dir basename %q", got)
	}
}

func TestRenderOpenwrtRouteros(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "ow1"
	sh := renderOpenwrtConfig(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"})
	for _, want := range []string{
		"hostname='ow1'",
		"root:$6$salt$hash:",
		"/etc/dropbear/authorized_keys",
		"ssh-ed25519 AAAA",
		"ssh-ed25519 BBBB",
		"/etc/init.d/dropbear enable",
		"network.lan.proto='dhcp'",
		"poweroff",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("openwrt config missing %q:\n%s", want, sh)
		}
	}
	rsc := renderRouterosConfig(&p)
	for _, want := range []string{
		"/user ssh-keys import public-key-file=qp.pub user=admin",
		"/ip service set ssh disabled=no",
		"dhcp-client add disabled=no interface=ether1",
		"name=\"ow1\"",
	} {
		if !strings.Contains(rsc, want) {
			t.Fatalf("routeros rsc missing %q:\n%s", want, rsc)
		}
	}
}

func TestRenderKairosConfig(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "kai1"
	p.Identity.Username = "dev"
	cfg := renderKairosConfig(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA", "ssh-ed25519 BBBB"})
	for _, want := range []string{
		"#cloud-config",
		"hostname: kai1",
		"auto: true",
		"poweroff: true",
		"console=ttyS0",
		"name: dev",
		"passwd: $6$salt$hash",
		"ssh-ed25519 AAAA",
		"ssh-ed25519 BBBB",
		"/etc/sudoers.d/dev",
		"dev ALL=(ALL) NOPASSWD:ALL",
		"systemctl enable --now sshd",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("kairos config missing %q:\n%s", want, cfg)
		}
	}
}

func TestRenderHarvesterConfig(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "harv1"
	p.Identity.Username = "dev"
	p.Identity.Password = "pw123"
	cfg := renderHarvesterConfig(&p, "$6$salt$hash",
		[]string{"ssh-ed25519 AAAA"})
	for _, want := range []string{
		"scheme_version: 1",
		"hostname: harv1",
		"password: \"pw123\"",
		"ssh-ed25519 AAAA",
		"mode: install",
		"device: /dev/vda",
		"poweroff: true",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("harvester config missing %q:\n%s", want, cfg)
		}
	}
}

func TestRenderUbiquityPreseed(t *testing.T) {
	var p Profile
	p.Identity.Username = "dev"
	p.Identity.Hostname = "ubox"
	p.Locale.Lang = "gl_ES.UTF-8"
	p.Locale.Keyboard = "es"
	p.Locale.Timezone = "Europe/Madrid"
	ps := renderUbiquityPreseed(&p, "HASH", []string{"ssh-ed25519 AAAA"}, 44817)
	for _, want := range []string{
		"ubiquity language/language string gl_ES",
		"ubiquity localechooser/shortlist select gl_ES.UTF-8",
		"d-i netcfg/get_hostname string ubox",
		"ubiquity timezone select Europe/Madrid",
		"d-i passwd/username string dev",
		"d-i passwd/user-password-crypted password HASH",
		"ubiquity ubiquity/poweroff boolean true",
		"d-i preseed/early_command string ",
		"http://10.0.2.2:44817/qp-plant.sh",
	} {
		if !strings.Contains(ps, want) {
			t.Fatalf("ubiquity preseed missing %q", want)
		}
	}
	plant := renderUbiquityPlant(&p, []string{"ssh-ed25519 AAAA"})
	for _, want := range []string{
		"ssh-ed25519 AAAA",
		"qp-setup.service",
		"openssh-server",
		"QP-PLANTED",
		"/target/etc/systemd",
		"systemctl disable --now casper-md5check.service",
		"systemctl reset-failed casper-md5check.service",
	} {
		if !strings.Contains(plant, want) {
			t.Fatalf("ubiquity plant script missing %q", want)
		}
	}
}

func TestRenderUbiquityPreseedDefaults(t *testing.T) {
	var p Profile
	p.Identity.Username = "dev"
	ps := renderUbiquityPreseed(&p, "H", nil, 44817)
	for _, want := range []string{
		"d-i debian-installer/locale string en_US.UTF-8",
		"d-i keyboard-configuration/xkb-keymap select us",
		"ubiquity timezone select UTC",
	} {
		if !strings.Contains(ps, want) {
			t.Fatalf("defaults missing %q", want)
		}
	}
}

func TestRenderSlackwareInstall(t *testing.T) {
	var p Profile
	p.Identity.Username = "slacker"
	p.Identity.Hostname = "slackbox"
	sh := renderSlackwareInstall(&p, "HASH", []string{"ssh-ed25519 AAAA"})
	for _, want := range []string{
		"installpkg --root /mnt --terse",
		"echo 'slackbox' > /mnt/etc/HOSTNAME",
		"useradd --root /mnt -m -g users -G wheel -s /bin/bash slacker",
		"slacker:HASH",
		"ssh-ed25519 AAAA",
		"chmod +x /mnt/etc/rc.d/rc.sshd",
		// Real-run regression pins: /dev bind (lilo stat /dev/vda),
		// serial success marker, EXIT-trap poweroff on any exit,
		// GRUB over LILO (lilo can't drive virtio-blk).
		"mount --bind /dev /mnt/dev",
		"__SLACKWARE_SETUP_DONE__",
		"trap 'poweroff' EXIT",
		"grub-install --target=i386-pc /dev/vda",
		"console=ttyS0",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("slackware script missing %q", want)
		}
	}
}

// grub-mkconfig providers must emit serial terminals on the installed
// system: real KVM showed the second boot hang forever in GRUB's
// gfxterm video init on -display none (black VGA, CPU spinning, zero
// serial). Pin the vars AND their ordering before grub-mkconfig.
func TestRenderGrubSerialTerminals(t *testing.T) {
	var p Profile
	p.Identity.Username = "dev"
	p.Identity.Hostname = "vm1"
	p.Locale.Lang = "en_US.UTF-8"
	keys := []string{"ssh-ed25519 AAAA"}
	for name, sh := range map[string]string{
		"arch":   renderArchInstall(&p, "HASH", keys),
		"artix":  renderArtixInstall(&p, "HASH", keys),
		"void":   renderVoidInstall(&p, "HASH", keys, false),
		"gentoo": renderGentooInstall(&p, "HASH", keys, "https://distfiles.gentoo.org/releases/amd64/autobuilds/current-stage3-amd64-systemd/stage3-amd64-systemd-20261115T170104Z.tar.xz"),
	} {
		for _, want := range []string{
			`GRUB_TERMINAL_INPUT="serial console"`,
			`GRUB_TERMINAL_OUTPUT="serial console"`,
			`GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200"`,
			`GRUB_PRELOAD_MODULES="serial"`,
			`GRUB_CMDLINE_LINUX_DEFAULT="console=ttyS0"`,
		} {
			if !strings.Contains(sh, want) {
				t.Fatalf("%s script missing %q", name, want)
			}
		}
		if strings.Index(sh, "GRUB_TERMINAL_OUTPUT") > strings.Index(sh, "grub-mkconfig -o") {
			t.Fatalf("%s: GRUB_TERMINAL_OUTPUT set after grub-mkconfig", name)
		}
	}
}

func TestRenderArtixInstall(t *testing.T) {
	var p Profile
	p.Identity.Username = "artix"
	p.Identity.Hostname = "artixbox"
	p.Locale.Lang = "fr_FR.UTF-8"
	sh := renderArtixInstall(&p, "HASH", []string{"ssh-ed25519 AAAA"})
	for _, want := range []string{
		"basestrap /mnt base base-devel openrc",
		"echo 'artixbox' > /mnt/etc/hostname",
		"s/^#\\(fr_FR.UTF-8\\)/\\1/",
		"artix-chroot /mnt useradd -m -G wheel -s /bin/bash artix",
		"usermod -p 'HASH' artix",
		"rc-update add $s default",
		"poweroff",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("artix script missing %q", want)
		}
	}
}

func TestRenderCalculateInstall(t *testing.T) {
	var p Profile
	p.Identity.Username = "calc"
	p.Identity.Hostname = "calcbox"
	sh := renderCalculateInstall(&p, "HASH", []string{"ssh-ed25519 AAAA"})
	for _, want := range []string{
		"cl-install -d /dev/vda -u root",
		"chroot /mnt useradd -m -G wheel -s /bin/bash calc",
		"usermod -p 'HASH' calc",
		`hostname="calcbox"`,
		"ssh-ed25519 AAAA",
		"poweroff",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("calculate script missing %q", want)
		}
	}
}

// TestRenderAutounattendBIOS: the MBR variant drops GPT-only
// partition types and targets the Windows partition (ID 3), while
// the UEFI variant keeps EFI/MSR and targets ID 4 — a mismatch
// between answer file and firmware fails Setup at partitioning.
func TestRenderAutounattendBIOS(t *testing.T) {
	var p Profile
	p.System.OS, p.System.Release = "windows-server", "2022"
	p.Identity.Hostname, p.Identity.Username = "srv", "dev"
	p.Locale.Lang = "en_US.UTF-8"

	bios := renderAutounattendBIOS(&p, "ssh-ed25519 AAAA")
	for _, bad := range []string{"<Type>EFI</Type>", "<Type>MSR</Type>",
		"<TypeID>", "FAT32"} {
		if strings.Contains(bios, bad) {
			t.Fatalf("MBR answer file carries GPT/UEFI artifact %q", bad)
		}
	}
	for _, want := range []string{"System Reserved", "<Label>WINRE</Label>",
		"<Label>Windows</Label>", "<PartitionID>3</PartitionID>",
		"<Letter>C</Letter>"} {
		if !strings.Contains(bios, want) {
			t.Fatalf("MBR answer file missing %q", want)
		}
	}

	uefi := renderAutounattend(&p, "ssh-ed25519 AAAA")
	for _, want := range []string{"<Type>EFI</Type>", "<Type>MSR</Type>",
		"<PartitionID>4</PartitionID>"} {
		if !strings.Contains(uefi, want) {
			t.Fatalf("UEFI answer file missing %q", want)
		}
	}
}

// TestNeedsBIOSFirmware: explicit boot= wins both ways; the auto
// path fires only for windows-server under emulation — Windows 11
// requires UEFI and must stay on OVMF.
func TestNeedsBIOSFirmware(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "vm.conf")
	write := func(body string) {
		if err := os.WriteFile(conf, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var p Profile
	p.System.OS = "windows-server"
	r := &runCtx{confPath: conf, p: &p}
	w := &windowsAutounattend{}

	// Explicit boot values always win.
	write("boot=\"bios\"\n")
	if !w.needsBIOSFirmware(r) {
		t.Fatal("explicit boot=bios must select the MBR path")
	}
	write("boot=\"efi\"\nqemu_accel=\"tcg\"\n")
	if w.needsBIOSFirmware(r) {
		t.Fatal("explicit boot=efi must keep the UEFI path even under TCG")
	}
	// windows-server + forced TCG → BIOS fallback.
	write("qemu_accel=\"tcg\"\n")
	if !w.needsBIOSFirmware(r) {
		t.Fatal("windows-server under TCG must select the BIOS path")
	}
	// windows-server + KVM → UEFI stays.
	write("qemu_accel=\"kvm\"\n")
	if w.needsBIOSFirmware(r) {
		t.Fatal("windows-server under KVM must keep the UEFI path")
	}
	// Windows 11 never auto-falls back — UEFI is mandatory.
	p.System.OS = "windows"
	write("qemu_accel=\"tcg\"\n")
	if w.needsBIOSFirmware(r) {
		t.Fatal("windows 11 must not auto-select BIOS (UEFI required)")
	}
	// Server 2016 media never boots OVMF — the malformed El Torito UEFI
	// image defect — so it takes the BIOS path even under KVM, while
	// newer server media stays UEFI.
	p.System.OS, p.System.Release = "windows-server", "2016"
	write("qemu_accel=\"kvm\"\n")
	if !w.needsBIOSFirmware(r) {
		t.Fatal("windows-server 2016 must select BIOS even under KVM (UEFI boot broken on 14393 media)")
	}
	p.System.Release = "2022"
	if w.needsBIOSFirmware(r) {
		t.Fatal("windows-server 2022 must keep the UEFI path under KVM")
	}
	p.System.Release = ""
}

// Timezone pinning: eval media default to Pacific Time, and with
// qemu's localtime RTC every UTC derivation (TLS validity windows,
// event timestamps) lands hours off — probe-verified as the win10
// sweep clockSkewSec 32398 / curl rc 35 chain. The unattend must pin
// the guest zone to the provisioning host whenever the host zone has
// a known Windows counterpart.
func TestWinTimeZoneMapping(t *testing.T) {
	for iana, want := range map[string]string{
		"Europe/Madrid":       "Romance Standard Time",
		"Europe/London":       "GMT Standard Time",
		"America/New_York":    "Eastern Standard Time",
		"America/Los_Angeles": "Pacific Standard Time",
		"Asia/Tokyo":          "Tokyo Standard Time",
		"UTC":                 "UTC",
		"Etc/UTC":             "UTC",
	} {
		if got := winTimeZoneIANA[iana]; got != want {
			t.Fatalf("winTimeZoneIANA[%q]=%q want %q", iana, got, want)
		}
	}
	// Every mapped Windows id must be non-empty and carry the
	// documented shape — no IANA names leaking through verbatim.
	for iana, win := range winTimeZoneIANA {
		if win == "" {
			t.Fatalf("winTimeZoneIANA[%q] is empty", iana)
		}
		if strings.Contains(win, "/") {
			t.Fatalf("winTimeZoneIANA[%q]=%q looks like an IANA name", iana, win)
		}
	}
}

func TestRenderAutounattendTimeZoneWiring(t *testing.T) {
	var p Profile
	p.System.OS, p.System.Release = "windows", "11"
	p.Identity.Hostname = "w11"
	p.Identity.Username = "dev"
	doc := renderAutounattend(&p, "ssh-ed25519 AAAA key")
	hostTZ := winHostTimeZone()
	if hostTZ == "" {
		// Host zone unmapped — the element must be absent rather than
		// guessed wrong.
		if strings.Contains(doc, "<TimeZone>") {
			t.Fatalf("unmapped host zone must omit <TimeZone>, got one in render")
		}
		return
	}
	if !strings.Contains(doc, "<TimeZone>"+hostTZ+"</TimeZone>") {
		t.Fatalf("render missing <TimeZone>%s</TimeZone> for mapped host zone", hostTZ)
	}
	// XML well-formedness with the interpolation in place.
	dec := xmlenc.NewDecoder(strings.NewReader(doc))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("autounattend with TimeZone is not well-formed XML: %v", err)
		}
	}
}
