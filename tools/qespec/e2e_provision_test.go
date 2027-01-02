package qespec

// e2e_provision_test.go — end-to-end tests of the quickprovision
// pipeline over the principal VM families.
//
// Two layers:
//
//  TestProvisionPlanMatrix — ALWAYS ON and fully offline: every matrix
//  entry renders a profile, runs `quickprovision plan` and asserts the
//  resolved provider plus the step sequence the run will execute.
//  This validates the e2e contract without launching anything.
//
//  TestProvisionRunE2E — INERT unless explicitly enabled. It downloads
//  multi-GB install media, needs /dev/kvm (TCG installs are impractically
//  slow) and runs for tens of minutes per OS. Gate it on the Ubuntu/KVM
//  host:
//
//      QESPEC_PROVISION_E2E=1                     master switch
//      QESPEC_PROVISION_ONLY=ubuntu-server,nixos  optional subset —
//      matches case names, provider ids or OS families; "@file"
//      reads the list from a manifest (rotation file format)
//      QESPEC_PROVISION_FAMILY=1                  bounded sweep — ONE
//      case per OS family (first in stable matrix order) instead of
//      every catalog cell; combines with ONLY/SHARD
//      QESPEC_PROVISION_BATCH=smoke,families      run manifest batches
//      (testdata/provision-campaign.json; "all" = whole campaign,
//      executed in manifest order, one VM at a time)
//      QESPEC_PROVISION_SHARD=1/4                  CI sharding i/n
//
//  Left prepared but never run in CI/WSL — every test skips itself
//  when the gates are absent.

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// provisionCase describes one VM family to install end-to-end. The
// profile is generated (not the shipped testdata) so the matrix also
// exercises inferProvider — os/release/edition are the only inputs a
// user would give.
type provisionCase struct {
	name          string // test + profile name
	os            string
	release       string
	edition       string
	arch          string   // "" → amd64; "arm64" for aarch64 variant cells
	username      string   // guests with a fixed built-in user (cirros)
	wantProvide   string   // provider inferProvider must resolve
	wantSteps     []string // steps that MUST appear (subset, in order)
	interactive   bool     // visual launches end at launch — no ssh/verify
	selfCompletes bool     // appliance-image: run also ends at launch, but the
	// pre-imaged guest is the finished product, not a
	// hand-over — plan reports interactive=false
	needsFw    string // "", "efi" — windows needs efi+swtpm
	minRAM     string // guest memory floor for the installer
	minDisk    string // installer needs real headroom
	minFreeGB  int    // host free-space floor in the provision dir — skips instead of ENOSPC'ing the host
	installMin int    // install timeout, minutes
	sshMin     int    // ssh-wait timeout, minutes
	// postReboot adds a phase="post-reboot" hostname check — the
	// runner reboots the guest and re-verifies, so the sealed image
	// is proven stable across a real restart (certify depth), not
	// just freshly provisioned. Costs one extra boot cycle; only
	// meaningful on install-completing cases.
	postReboot bool
	// envFail lists envChecks ids the battery may legitimately fail
	// on this guest — the check must still EXECUTE (complete battery
	// is always required), but its verdict is an accepted gap, not a
	// red. Use for documented image deficiencies only (e.g. cirros's
	// TLS-less busybox wget); every entry belongs in notes too.
	envFail []string
	// envNA declares the guest has no POSIX command channel at all
	// (e.g. RouterOS's menu shell): the battery is expected to be
	// absent or zero-executed — channel failures are still recorded
	// for audit, but their absence is the declared verdict, not a
	// red. A battery that produced partial results stays suspect.
	envNA bool
	// secureBoot asks the profile for machine.secureboot — the
	// installed guest must boot under OVMF with enrolled MS keys,
	// which makes sb-state evidence a real pass, not a tolerance.
	secureBoot bool
	notes      string // documented risk, kept with the case
}

// envFailByOS declares envChecks ids that are legitimately
// inapplicable for EVERY case of an OS family. Generated coverage
// cases (gen-matrix-cases.py) can't carry per-case envFail, so
// family-wide environment gaps live here and merge with any
// case-level envFail via envFailForCase.
//
// openwrt is a root-only busybox router (dropbear ssh, no user
// accounts, no sudo, minimal opkg, no systemd): the general-purpose
// userland/pkg/efi/cpu probes don't apply, and busybox uname reports
// a different machine string than glibc uname. Automation itself —
// boot + ssh + verify + reboot + seal — is what these cases prove.
var envFailByOS = map[string][]string{
	"openwrt": {
		"user-exists", "user-admin", "home-dir", "home-owner",
		"user-shell", "auth-perms", "procs", "pm-install",
		"pm-updates", "repos-opkg", "efi-vars", "cpu-arch",
		"net-dns6",
	},
	// cirros ships busybox wget whose build advertises
	// --no-check-certificate but has no working TLS backend — the
	// image carries no usable TLS client at all, a documented gap
	// "not fixable in provision" (see the hand-tuned cirros case).
	// net-selfname: cirros-init applies local-hostname from the
	// meta-data but never writes it into /etc/hosts (no
	// manage_etc_hosts equivalent — cirros-init is not cloud-init),
	// so any row whose profile hostname differs from the built-in
	// default "cirros" cannot self-resolve; the stock /etc/hosts
	// only names cirros. Also unfixable in provision: cirros-init
	// runs no user-data scripts that could repair it.
	// Family-level so generated coverage rows inherit it: they
	// cannot carry per-case envFail, which is exactly what this
	// registry exists for.
	"cirros": {"net-https", "net-selfname"},
	// Ubuntu desktop flavors share one platform fact: the stock
	// install ships ufw present-but-inactive (fw-active honestly
	// reports it) and qemu's rtc wakealarm dry-run fails even though
	// the kernel advertises mem — neither is fixable in provision
	// (the profile declares no firewall policy, and guest S3 in a
	// qemu VM is host-driven by design). First evidence: xubuntu
	// 24.04 real-boot run 20270102-090046 — 231/233 envchecks green
	// with the desktop session verified, exactly these two red.
	"ubuntu":        {"fw-active", "power-s3"},
	"xubuntu":       {"fw-active", "power-s3"},
	"kubuntu":       {"fw-active", "power-s3"},
	"lubuntu":       {"fw-active", "power-s3"},
	"ubuntu-mate":   {"fw-active", "power-s3"},
	"ubuntu-budgie": {"fw-active", "power-s3"},
	"ubuntustudio":  {"fw-active", "power-s3"},
	"edubuntu":      {"fw-active", "power-s3"},
	"ubuntukylin":   {"fw-active", "power-s3"},
	// Same ubuntu-family platform truths in the derivatives: mint
	// and zorin ship ufw inactive by design, and the qemu rtc
	// wakealarm dry-run fails host-side regardless of guest config.
	// mint reds power-freeze instead of power-s3 — the freeze vs mem
	// subset of /sys/power/state varies by kernel config, both are
	// the same host-driven evidence. Real-boot evidence: mint 22.1
	// (20270102-112806) and zorin 17 (20270102-120818), both with
	// the desktop session verified green on checks AND pixels.
	"linuxmint": {"fw-active", "power-freeze"},
	"zorin":     {"fw-active"},
}

// envFailByOSRelease scopes excuses to a release prefix of a family —
// the same contract as envFailByOS but for gaps that are properties
// of one ERA of the guest, not of the whole family. Generated rows
// cannot carry per-case envFail either, and prefix-scoping keeps the
// modern rows of the family fully gated: excusing these ids at
// family level would mask real regressions in cirros-0.6.x, which
// passes them all today.
//
// cirros-0.3.x (busybox v1.20.1 / kernel 3.x, 2014 era — every entry
// verified empirically against the sealed guest, session 13):
//   - virtio-bound: the pipeline attaches a virtio-serial device for
//     the qga channel; the 3.x-era kernel carries no binding
//     virtio_console driver, so device 0x0003 sits legitimately
//     driverless (net/blk bind fine — probe evidence "virtio1
//     device=0x0003"). Pre-qga-era guest: the console device is inert
//     infrastructure, exactly the class the skip-list already excuses
//     for rng/balloon/9p/gpu — but the probe's documented intent is
//     that console MUST bind in qga-era guests, so the gap is excused
//     here rather than weakening the probe for modern rows.
//   - disk-write, fs-free, boot-space: the root filesystem is 23.2MB
//     at 100% — growpart expands the partition to the disk but the
//     image ships no resize2fs at all, so the filesystem is
//     structurally immutable at its factory size. Unfixable even
//     manually in-guest, and cirros-init runs no user-data that could
//     repair it.
//   - disk-discard: lsblk -D reports DISC-MAX 0B — virtio-blk discard
//     simply does not exist in the 3.x-era kernel/virtio stack.
//   - net-dns6: busybox v1.20.1 nslookup has no query-type syntax at
//     all (usage: "nslookup [HOST] [SERVER]") — the tool cannot even
//     express an AAAA query, so the era offers no way to perform the
//     check regardless of network capability.
//   - auth-perms: the image ships /etc/passwd 664 (group-writable) —
//     a genuine hardening wart of the factory image, correctly
//     detected; provisioning has no channel to chmod it (cirros-init
//     runs no user-data).
var envFailByOSRelease = []struct {
	os, releasePrefix string
	ids               []string
}{
	{"cirros", "0.3.", []string{
		"virtio-bound", "disk-write", "fs-free", "boot-space",
		"disk-discard", "net-dns6", "auth-perms",
	}},
	// cirros 0.4/0.5 ship /etc/passwd mode 664 root:root in the
	// initrd (verified offline against the published images: 0.5.2
	// carries 664, 0.6.3 carries 644). Group-writable passwd is a
	// real CIS defect auth-perms must keep flagging where provision
	// can fix it — but cirros-init runs no user-data scripts, so
	// nothing in the pipeline can repair these images. Era-scoped:
	// 0.6.x fixed the mode upstream and stays fully gated.
	// cirros 0.4.x additionally cannot perform two more checks,
	// verified offline against the published 0.4.0 image:
	//   - net-dns6: the only resolver tool in the image is busybox
	//     v1.23.2 nslookup (no getent/host/drill — verified), and
	//     v1.23 usage is 'nslookup [HOST] [SERVER]' — it prints usage
	//     for -type=AAAA instead of querying. The era offers no way
	//     to express an AAAA query at all; busybox v1.29 (0.5.x)
	//     parses it fine, so the excuse stops at the era boundary.
	//   - disk-discard: the image boots kernel 4.4.0 (lib/modules)
	//     and virtio-blk discard support landed in kernel 4.19 — the
	//     driver structurally cannot expose DISC-MAX regardless of
	//     what qemu offers. 0.5.x boots 5.3 and passes.
	{"cirros", "0.4.", []string{"auth-perms", "net-dns6", "disk-discard"}},
	{"cirros", "0.5.", []string{"auth-perms"}},
}

// envFailForCase returns the envChecks ids excused for a case: its
// own envFail unioned with any family-level envFailByOS entries and
// the host-environment extras in QESPEC_PROVISION_ENVFAIL_EXTRA
// (comma-separated). The env var exists for gaps that are properties
// of the HOST the matrix runs on, not of any guest: e.g. CI runners
// are themselves cloud VMs, so nested KVM exposes a TSC the guest
// kernel marks unstable (clocksource) no matter which OS installs —
// excusing per-case would be wrong everywhere at once, yet the check
// stays meaningful on bare-metal-ish hosts and must not weaken.
func envFailForCase(tc provisionCase) []string {
	fam := append([]string{}, envFailByOS[tc.os]...)
	for _, r := range envFailByOSRelease {
		if tc.os == r.os && strings.HasPrefix(tc.release, r.releasePrefix) {
			fam = append(fam, r.ids...)
		}
	}
	for _, id := range strings.Split(os.Getenv("QESPEC_PROVISION_ENVFAIL_EXTRA"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			fam = append(fam, id)
		}
	}
	if len(tc.envFail) == 0 {
		return fam
	}
	if len(fam) == 0 {
		return tc.envFail
	}
	seen := make(map[string]bool, len(tc.envFail)+len(fam))
	out := make([]string, 0, len(tc.envFail)+len(fam))
	for _, id := range tc.envFail {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range fam {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// provisionedUnattended reports whether the case's contract requires a
// FULL unattended install — the machine must reach a loginable system
// over ssh AND seal the image. visual/appliance/selfCompletes cases cap
// at launch/boot-probe (no unattended install exists to prove), so they
// are never "verified automation" and must not enter the registry.
func provisionedUnattended(tc provisionCase) bool {
	ssh, seal := false, false
	for _, s := range tc.wantSteps {
		switch s {
		case "wait-ssh":
			ssh = true
		case "seal":
			seal = true
		}
	}
	return ssh && seal
}

// e2eLevel is the case's validation CEILING on the L0–L10 scale
// (E2E-001, vocabulary in qelib/provstatus.go): the deepest level its
// declared pipeline can evidence. L0 declared, L1 resolved, L2
// acquirable, L3 plannable, L4 launchable (PID/QMP/console), L5
// live/installer env reached, L6 install progress, L7 install
// completed, L8 clean reboot from installed disk, L9 guest
// operational (SSH/WinRM/QGA identity+function), L10 reproducible.
// The level is derived, never declared, so it cannot drift from
// wantSteps. Ceilings: visual ⇒ L4 (launch+boot-probe is the honest
// max without an op channel), appliance self-completes ⇒ L5 (the
// live env IS the product), live-clone install ⇒ ≥L8.
func (c provisionCase) e2eLevel() string {
	has := func(s string) bool { return slices.Contains(c.wantSteps, s) }
	switch {
	case c.interactive:
		return "L4"
	case has("verify") && has("seal"), has("wait-ssh"):
		return "L9"
	case has("launch-installed"):
		return "L8"
	case has("await-install"):
		return "L7"
	case c.selfCompletes:
		return "L5"
	case has("launch"):
		return "L4"
	default:
		return "L3"
	}
}

var provisionMatrixBase = []provisionCase{
	{
		name: "ubuntu-server", os: "ubuntu-server", release: "24.04",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 30, postReboot: true,
		// Secure Boot on: shim/grub are MS-signed, so the installed
		// guest proves real sb-state instead of tolerating it off.
		secureBoot: true,
		// All real passes now: secureboot on (sb-state), lvm layout,
		// leftover scrub (cfg-leftover), post-DNS sync wait
		// (clock-sync), upstream DNS repair (net-dns/net-https).
		// net-dns6 can't pass on this host: the upstream resolver
		// answers AAAA with NODATA (verified live) — an
		// infrastructure gap, not a guest defect. lockups only fails
		// on hard lockups or ≥3 stalls — transient host-load rcu
		// stalls don't trip it.
		// cfg-leftover: subiquity's own install diverges ucf-managed
		// /etc/default/grub (serial-console persistence), so the
		// curthooks system-upgrade leaves /etc/default/grub.ucf-dist.
		// Installer behavior, not provisioning debris — run 20261124
		// serial shows it produced during curthooks, before our
		// late-commands which only write grub.d/99-qp-console.cfg.
		envFail: []string{"net-dns6", "cfg-leftover"},
		notes:   "subiquity autoinstall via nocloud seed on extracted casper kernel",
	},
	{
		name: "ubuntu-desktop", os: "ubuntu", release: "24.04",
		wantProvide: "ubuntu-desktop-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		minRAM:      "6G", minDisk: "30G",
		installMin: 90, sshMin: 30, postReboot: true,
		notes: "flutter installer ends with a serial marker, not poweroff",
	},
	{
		name: "debian-netinst", os: "debian", release: "latest", edition: "netinst",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		// Verified live (KVM, 13.7 evidence): the host upstream
		// returns NODATA for AAAA (net-dns6 — infrastructure gap,
		// verified). The rest of its 7-fail battery were probe bugs
		// now fixed (sudo-less apt, non-root ldconfig, BSD-only
		// service -e) plus guest DNS repair (net-dns/net-https).
		envFail: []string{"net-dns6"},
		notes:   "d-i preseed over slirp; netinst pulls packages from mirrors",
	},
	{
		name: "debian-cloud", os: "debian-cloud", release: "latest", edition: "genericcloud",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"acquire-image", "prepare", "launch", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  30, sshMin: 20, postReboot: true,
		notes: "genericcloud qcow2 — no install boot, cloud-init only",
	},
	{
		name: "ubuntu-cloud", os: "ubuntu-cloud", release: "24.04",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "kvm qcow2 — cloud-init datasource seed",
	},
	{
		name: "fedora-server", os: "fedora", release: "44", edition: "Server",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "inst.ks fetched over slirp on extracted pxeboot kernel",
	},
	{
		name: "fedora-cloud", os: "fedora-cloud", release: "latest",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "GenericCloud qcow2 — cloud-init",
	},
	{
		name: "rockylinux", os: "rockylinux", release: "latest", edition: "minimal",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "anaconda; minimal edition still runs lorax pxeboot kernel",
	},
	{
		name: "alma-cloud", os: "alma-cloud", release: "latest",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "genericcloud qcow2 — cloud-init",
	},
	{
		name: "alpine", os: "alpine", release: "v3.22", edition: "virt",
		wantProvide: "alpine-unattended",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  45, sshMin: 20, postReboot: true,
		minRAM: "1G", minDisk: "8G",
		// Verified live (KVM, v3.22 run 053148): busybox wget has no
		// TLS stack (net-https — same gap as cirros), the virt
		// install ships no configured resolver (net-dns), and no
		// curl+ca-certificates land in the target (net-https real),
		// ntpd is enabled (clock-sync), and resolv.conf carries the
		// host upstream pinned immutable — all verified passes now.
		// v3.22 run 20261123 (KVM, guest shell): net-dns6 passes —
		// busybox resolver differs. Its fail=2 were check bugs:
		// busybox `pgrep -x` matches argv[0] not comm so openntpd
		// (argv0 /usr/sbin/ntpd -d) escaped clock-sync — now pidof —
		// and fstab-uuid flagged the stock /dev/usbdisk noauto line —
		// now exempt alongside optical media.
		notes: "unattended answers via kernel params; needs mkinitfs ≥3.19",
	},
	{
		name: "alpine-cloud", os: "alpine-cloud", release: "latest",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  20, sshMin: 15,
		notes: "alpine cloud image — cloud-init present",
	},
	{
		name: "kali", os: "kali", release: "current", edition: "netinst",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		envFail: []string{"fw-active"},
		notes: "kali is d-i — rolling mirror keys in the preseed; " +
			"pentest distro ships nft but no default host firewall policy",
	},
	{
		name: "opensuse", os: "opensuse", release: "15.6",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  120, sshMin: 30, postReboot: true, minDisk: "30G",
		notes: "autoyast= on cmdline; tumbleweed DVD is multi-GB",
	},
	{
		name: "archlinux", os: "archlinux", release: "latest",
		wantProvide: "arch-pacstrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 20, postReboot: true,
		notes: "serial-driven pacstrap — archiso root shell",
	},
	{
		name: "nixos", os: "nixos", release: "latest", edition: "minimal",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "serial-driven nixos-install with rendered configuration.nix",
	},
	{
		name: "guix", os: "guix", release: "latest",
		wantProvide: "guix-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  120, sshMin: 30, postReboot: true, minDisk: "24G",
		notes: "grub.cfg-parsed store paths; serial getty layout unverified on real ISO",
	},
	{
		name: "freebsd", os: "freebsd", release: "latest", edition: "disc1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "bsdinstall menu nav via serial escapes — menu order is a risk",
	},
	{
		name: "openbsd", os: "openbsd", release: "latest",
		wantProvide: "openbsd-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 20, postReboot: true,
		// Verified live (KVM, 8.0 evidence): crashes was a probe
		// false-positive — OpenBSD's stock /var/crash/{minfree,
		// bounds} are not dumps; the check now matches real
		// artifacts only (vmcore, *.core, *.crash, bsd.N, core.txt)
		// and the installed system's dmesg is verified clean.
		// net-dns6: the ISP intercepts AAAA — even 8.8.8.8/1.1.1.1
		// answer PTR but return empty AAAA (verified live), so no
		// reachable resolver serves it; honest infra gap.
		// Everything else is fixed for real: BSD-portable probes
		// (net-ipaddr ifconfig, disk-detect mount/sysctl, fstab-uuid
		// DUID spec, hosts-local POSIX classes), guest DNS repair +
		// /etc/hosts (net-dns/net-selfname), and pm-install targets
		// real packages (figlet/sl) — 'ed' is in the OpenBSD base
		// system, not a package.
		envFail: []string{"net-dns6"},
		notes:   "graphics=off drops kernel to com0; (A)utoinstall answer path",
	},
	{
		name: "netbsd", os: "netbsd", release: "latest",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 20, postReboot: true, minRAM: "2G",
		notes: "boot-com companion ISO; sysinst lettered menu nav is a risk",
	},
	{
		name: "void", os: "void", release: "latest", edition: "enterprise-glibc",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 20, postReboot: true,
		notes: "serial login root/voidlinux → xbps-install into /mnt; 20250401 ships enterprise-only",
	},
	{
		name: "gentoo", os: "gentoo", release: "latest", edition: "minimal",
		wantProvide: "gentoo-stage3",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  120, sshMin: 20, postReboot: true, minDisk: "24G",
		notes: "stage3+getbinpkg — kernel/initrd name guesses are a risk",
	},
	{
		name: "flatcar", os: "flatcar", release: "latest",
		wantProvide: "flatcar-ignition",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 20, postReboot: true,
		notes: "flatcar-install -i ignition.json over serial as core",
	},
	{
		name: "fedora-coreos", os: "fedora-coreos", release: "latest",
		wantProvide: "coreos-ignition",
		wantSteps:   []string{"launch", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  30, sshMin: 20, postReboot: true,
		notes: "qcow2 + fw_cfg ignition — no install boot at all",
	},
	{
		name: "opensuse-microos", os: "opensuse-microos", release: "latest",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"launch", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "OpenStack-Cloud qcow2 — only MicroOS variant with cloud-init",
	},
	{
		name: "devuan-netinst", os: "devuan", release: "daedalus", edition: "netinst",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "d-i preseed on the installer-iso netinstall image",
	},
	{
		name: "fedora-everything", os: "fedora", release: "44", edition: "Everything",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "Everything netinst + kickstart — anaconda path for non-Server",
	},
	{
		name: "qubes", os: "qubes", release: "latest",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 45, minRAM: "8G", minDisk: "40G",
		notes: "anaconda ks on the Qubes installer ISO",
	},
	{
		name: "linuxmint", os: "linuxmint", release: "22.1", edition: "cinnamon",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "casper+automatic-ubiquity; initrd name variants are a risk",
	},
	{
		name: "windows", os: "windows", release: "11", needsFw: "efi",
		wantProvide: "windows-autounattend",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 45, minRAM: "4G", minDisk: "64G", minFreeGB: 50,
		notes: "autounattend.iso on a second cdrom; TPM2+EFI required",
	},
	{
		name: "windows-server", os: "windows-server", release: "2022", needsFw: "efi",
		wantProvide: "windows-autounattend",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 45, minRAM: "4G", minDisk: "64G", minFreeGB: 50,
		notes: "same unattend path; ssh comes from provisioned openssh",
	},
	{
		name: "proxmox-ve", os: "proxmox-ve", release: "latest", needsFw: "efi",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  90, sshMin: 30, postReboot: true, minRAM: "4G", minDisk: "32G",
		notes: "prepare-iso embeds answer.toml + auto-installer-mode.toml; webhook completion",
	},
	{
		name: "macos", os: "macos", release: "sonoma",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  150, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "HMP-driven recoveryOS install — eraseDisk+startosinstall, " +
			"recovery detach, Setup Assistant skip via second recovery pass",
	},
	{
		name: "macos-golden-sequoia", os: "macos", release: "golden-sequoia",
		username:    "cocoon",
		wantProvide: "macos-golden",
		wantSteps:   []string{"bootstrap-ssh", "wait-ssh", "verify", "seal"},
		installMin:  20, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "pre-imaged SSH-ready golden qcow2 (cocoon-macos) — " +
			"cocoon/cocoon password bootstrap installs the run key, " +
			"then normal key-auth provision/verify/seal",
	},
	{
		name: "macos-golden-tahoe", os: "macos", release: "golden-tahoe",
		username:    "cocoon",
		wantProvide: "macos-golden",
		wantSteps:   []string{"bootstrap-ssh", "wait-ssh", "verify", "seal"},
		installMin:  20, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "cocoon-macos tahoe:26 golden — same lifecycle as sequoia; " +
			"first run downloads the ~15.5 GiB base into QE_BASE_CACHE",
	},
	{
		name: "macos-high-sierra", os: "macos", release: "high-sierra",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "first pre-Mojave vertical slice — Apple RecoveryImage 10.13 " +
			"via iMacPro1,1 OpenCore (OSX-KVM pinned fw), HMP-driven " +
			"recoveryOS install; verified media: CNKL chunklist + HFS+ catalog",
	},
	// --- full macos-recovery release matrix (Lion → Tahoe) -------------
	// Wizard-path releases (InstallAssistant GUI driven via HMP):
	// pre-Big-Sur recoveryOS + big-sur/monterey whose recoveryOS keeps
	// the GUI installer. IA-expand releases (ventura+): pkg-expanded
	// startosinstall. lion/mountainlion carry limOpenCoreOld — the
	// OpenCore+OVMF boot is unverified on 10.7/10.8.
	{
		name: "macos-sequoia", os: "macos", release: "sequoia",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  150, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "IA-expand path (InstallAssistant.pkg → startosinstall)",
	},
	{
		name: "macos-tahoe", os: "macos", release: "tahoe",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  150, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "IA-expand path; machine profile is a draft — verify " +
			"board-id/OpenCore against latest OSX-KVM",
	},
	{
		name: "macos-ventura", os: "macos", release: "ventura",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  150, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "IA-expand path; first modern recoveryOS nav",
	},
	{
		name: "macos-monterey", os: "macos", release: "monterey",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path — recoveryOS InstallAssistant GUI",
	},
	{
		name: "macos-big-sur", os: "macos", release: "big-sur",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path; first virtio-net release",
	},
	{
		name: "macos-catalina", os: "macos", release: "catalina",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path; APFS-era InstallESD payload",
	},
	{
		name: "macos-mojave", os: "macos", release: "mojave",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path",
	},
	{
		name: "macos-sierra", os: "macos", release: "sierra",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path; InstallESDDmg.pkg era",
	},
	{
		name: "macos-elcapitan", os: "macos", release: "elcapitan",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path — catalog name regression pin (was " +
			"routed to startosinstall before the name fix)",
	},
	{
		name: "macos-yosemite", os: "macos", release: "yosemite",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path; bare InstallESD.dmg era",
	},
	{
		name: "macos-mavericks", os: "macos", release: "mavericks",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path; bare InstallESD.dmg era",
	},
	{
		name: "macos-mountainlion", os: "macos", release: "mountainlion",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path — catalog name regression pin; " +
			"limOpenCoreOld: OpenCore boot on 10.8 unverified",
	},
	{
		name: "macos-lion", os: "macos", release: "lion",
		wantProvide: "macos-recovery",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  180, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "wizard path; limOpenCoreOld + limPreSSE41 — boot under " +
			"OpenCore+OVMF unverified, may need legacy BIOS/Clover",
	},
	// --- remaining windows releases (windows-autounattend) -------------
	{
		name: "windows-10", os: "windows", release: "10", needsFw: "efi",
		wantProvide: "windows-autounattend",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 45, minRAM: "4G", minDisk: "64G", minFreeGB: 50,
		notes: "same unattend path as win11; w10 virtio drivers",
	},
	{
		name: "windows-server-2025", os: "windows-server", release: "2025", needsFw: "efi",
		wantProvide: "windows-autounattend",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 45, minRAM: "4G", minDisk: "64G", minFreeGB: 50,
		notes: "w2k25 drivers; Datacenter eval image index 4",
	},
	{
		name: "windows-server-2019", os: "windows-server", release: "2019", needsFw: "efi",
		wantProvide: "windows-autounattend",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 45, minRAM: "4G", minDisk: "64G", minFreeGB: 50,
		notes: "w2k19 drivers; Standard GVLK key",
	},
	{
		name: "windows-server-2016", os: "windows-server", release: "2016", needsFw: "efi",
		wantProvide: "windows-autounattend",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 45, minRAM: "4G", minDisk: "64G", minFreeGB: 50,
		notes: "w2k16 drivers; Standard GVLK key — oldest server eval, " +
			"slower OOBE",
	},
	{
		name: "centos-stream-cloud", os: "centos-stream-cloud", release: "latest",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "genericcloud qcow2 — cloud-init",
	},
	{
		name: "rocky-cloud", os: "rocky-cloud", release: "latest",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "genericcloud qcow2 — cloud-init",
	},
	{
		name: "opensuse-cloud", os: "opensuse-cloud", release: "tumbleweed",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "JeOS qcow2 ships cloud-init",
	},
	{
		name: "arch-cloud", os: "arch-cloud", release: "latest",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "arch cloud image ships cloud-init",
	},
	{
		name: "amazonlinux", os: "amazonlinux", release: "latest",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "AL2023 kvm image — cloud-init",
	},
	{
		name: "cirros", os: "cirros", release: "latest", username: "cirros",
		wantProvide: "nocloud-image",
		wantSteps:   []string{"wait-ssh", "verify", "seal"},
		installMin:  15, sshMin: 10, minRAM: "512M", minDisk: "1G",
		// Verified live (KVM, 0.6.3): net-https — busybox wget's
		// help advertises --no-check-certificate but the build has
		// no working TLS backend (spider fails on every URL); the
		// image ships no usable TLS client — real gap, not fixable
		// in provision. fstab-uuid passes (run 20261124, rc=0).
		// net-dns itself is a real pass via the DNS repair.
		envFail: []string{"net-https"},
		notes:   "tiny (~20MB) — the cheapest full-pipeline e2e; cirros ssh user",
	},

	// --- remaining d-i family ------------------------------------------
	{
		name: "debian-edu", os: "debian-edu", release: "latest",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  150, sshMin: 30,
		notes: "edu metapackage question is preseeded — huge package set, needs >90m on slow mirrors",
	},
	{
		name: "trisquel", os: "trisquel", release: "12.0", edition: "netinst",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "netinst ISO runs d-i; trisquel mirror keys — DE editions are live",
	},

	// --- remaining RHEL-family anaconda (kickstart) ---------------------
	{
		name: "alma", os: "alma", release: "latest", edition: "dvd",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "dvd edition → cdrom kickstart source",
	},
	{
		name: "centos-stream", os: "centos-stream", release: "latest", edition: "dvd1",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "dvd1 → cdrom source",
	},
	{
		name: "centos", os: "centos", release: "8.5.2111",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "legacy release — vault mirrors may need %pre tweaks",
	},
	{
		name: "oraclelinux", os: "oraclelinux", release: "latest",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "anaconda via yum.oracle.com ISO",
	},
	{
		name: "tencentos", os: "tencentos", release: "latest", edition: "minimal",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "tencent anaconda; mirrors on Tencent CDN",
	},
	{
		name: "anolis", os: "anolis", release: "latest", edition: "minimal",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "openanolis anaconda fork",
	},
	{
		name: "eurolinux", os: "eurolinux", release: "latest", edition: "minimal",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "RHEL clone — anaconda",
	},
	{
		name: "opencloudos", os: "opencloudos", release: "latest", edition: "minimal",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "Tencent/Intel community RHEL derivative",
	},
	{
		name: "openeuler", os: "openeuler", release: "latest", edition: "netinst",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30,
		notes: "openEuler's anaconda fork — inst.ks support unverified on real ISO",
	},
	{
		name: "springdale", os: "springdale", release: "latest",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "Princeton RHEL rebuild",
	},
	{
		name: "nethserver", os: "nethserver", release: "latest",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "25G",
		notes: "appliance anaconda; post-install is a specialized image",
	},
	{
		name: "ovirt-node", os: "ovirt-node", release: "latest", edition: "el9",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30,
		notes: "oVirt node appliance — product ks extensions are a risk",
	},
	{
		name: "koozali", os: "koozali", release: "latest", edition: "standard",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "25G",
		notes: "SME Server — CentOS anaconda with product hooks",
	},
	{
		name: "ultramarine", os: "ultramarine", release: "latest",
		wantProvide: "ultramarine-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  90, sshMin: 30, postReboot: true, minDisk: "25G",
		notes: "scrape prefers -anaconda ISOs; readymade variants skipped",
	},

	// --- remaining autoyast ---------------------------------------------
	{
		name: "opensuse-slowroll", os: "opensuse-slowroll", release: "latest",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "slowroll DVD — same autoyast mechanism as tumbleweed",
	},

	// --- remaining serial-driven installers -----------------------------
	{
		name: "parabola", os: "parabola", release: "latest",
		wantProvide: "arch-pacstrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "archiso twin — pacstrap pulls libre repos",
	},
	{
		name: "slackware", os: "slackware", release: "latest",
		wantProvide: "slackware-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  120, sshMin: 20, postReboot: true, minRAM: "2G",
		notes: "serial root shell → installpkg all series; hugesmp.s kernel arg",
	},
	{
		name: "artixlinux", os: "artixlinux", release: "latest", edition: "base-openrc",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 20, postReboot: true,
		notes: "basestrap over serial; ISO boot-file layout is the risk",
	},
	{
		name: "photonos", os: "photonos", release: "5.0",
		wantProvide: "photon-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  90, sshMin: 20, postReboot: true,
		notes: "JSON ks= over seed HTTP; completes via /done webhook (installer reboots)",
	},
	{
		name: "solus", os: "solus", release: "4.4", edition: "Budgie",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "dracut dmsquash-live clone; init=/bin/sh PID1 shell, clr-boot-manager/grub",
	},
	{
		name: "calculate-linux", os: "calculate-linux", release: "latest",
		wantProvide: "calculate-clinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  120, sshMin: 20, postReboot: true, minDisk: "25G",
		notes: "cl-install -d/--disk documented non-interactive",
	},

	// --- remaining ubiquity ---------------------------------------------
	{
		name: "zorin", os: "zorin", release: "17", edition: "core64",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "zorin's ubiquity fork — same automatic-ubiquity path",
	},
	{
		name: "ubuntucinnamon", os: "ubuntucinnamon", release: "latest",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "cinnamon kept ubiquity past the flutter migration",
	},
	{
		name: "xubuntu-legacy", os: "xubuntu", release: "22.04.5",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "release-gated: ≤23.04 still ships ubiquity",
	},
	{
		name: "ubuntu-mate-legacy", os: "ubuntu-mate", release: "22.04.5",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "release-gated: ≤23.04 still ships ubiquity",
	},
	{
		name: "bodhi", os: "bodhi", release: "latest", edition: "standard",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "Moksha on Ubuntu LTS — ubiquity",
	},

	// --- remaining proxmox appliances -----------------------------------
	{
		name: "proxmox-backup-server", os: "proxmox-backup-server", release: "latest",
		needsFw:     "efi",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "same answer.toml + webhook flow as pve",
	},
	{
		name: "proxmox-mail-gateway", os: "proxmox-mail-gateway", release: "latest",
		needsFw:     "efi",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "same answer.toml + webhook flow as pve",
	},
	{
		name: "proxmox-datacenter-manager", os: "proxmox-datacenter-manager",
		release:     "latest",
		needsFw:     "efi",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "alpha-stage appliance — answer.toml schema may drift",
	},

	// --- ubiquity family: Ubuntu/Mint-derived respins that never
	// shipped the flutter installer ---
	{
		name: "linuxlite", os: "linuxlite", release: "7.6",
		wantProvide: "casper-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  90, sshMin: 30, postReboot: true, minDisk: "20G",
		notes: "Lite 7 ships Calamares on casper live media — ubiquity is gone; " +
			"squashfs clone like lubuntu",
	},
	{
		name: "backbox", os: "backbox", release: "9",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "Ubuntu-based pentest respin on ubiquity",
	},
	{
		name: "mythbuntu", os: "mythbuntu", release: "16.04",
		wantProvide: "casper-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "frozen at 16.04 — ubiquity hangs headless; squashfs clone",
	},
	{
		name: "hamonikr", os: "hamonikr", release: "7.0", edition: "lts",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "Linux Mint-based Korean respin — mint's ubiquity",
	},
	{
		name: "ubuntukylin-legacy", os: "ubuntukylin", release: "20.04.6",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "release-gate legacy side — all catalog releases are ≤20.04",
	},
	{
		name: "ubuntukylin-current", os: "ubuntukylin", release: "24.04",
		wantProvide: "ubuntu-desktop-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "6G", minDisk: "30G",
		notes: "release-gate modern side — kylin migrated with xubuntu/mate",
	},
	{
		name: "ubuntu-budgie-legacy", os: "ubuntu-budgie", release: "22.04.5",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "release-gate legacy side — ≤23.04 still ships ubiquity",
	},
	{
		name: "ubuntu-budgie-current", os: "ubuntu-budgie", release: "24.04",
		wantProvide: "ubuntu-desktop-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "6G", minDisk: "30G",
		notes: "release-gate modern side — flutter/subiquity from 23.10",
	},
	{
		name: "ubuntustudio-current", os: "ubuntustudio", release: "24.04",
		wantProvide: "ubuntu-desktop-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "6G", minDisk: "30G",
		notes: "release-gate modern side — flutter from 23.10; 20.10–23.04 was Calamares (visual)",
	},
	{
		name: "kubuntu-legacy", os: "kubuntu", release: "22.04.5",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "ubiquity through 23.10 — ≥24.04 is Calamares (visual)",
	},
	{
		name: "ubuntu-mate-current", os: "ubuntu-mate", release: "24.04",
		wantProvide: "ubuntu-desktop-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "6G", minDisk: "30G",
		notes: "release-gate modern side — flutter/subiquity from 23.10",
	},
	{
		name: "xubuntu-current", os: "xubuntu", release: "24.04",
		wantProvide: "ubuntu-desktop-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "6G", minDisk: "30G",
		notes: "release-gate modern side — flutter/subiquity from 23.10",
	},
	{
		name: "ubuntustudio-legacy", os: "ubuntustudio", release: "20.04",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "Xfce-era ubiquity ≤20.04 — 20.10–23.04 was Calamares (visual)",
	},
	{
		name: "edubuntu", os: "edubuntu", release: "24.04",
		wantProvide: "ubuntu-desktop-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "6G", minDisk: "30G",
		notes: "all catalog releases ≥24.04 — shared flutter installer",
	},

	// --- anaconda family: Fedora/CentOS-derived ISOs ---
	{
		name: "nobara", os: "nobara", release: "44", edition: "Official",
		wantProvide: "live-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  90, sshMin: 30, postReboot: true, minRAM: "6G", minDisk: "30G",
		notes: "gaming-fedora live image — anaconda never shipped; squashfs clone",
	},
	{
		name: "risios", os: "risios", release: "latest",
		wantProvide: "ultramarine-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "30G",
		notes: "Fedora remix with anaconda",
	},
	{
		name: "securityonion", os: "securityonion", release: "latest",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 45, minRAM: "8G", minDisk: "100G", minFreeGB: 60,
		notes: "Oracle-Linux anaconda base — SO services belong to provision",
	},
	{
		name: "freepbx", os: "freepbx", release: "17",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30,
		notes: "PBX17 is SNGDEB (Sangoma Debian 12) — d-i preseed; " +
			"15/16 stayed CentOS-anaconda",
	},
	{
		name: "elastix", os: "elastix", release: "latest",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "download is debian-amd64-netinst renamed — d-i gives the " +
			"Debian base; the elastix stack is a post-install layer",
	},
	{
		name: "issabel", os: "issabel", release: "latest",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "CentOS7-era anaconda (Elastix fork)",
	},
	{
		name: "fedoracore", os: "fedoracore", release: "6",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  45, sshMin: 30,
		notes: "legacy Fedora Core — anaconda predates RHEL5, pxeboot " +
			"layout present but oldest ks dialect",
	},

	// --- debian-installer family ---
	{
		name: "parrotsec", os: "parrotsec", release: "7.4", edition: "security",
		wantProvide: "parrot-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  90, sshMin: 30, postReboot: true, minDisk: "40G",
		notes: "Calamares live ISO — squashfs-clone over serial (no unattended installer)",
	},
	{
		name: "lubuntu-2404", os: "lubuntu", release: "24.04",
		wantProvide: "casper-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "16G",
		notes: "casper+Calamares live — squashfs clone over serial; " +
			"desktop squashfs lacks sshd, provider installs it via user-net",
	},
	{
		name: "canaima", os: "canaima", release: "9.0", edition: "gnome",
		wantProvide: "live-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "canaima 9 moved to Fedora live media (no d-i — 8.4 keeps preseed) — squashfs clone",
	},
	{
		name: "bosslinux", os: "bosslinux", release: "8.0",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "CDAC's Debian derivative — d-i",
	},
	{
		name: "openmediavault", os: "openmediavault", release: "8.3.1",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "d-i ISO whose baked preseed we override — OMV packages " +
			"belong to the provision stage",
	},
	{
		name: "yunohost", os: "yunohost", release: "latest",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "same shape as OMV — Debian base + yunohost layer via provision",
	},
	{
		name: "turnkeylinux", os: "turnkeylinux", release: "18.1", edition: "core",
		wantProvide: "turnkey-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 30, postReboot: true,
		notes: "di-live has no unattended mode — squashfs clone + grub-pc",
	},
	{
		name: "turnkey", os: "turnkey", release: "latest", edition: "core",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "upstream twin of turnkeylinux",
	},

	// --- freebsd family ---
	{
		name: "hardenedbsd", os: "hardenedbsd", release: "14-stable",
		wantProvide: "hardenedbsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 30, postReboot: true,
		notes: "loader single-user → gpart/tar dist-set install",
	},

	// --- elemental datasource family ---
	{
		name: "harvester", os: "harvester", release: "latest",
		wantProvide: "harvester-configurl",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 30, postReboot: true, minRAM: "5G", minDisk: "170G", minFreeGB: 80,
		notes: "mode=install hypervisor-only (no VIP/cluster); " +
			"persistent partition is hardcoded >=150Gi so the disk can't " +
			"shrink below ~170G; installer writes tens of GB — gated on " +
			"host free space; 5G (skipchecks bypasses the 8G floor)",
	},
	{
		name: "kairos", os: "kairos", release: "latest",
		wantProvide: "kairos-configurl",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  45, sshMin: 30, postReboot: true,
		notes: "config_url datasource → agent AutoInstall; hadron " +
			"core ships sshd disabled — enabled by a boot stage",
	},

	// --- network-OS serial drivers ---
	{
		name: "vyos", os: "vyos", release: "latest",
		wantProvide: "vyos-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  30, sshMin: 15, postReboot: true,
		notes: "install-image dialog driven over serial; prompt order " +
			"varies between rolling builds",
	},
	{
		name: "openwrt", os: "openwrt", release: "latest",
		wantProvide: "openwrt-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  20, sshMin: 15, postReboot: true,
		// Router OS is root-only over dropbear — no provisioned user
		// account, no sudo, busybox lacks stat(1), and opkg is a minimal
		// build. envFail for the whole family lives in envFailByOS so
		// the generated openwrt-* coverage cases inherit it too.
		notes: "raw image — x86 build enables ttyS0; first-boot script " +
			"does uci/dropbear then powers off; envFail = root-only " +
			"busybox router lacks general-purpose userland",
	},
	{
		name: "mikrotik-chr", os: "mikrotik-chr", release: "latest",
		wantProvide: "routeros-chr",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  20, sshMin: 15,
		// RouterOS has no POSIX shell but its own CLI over ssh —
		// family "routeros" runs a native battery (each check prints
		// its own @@PROBE marker via :put), same evidence contract.
		// fw-active passes since inst.rsc provisions a baseline
		// input ruleset (run 20261124: rc=0, 40/40 complete).
		envNA: false,
		notes: "first-login dialog (license/password) varies across " +
			"RouterOS releases",
	},
	// --- turnkeylinux app SKUs (edition = payload, provider proven on core) ---
	{
		name: "turnkeylinux-wordpress", os: "turnkeylinux", release: "19.0", edition: "wordpress",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 30, postReboot: true,
		notes: "19.x routes to turnkey-live (tkl-installer --unattended); " +
			"same squashfs-clone mechanism as core, app payload differs",
	},
	{
		name: "turnkeylinux-nextcloud", os: "turnkeylinux", release: "19.0", edition: "nextcloud",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30, minRAM: "8G", minDisk: "30G",
		notes: "nextcloud SKU — heavier php/mysql stack than core",
	},
	{
		name: "turnkeylinux-gitlab", os: "turnkeylinux", release: "19.0", edition: "gitlab",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "8G", minDisk: "40G",
		notes: "gitlab SKU — omnibus rails stack, heaviest turnkey app",
	},
	{
		name: "turnkeylinux-gitea", os: "turnkeylinux", release: "19.0", edition: "gitea",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "gitea SKU — lightweight go git forge",
	},
	{
		name: "turnkeylinux-mediawiki", os: "turnkeylinux", release: "19.0", edition: "mediawiki",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "mediawiki SKU — php+mysql LAMP variant",
	},
	{
		name: "turnkeylinux-owncloud", os: "turnkeylinux", release: "19.0", edition: "owncloud",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30, minRAM: "8G", minDisk: "30G",
		notes: "owncloud SKU — php stack, file-sync workload",
	},
	{
		name: "turnkeylinux-mattermost", os: "turnkeylinux", release: "19.0", edition: "mattermost",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "mattermost SKU — go chat server + postgres",
	},
	{
		name: "turnkeylinux-matomo", os: "turnkeylinux", release: "19.0", edition: "matomo",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "matomo SKU — php analytics stack",
	},
	{
		name: "turnkeylinux-wordpress-18", os: "turnkeylinux", release: "18.2", edition: "wordpress",
		wantProvide: "turnkey-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "18.x routes to turnkey-clone — covers the clone path on an app SKU",
	},
	{
		name: "turnkeylinux-nextcloud-18", os: "turnkeylinux", release: "18.1", edition: "nextcloud",
		wantProvide: "turnkey-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30, minRAM: "8G", minDisk: "30G",
		notes: "18.x clone path on a heavier SKU",
	},
	{
		name: "turnkey-wordpress", os: "turnkey", release: "latest", edition: "wordpress",
		wantProvide: "turnkey-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "turnkey twin of turnkeylinux — upstream SKU namespace",
	},
	// --- anaconda-kickstart edition variants (provider proven on dvd/minimal) ---
	{
		name: "alma-minimal", os: "alma", release: "latest", edition: "minimal",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  45, sshMin: 20, minDisk: "10G", postReboot: true,
		notes: "minimal netinstall — no DE, fastest anaconda path",
	},
	{
		name: "rockylinux-dvd", os: "rockylinux", release: "latest", edition: "dvd",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "full DVD spin vs the minimal case already covered",
	},
	{
		name: "centos-stream-boot", os: "centos-stream", release: "latest", edition: "boot",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "boot ISO netinstalls from mirror — different payload than dvd1",
	},
	{
		name: "xcp-ng", os: "xcp-ng", release: "8.3",
		wantProvide: "visual",
		wantSteps:   []string{"launch"},
		installMin:  10, interactive: true, minDisk: "40G", minRAM: "8G",
		// VISTA-048: Xen multiboot2 installer — dom0 kernel+initramfs
		// boot standalone but the TUI needs the Xen xc interface and
		// the installed dom0 needs the hypervisor; no unattended
		// provider exists under QEMU/KVM without nested virt.
		notes: "Citrix hypervisor — Xen multiboot2; visual-only until a " +
			"nested-virt-gated provider exists (pinned release, no latest alias)",
	},
	{
		name: "openeuler-everything", os: "openeuler", release: "latest", edition: "everything",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "30G",
		notes: "everything spin — full package set, longest anaconda install",
	},
	{
		name: "tencentos-everything", os: "tencentos", release: "latest", edition: "everything",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "30G",
		notes: "everything spin vs minimal already covered",
	},
	{
		name: "nobara-steam-htpc", os: "nobara", release: "44", edition: "Steam-HTPC",
		wantProvide: "live-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "40G", minRAM: "8G",
		notes: "gaming HTPC spin — large live payload to clone",
	},
	{
		name: "koozali-netinstall", os: "koozali", release: "latest", edition: "netinstall",
		wantProvide: "anaconda-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "netinstall ISO vs standard DVD already covered",
	},
	// --- provider-variant coverage on proven mechanisms ---
	{
		name: "kali-purple", os: "kali", release: "current", edition: "purple",
		wantProvide: "debian-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "purple (stealth) live-build flavour — same d-i path as netinst",
	},
	{
		name: "canaima-xfce", os: "canaima", release: "9.0", edition: "xfce",
		wantProvide: "live-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "xfce spin — Fedora live squashfs clone like the gnome case",
	},
	{
		name: "ubuntu-unity", os: "ubuntu-unity", release: "24.04",
		wantProvide: "casper-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "Unity flavour live ISO — squashfs clone like lubuntu",
	},
	{
		name: "solus-plasma", os: "solus", release: "4.4", edition: "Plasma",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G", postReboot: true,
		notes: "Plasma spin vs Budgie already covered — same clone mechanism",
	},
	{
		name: "void-xfce", os: "void", release: "20250202", edition: "xfce-glibc",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "xfce variant of the glibc builder ISO already covered",
	},
	{
		name: "freebsd-dvd1", os: "freebsd", release: "latest", edition: "dvd1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G", postReboot: true,
		notes: "dvd1 full installer vs disc1 netinst already covered",
	},
	{
		name: "parrotsec-home", os: "parrotsec", release: "7.4", edition: "home",
		wantProvide: "parrot-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "40G",
		notes: "home (desktop) flavour vs security already covered",
	},
	{
		name: "debian-cloud-nocloud", os: "debian-cloud", release: "latest", edition: "nocloud",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  15, sshMin: 0, minFreeGB: 4, selfCompletes: true,
		notes: "nocloud qcow2 ships neither cloud-init nor sshd by upstream design — evidence is download+launch+boot-probe",
	},
	{
		name: "zorin-lite64", os: "zorin", release: "18", edition: "lite64",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "lite flavour on newer release vs core64@17 already covered",
	},
	{
		name: "linuxmint-xfce", os: "linuxmint", release: "22.2", edition: "xfce",
		wantProvide: "ubiquity-preseed",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G", postReboot: true,
		notes: "xfce spin vs cinnamon already covered — same ubiquity path",
	},
	{
		name: "artixlinux-base-runit", os: "artixlinux", release: "latest", edition: "base-runit",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "runit variant vs base-openrc already covered",
	},
	{
		name: "nixos-graphical", os: "nixos", release: "latest", edition: "graphical",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "guest-reboot", "await-reboot", "verify-post", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G", minRAM: "4G", postReboot: true,
		notes: "graphical ISO vs minimal already covered — same serial install path",
	},
	// --- launch-ended shapes ------------------------------------------
	{
		name: "dietpi", os: "dietpi", release: "bookworm", edition: "bios",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  10, minFreeGB: 12, selfCompletes: true,
		notes: "raw appliance — the image IS the installed system; run " +
			"completes at launch (selfCompleter, interactive=false)",
	},
	{
		name: "reactos", os: "reactos", release: "latest",
		wantProvide: "visual",
		wantSteps:   []string{"launch"},
		installMin:  10, interactive: true,
		notes: "zip bootcd — nothing in the catalog maps it, so the " +
			"visual fallback launches it for a manual install",
	},
	// --- appliance-image: prebuilt images, evidence = download+launch ---
	{
		name: "dietpi-uefi", os: "dietpi", release: "bookworm", edition: "uefi",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  15, minFreeGB: 4, selfCompletes: true,
		notes: "UEFI raw image — bios edition already covered; same " +
			"self-completing path, different boot firmware",
	},
	{
		name: "ubuntu-core-24", os: "ubuntu-core", release: "24",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  15, minFreeGB: 3, selfCompletes: true,
		notes: "Ubuntu Core raw image — snap-based appliance, qcow2/raw path",
	},
	{
		name: "postmarketos-phosh", os: "postmarketos", release: "latest", edition: "phosh",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  20, minFreeGB: 4, selfCompletes: true,
		notes: "postmarketOS phosh raw image — mobile Linux on x86",
	},
	{
		name: "libreelec-12", os: "libreelec", release: "12.2.1",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  10, minFreeGB: 2, selfCompletes: true,
		notes: "LibreELEC media-centre raw image — smallest appliance sample",
	},
	{
		name: "zimaos", os: "zimaos", release: "latest",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  15, minFreeGB: 3, selfCompletes: true,
		notes: "ZimaOS home-server raw image",
	},
	{
		name: "easyos-5.9", os: "easyos", release: "5.9",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  20, minFreeGB: 6, selfCompletes: true,
		notes: "EasyOS raw image — larger appliance payload",
	},
	{
		name: "haos", os: "haos", release: "latest",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  20, minFreeGB: 5, selfCompletes: true,
		notes: "Home Assistant OS ova — exercises the ova image-type path",
	},
	{
		name: "kicksecure", os: "kicksecure", release: "latest",
		wantProvide: "appliance-image",
		wantSteps:   []string{"launch"},
		installMin:  20, minFreeGB: 8, selfCompletes: true,
		notes: "Kicksecure qcow2 — hardened Debian appliance, qcow2 path",
	},
	// --- visual: representative sample of the manual-install bucket ---
	{
		name: "mxlinux-xfce", os: "mxlinux", release: "latest", edition: "Xfce",
		wantProvide: "live-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "antiX-family live ISO — merged-root squashfs clone",
	},
	{
		name: "deepin", os: "deepin", release: "25.2.0",
		wantProvide: "live-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		// deepin 25 documents 8GB RAM / 64GB disk minimums — "less
		// leads to installation failure" per the official guide, and
		// quickget's own conf quirk forces disk_size="64G" for the
		// same reason. The squashfs clone writes ~18GB+ before apt
		// even starts (sweep-observed), so the earlier 4G/25G row
		// could never have passed regardless of provider correctness.
		installMin: 150, sshMin: 30, minRAM: "8G", minDisk: "64G", minFreeGB: 40,
		notes: "deepin desktop live — squashfs clone, no GUI installer",
	},
	{
		name: "garuda-xfce", os: "garuda", release: "latest", edition: "xfce",
		wantProvide: "live-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "Garuda xfce — archiso merged-root clone",
	},
	{
		name: "tails", os: "tails", release: "stable",
		wantProvide: "visual",
		wantSteps:   []string{"launch"},
		installMin:  45, interactive: true, minFreeGB: 8,
		notes: "Tails amnesic live ISO — install defeats its design; launch only",
	},
	{
		name: "finnix", os: "finnix", release: "latest",
		wantProvide: "live-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30, minRAM: "4G",
		notes: "Finnix debian-live media — squashfs clone",
	},
	{
		name: "caine", os: "caine", release: "14.0",
		wantProvide: "casper-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "CAINE forensics — ubuntu casper live, squashfs clone",
	},
	{
		name: "gentoo-livegui", os: "gentoo", release: "latest", edition: "livegui",
		wantProvide: "live-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "30G",
		notes: "livegui DVD — clone the live rootfs; stage3 flow stays " +
			"minimal-ISO-only (regression pin, was visual)",
	},
}

// provisionMatrix is the full campaign queue: the hand-tuned base
// cases plus the catalog-coverage expansion generated into
// e2e_provision_matrix_extra_test.go (provisionMatrixExtra).
var provisionMatrix = slices.Concat(provisionMatrixBase, provisionMatrixExtra)

// ---------- always-on, offline: the matrix must resolve ----------

func TestProvisionPlanMatrix(t *testing.T) {
	bin := Bin(t, "quickprovision")
	for _, tc := range provisionMatrix {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			prof := writeProvisionProfile(t, tc)
			r := RunArgv(t, bin, nil, "plan", "--profile", prof)
			env := r.Envelope(t)
			if ok, _ := env["success"].(bool); !ok {
				t.Fatalf("plan failed: %s", r.Stdout)
			}
			data, _ := env["data"].(map[string]any)
			if got := data["provider"]; got != tc.wantProvide {
				t.Fatalf("provider=%v want %s", got, tc.wantProvide)
			}
			steps, _ := data["steps"].([]any)
			var ids []string
			for _, s := range steps {
				ids = append(ids, fmt.Sprint(s))
			}
			assertStepSubset(t, ids, tc.wantSteps)
			// selfCompletes shares the interactive shape (base+launch)
			// while keeping interactive=false in the plan data.
			assertPipelineShape(t, ids, tc.interactive || tc.selfCompletes, tc.postReboot)
			if got, _ := data["interactive"].(bool); got != tc.interactive {
				t.Fatalf("interactive=%v want %v", got, tc.interactive)
			}
		})
	}
}

// TestProvisionMatrixVariants — the "boots with zero configuration"
// guarantee. Every matrix case must be an AVAILABLE catalog variant:
// `quickget --variants <os>` declares (release × edition × arch) cells
// with an availability flag — if a case's cell is missing or marked
// unavailable, the pipeline can never download the artifact and the
// VM can never boot. Plan already proves the provider+launch wiring;
// this proves the downloadable cell itself exists.
func TestProvisionMatrixVariants(t *testing.T) {
	bin := Bin(t, "quickget")
	type cell struct{ rel, ed, arch string }
	variantsOf := func(t *testing.T, os_, rel string) map[cell]bool {
		rows := catalogVariants(t, bin, os_, rel)
		m := map[cell]bool{}
		for _, v := range rows {
			if v.Available {
				m[cell{v.Release, v.Edition, v.Arch}] = true
			}
		}
		return m
	}
	exceptions := loadExceptions(t)
	for _, tc := range provisionMatrix {
		tc := tc
		t.Run("variant/"+tc.name, func(t *testing.T) {
			arch := tc.arch
			if arch == "" {
				arch = "amd64"
			}
			// A case inside an excepted scope is the declared
			// representative sample of that exception — its cell
			// needn't be a literal catalog variant.
			for _, e := range exceptions {
				if e.matchCell(tc.os, canonRel(tc.release),
					tc.edition, arch) {
					return
				}
			}
			m := variantsOf(t, tc.os, "")
			// Scrape entries with no declared releases emit an empty
			// matrix for "all releases" — probe at the pinned release
			// so its variants materialise.
			if len(m) == 0 {
				m = variantsOf(t, tc.os, tc.release)
			}
			// Editionless entries carry ed="" in every variant —
			// the case's edition is a label, not a catalog cell
			// (alpine's "virt").
			ed := tc.edition
			haveEd := false
			for c := range m {
				if c.ed != "" {
					haveEd = true
					break
				}
			}
			if !haveEd {
				ed = ""
			}
			if m[cell{tc.release, ed, arch}] {
				return
			}
			// "latest" is an alias — the variant matrix carries the
			// concrete release; accept any available (ed, arch) cell.
			if tc.release == "" || tc.release == "latest" {
				for c := range m {
					if c.ed == ed && c.arch == arch {
						return
					}
				}
			}
			t.Errorf("%s %s/%s/%s not an available variant (cells: %d)",
				tc.os, tc.release, tc.edition, arch, len(m))
		})
	}
}

// assertStepSubset requires want to appear in got in order.
func assertStepsPresent(got, want []string) bool {
	i := 0
	for _, g := range got {
		if i < len(want) && g == want[i] {
			i++
		}
	}
	return i == len(want)
}

func assertStepSubset(t *testing.T, got, want []string) {
	t.Helper()
	if !assertStepsPresent(got, want) {
		t.Fatalf("steps %v missing ordered subset %v", got, want)
	}
}

// pipelineShapeViolation returns "" when ids is exactly a declared
// pipeline shape, else a description of the deviation. The shapes are
// the closed contract planSteps declares: base(3) + middle + tail(5),
// middle ∈ {[launch], second-boot quad}, interactive = base+launch.
// dedupeResumedSteps collapses the duplicate steps a resume-retry
// merge produces: the resume rewinds to a boundary (say launch-install)
// and re-executes from there, so the merged first+resume history carries
// those steps twice — once per physical attempt. The LAST occurrence is
// the authoritative execution; the shape contract applies to the logical
// pipeline. Only invoked on merged retry histories — a duplicate in a
// single-attempt run is a real pipeline bug and must keep failing the
// shape check. Proven necessary on the ubuntu-desktop real-boot run
// 20270102-135108: the flutter installer crashed flaky on attempt one,
// the retry completed end-to-end green, and the step validator still
// failed the case on [launch-install launch-install ...].
func dedupeResumedSteps(ids []string) []string {
	last := map[string]int{}
	for i, s := range ids {
		last[s] = i
	}
	var out []string
	for i, s := range ids {
		if last[s] == i {
			out = append(out, s)
		}
	}
	return out
}

func pipelineShapeViolation(ids []string, interactive, postReboot bool) string {
	base := []string{"resolve", "acquire-image", "prepare"}
	tail := []string{"wait-ssh", "provision", "verify", "shutdown", "seal"}
	if postReboot {
		// phase="post-reboot" checks insert the reboot triple
		// between verify and shutdown — runner.go planSteps.
		tail = []string{"wait-ssh", "provision", "verify",
			"guest-reboot", "await-reboot", "verify-post", "shutdown", "seal"}
	}
	if interactive {
		want := append(append([]string{}, base...), "launch")
		if !slices.Equal(ids, want) {
			return fmt.Sprintf("interactive pipeline %v != declared %v", ids, want)
		}
		return ""
	}
	if len(ids) < len(base)+1+len(tail) {
		return fmt.Sprintf("pipeline too short for base+middle+tail: %v", ids)
	}
	if !slices.Equal(ids[:len(base)], base) {
		return fmt.Sprintf("pipeline head %v != %v", ids[:len(base)], base)
	}
	if !slices.Equal(ids[len(ids)-len(tail):], tail) {
		return fmt.Sprintf("pipeline tail %v != %v",
			ids[len(ids)-len(tail):], tail)
	}
	mid := ids[len(base) : len(ids)-len(tail)]
	// bootstrap-ssh is the optional credential-bridge step a
	// sshBootstrapper provider (macos-golden) inserts between launch and
	// wait-ssh — it may trail either the one-boot or second-boot middle.
	if n := len(mid); n > 0 && mid[n-1] == "bootstrap-ssh" {
		mid = mid[:n-1]
	}
	oneBoot := []string{"launch"}
	secondBoot := []string{
		"launch-install", "await-install", "reconfigure", "launch-installed",
	}
	if !slices.Equal(mid, oneBoot) && !slices.Equal(mid, secondBoot) {
		return fmt.Sprintf("pipeline middle %v is not a declared shape", mid)
	}
	seen := map[string]bool{}
	for _, s := range ids {
		if seen[s] {
			return fmt.Sprintf("duplicate step %q in %v", s, ids)
		}
		seen[s] = true
	}
	return ""
}

// dedupeResumedSteps must collapse the retry-merge duplicates into
// the logical pipeline: the ubuntu-desktop real-boot run merged
// [.. launch-install launch-install await-install reconfigure
// launch-installed ..] after the flaky flutter-installer retry, and
// the shape validator failed a pipeline that had actually completed
// green. Post-dedupe the shape must validate clean; ordering across
// the rewind boundary must survive.
func TestDedupeResumedSteps(t *testing.T) {
	merged := []string{
		"resolve", "acquire-image", "prepare",
		"launch-install", "launch-install", "await-install",
		"reconfigure", "launch-installed",
		"wait-ssh", "provision", "verify",
		"guest-reboot", "await-reboot", "verify-post", "shutdown", "seal",
	}
	got := dedupeResumedSteps(merged)
	if v := pipelineShapeViolation(got, false, true); v != "" {
		t.Fatalf("deduped retry shape must validate: %v", v)
	}
	want := []string{
		"resolve", "acquire-image", "prepare",
		"launch-install", "await-install", "reconfigure", "launch-installed",
		"wait-ssh", "provision", "verify",
		"guest-reboot", "await-reboot", "verify-post", "shutdown", "seal",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("dedupe reordered or lost steps:\n got %v\nwant %v", got, want)
	}
	// A duplicate-free input is the identity — single-attempt shape
	// checking keeps its strictness by construction.
	if got := dedupeResumedSteps(want); !slices.Equal(got, want) {
		t.Fatalf("identity broken: %v", got)
	}
}

// assertPipelineShape enforces the closed step contract — rejects
// absent steps, undeclared extras, duplicates and reordering without
// hardcoding a pipeline length (QEM-035/036).
func assertPipelineShape(t *testing.T, ids []string, interactive, postReboot bool) {
	t.Helper()
	if v := pipelineShapeViolation(ids, interactive, postReboot); v != "" {
		t.Fatal(v)
	}
}

// The subset helper's contract, pinned: ordered presence with extras
// allowed (optional pipeline steps), never exactness — exactness is
// assertPipelineShape's job.
func TestAssertStepsPresent(t *testing.T) {
	cases := []struct {
		name string
		got  []string
		want []string
		ok   bool
	}{
		{"exact", []string{"a", "b"}, []string{"a", "b"}, true},
		{"extras allowed", []string{"a", "x", "b", "y"}, []string{"a", "b"}, true},
		{"missing middle", []string{"a", "c"}, []string{"a", "b"}, false},
		{"reordered", []string{"b", "a"}, []string{"a", "b"}, false},
		{"missing tail", []string{"a"}, []string{"a", "b"}, false},
		{"empty want", []string{"a"}, nil, true},
		{"empty got", nil, []string{"a"}, false},
	}
	for _, c := range cases {
		if got := assertStepsPresent(c.got, c.want); got != c.ok {
			t.Errorf("%s: assertStepsPresent(%v,%v)=%v want %v",
				c.name, c.got, c.want, got, c.ok)
		}
	}
}

// pipelineShapeViolation accepts exactly the two declared pipeline
// shapes (plus the interactive prefix) and rejects every deviation —
// the QEM-035/036 contract, exercised as a pure predicate.
func TestPipelineShapeViolation(t *testing.T) {
	oneBoot := []string{
		"resolve", "acquire-image", "prepare", "launch",
		"wait-ssh", "provision", "verify", "shutdown", "seal",
	}
	secondBoot := []string{
		"resolve", "acquire-image", "prepare",
		"launch-install", "await-install", "reconfigure", "launch-installed",
		"wait-ssh", "provision", "verify", "shutdown", "seal",
	}
	visual := []string{"resolve", "acquire-image", "prepare", "launch"}
	cat := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	rebootTail := []string{
		"guest-reboot", "await-reboot", "verify-post",
	}
	certify := cat(oneBoot[:7], rebootTail, oneBoot[7:])
	valid := []struct {
		name        string
		ids         []string
		interactive bool
		postReboot  bool
	}{
		{"one-boot", oneBoot, false, false},
		{"second-boot", secondBoot, false, false},
		{"interactive", visual, true, false},
		{"certify", certify, false, true},
	}
	for _, c := range valid {
		if v := pipelineShapeViolation(c.ids, c.interactive, c.postReboot); v != "" {
			t.Errorf("%s: valid pipeline rejected: %s", c.name, v)
		}
	}
	invalid := []struct {
		name        string
		ids         []string
		interactive bool
		postReboot  bool
	}{
		{"absent middle", cat(oneBoot[:3], oneBoot[4:]), false, false},
		{"undeclared extra", cat(oneBoot[:4], []string{"teleport"}, oneBoot[4:]), false, false},
		{"duplicate", cat(oneBoot[:4], []string{"launch"}, oneBoot[4:]), false, false},
		{"reordered tail", cat(oneBoot[:4],
			[]string{"provision", "wait-ssh", "verify", "shutdown", "seal"}), false, false},
		{"visual leak", cat(visual, []string{"wait-ssh", "provision"}), true, false},
		{"visual reordered", []string{"acquire-image", "resolve", "prepare", "launch"}, true, false},
		{"truncated", oneBoot[:5], false, false},
		// Reboot triple is only legal when the case declared it —
		// a stray guest-reboot on a plain case must be rejected, and
		// a declared postReboot case missing verify-post must fail.
		{"reboot without flag", certify, false, false},
		{"certify missing verify-post", cat(oneBoot[:7],
			[]string{"guest-reboot", "await-reboot"}, oneBoot[7:]), false, true},
		{"certify reordered", cat(oneBoot[:7],
			[]string{"verify-post", "await-reboot", "guest-reboot"}, oneBoot[7:]), false, true},
	}
	for _, c := range invalid {
		if v := pipelineShapeViolation(c.ids, c.interactive, c.postReboot); v == "" {
			t.Errorf("%s: bad pipeline accepted: %v", c.name, c.ids)
		}
	}
}

// caseTimeouts resolves the install/ssh minute budgets a case gets —
// arm64 on amd64 hosts is always TCG: every RPM scriptlet runs under
// emulation and the measured anaconda package phase alone outlives the
// amd64 budget (alma-10.3-boot-arm64 died at the 75min cap mid-
// transaction, syslog still advancing). The cross-arch floor lives
// here (not in the generated matrix) so the profile's
// install_timeout_min and the wrapper's run deadline can't diverge —
// the run timeout must outlast the runner's own.
func caseTimeouts(tc provisionCase) (install, ssh int) {
	install, ssh = tc.installMin, tc.sshMin
	if install == 0 {
		install = 90
	}
	if tc.arch != "" && tc.arch != "amd64" && install < 150 {
		install = 150
	}
	if ssh == 0 {
		ssh = 30
	}
	return install, ssh
}

// writeProvisionProfile renders the minimal profile a user would give —
// provider left unset so inference is exercised per case.
func writeProvisionProfile(t *testing.T, tc provisionCase) string {
	t.Helper()
	ram, disk := tc.minRAM, tc.minDisk
	if ram == "" {
		ram = "4G"
	}
	if disk == "" {
		disk = "20G"
	}
	install, ssh := caseTimeouts(tc)
	var b strings.Builder
	fmt.Fprintf(&b, "[profile]\nname = %q\n", tc.name)
	fmt.Fprintf(&b, "[system]\nos = %q\n", tc.os)
	if tc.release != "" {
		fmt.Fprintf(&b, "release = %q\n", tc.release)
	}
	if tc.edition != "" {
		fmt.Fprintf(&b, "edition = %q\n", tc.edition)
	}
	arch := tc.arch
	if arch == "" {
		arch = "amd64"
	}
	fmt.Fprintf(&b, "arch = %q\n", arch)
	fmt.Fprintf(&b, "[machine]\ncpus = 2\nram = %q\ndisk_size = %q\n", ram, disk)
	if tc.needsFw == "efi" {
		b.WriteString("boot = \"efi\"\n")
	}
	if tc.secureBoot {
		b.WriteString("secureboot = true\n")
	}
	host := strings.ReplaceAll(tc.name, "_", "-")
	user := tc.username
	if user == "" {
		user = "dev"
	}
	fmt.Fprintf(&b, "[identity]\nhostname = %q\nusername = %q\n", host, user)
	if strings.HasPrefix(tc.os, "windows") {
		// unattend creates the user with a real password — an empty one
		// would leave a locked account the provision stage cannot log
		// into over WinRM/ssh.
		b.WriteString("password = \"Prov#2026x\"\n")
	}
	b.WriteString("[automation]\n")
	fmt.Fprintf(&b, "install_timeout_min = %d\nssh_timeout_min = %d\n", install, ssh)
	if strings.HasPrefix(tc.os, "windows") {
		// OpenSSH lands on PowerShell: POSIX true/uname fail with
		// CommandNotFoundException. hostname.exe works under PS and
		// cmd; ToLower() normalises the stored NetBIOS casing.
		b.WriteString("[[verify]]\nname = \"ssh-alive\"\nrun = \"echo ok\"\n")
		fmt.Fprintf(&b, "[[verify]]\nname = \"hostname\"\nrun = \"(hostname).ToLower()\"\nexpect = %q\n",
			host)
	} else if tc.os == "mikrotik-chr" {
		// RouterOS sshd drops into the router CLI, not a POSIX
		// shell — true/uname are "bad command name". /system
		// print commands are the native equivalents.
		b.WriteString("[[verify]]\nname = \"ssh-alive\"\nrun = \"/system resource print\"\n")
		fmt.Fprintf(&b, "[[verify]]\nname = \"hostname\"\nrun = \"/system identity print\"\nexpect = %q\n",
			host)
	} else {
		b.WriteString("[[verify]]\nname = \"ssh-alive\"\nrun = \"true\"\n")
		// uname -n over hostname — minimal images (arch-cloud) lack the
		// hostname binary entirely.
		fmt.Fprintf(&b, "[[verify]]\nname = \"hostname\"\nrun = \"uname -n\"\nexpect = %q\nmatch_exact = true\n",
			host)
	}
	if tc.postReboot && !strings.HasPrefix(tc.os, "windows") && tc.os != "mikrotik-chr" {
		// Certify depth: hostname is written at install time, so
		// uname -n answering it after a real reboot proves the
		// sealed image keeps its identity — not just a fresh boot.
		fmt.Fprintf(&b, "[[verify]]\nname = \"post-reboot-hostname\"\nrun = \"uname -n\"\nexpect = %q\nmatch_exact = true\nphase = \"post-reboot\"\n",
			host)
	}
	b.WriteString("[finalize]\nshutdown = true\nsnapshot = \"prepared\"\n")
	dir := t.TempDir()
	f := filepath.Join(dir, "profile.toml")
	if err := os.WriteFile(f, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

// ---------- gated: real downloads + KVM boots — prepared, not run ----

func provisionE2EEnabled(t *testing.T) {
	t.Helper()
	if os.Getenv("QESPEC_PROVISION_E2E") != "1" {
		t.Skip("provision e2e inert — set QESPEC_PROVISION_E2E=1 on a KVM host")
	}
	// Writable check — /dev/kvm can exist but be root-only.
	// QESPEC_ALLOW_TCG=1 admits emulation for launch-ended lanes
	// (visual boot-probe, first-boot images): boot under TCG costs
	// minutes, not hours. Install lanes still time out honestly.
	if !KVMUsable() && os.Getenv("QESPEC_ALLOW_TCG") != "1" {
		t.Fatal("provision E2E explicitly requested but /dev/kvm is unusable; no installations were validated")
	}
	// WAN probe: downloads are multi-GB; fail fast instead of hanging.
	// A single endpoint lies — EOL-mirror cases (mythbuntu, centos 8,
	// fedora-core) can have outbound network yet never reach
	// deb.debian.org, producing false "no network" skips. Probe one
	// endpoint per mirror family the matrix actually uses; the gate
	// opens when ANY responds and only closes when ALL fail.
	if !wanReachable() {
		t.Fatal("provision E2E explicitly requested but no outbound network is available; no installations were validated")
	}
}

// wanProbeAddrs: one endpoint per download family in the matrix —
// Debian mirrors, the Ubuntu archive (EOL respins live there),
// Alpine CDN and the BSD mirrors. HTTPS where the family serves it.
var wanProbeAddrs = []string{
	"deb.debian.org:443",
	"archive.ubuntu.com:443",
	"dl-cdn.alpinelinux.org:443",
	"cdn.openbsd.org:443",
}

// wanDial is a var so tests can stub the network — the probe logic
// (any-endpoint-wins, retry-under-load) is what needs exercising, not
// DNS. wanRetryDelay likewise keeps the all-fail path fast in tests.
var wanDial = func(addr string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("tcp", addr, timeout)
}
var wanRetryDelay = 2 * time.Second

// wanReachable reports whether ANY probe endpoint accepts a TCP
// connection. Each address gets three attempts — a saturated link
// flakes single dials and would silently skip real cases.
func wanReachable() bool {
	for _, addr := range wanProbeAddrs {
		for i := 0; i < 3; i++ {
			c, err := wanDial(addr, 8*time.Second)
			if err == nil {
				c.Close()
				return true
			}
			if i < 2 {
				time.Sleep(wanRetryDelay)
			}
		}
	}
	return false
}

// provisionWorkDir picks a run dir with room for multi-GB ISOs and
// qcow2s — t.TempDir() can land on tmpfs and OOM the host.
func provisionWorkDir(t *testing.T) string {
	t.Helper()
	if d := os.Getenv("QESPEC_PROVISION_DIR"); d != "" {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("QESPEC_PROVISION_DIR %s: %v", d, err)
		}
		work, err := os.MkdirTemp(d, "prov-e2e-*")
		if err != nil {
			t.Fatal(err)
		}
		if os.Getenv("QESPEC_PROVISION_KEEP") != "1" {
			t.Cleanup(func() { os.RemoveAll(work) })
		}
		return work
	}
	return t.TempDir()
}

// provisionResumableVMDir locates the vm dir holding quickprovision
// run state under work — <work>/<vm>/.quickprovision/<run>/state.json —
// so a retry can resume the unfinished run instead of starting fresh.
// Newest state wins when several exist (mirrors latestUnfinishedRun).
func provisionResumableVMDir(work string) string {
	matches, _ := filepath.Glob(filepath.Join(
		work, "*", ".quickprovision", "*", "state.json"))
	if len(matches) == 0 {
		return ""
	}
	best, bestMod := "", int64(-1)
	for _, m := range matches {
		if fi, err := os.Stat(m); err == nil && fi.ModTime().UnixNano() > bestMod {
			best, bestMod = m, fi.ModTime().UnixNano()
		}
	}
	if best == "" {
		return ""
	}
	// state.json → run dir → .quickprovision → vm dir
	return filepath.Dir(filepath.Dir(filepath.Dir(best)))
}

// provisionOnly parses QESPEC_PROVISION_ONLY: comma-separated case
// names, provider ids or OS families. A token starting with "@" names
// a manifest file whose tokens (comma/whitespace/newline separated)
// are added — .github/provision-weekly-rotation.txt is one such file.
func provisionOnly() map[string]bool {
	only := map[string]bool{}
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			only[s] = true
		}
	}
	for _, s := range strings.Split(os.Getenv("QESPEC_PROVISION_ONLY"), ",") {
		s = strings.TrimSpace(s)
		if !strings.HasPrefix(s, "@") {
			add(s)
			continue
		}
		b, err := os.ReadFile(strings.TrimPrefix(s, "@"))
		if err != nil {
			// A missing manifest must not silently run nothing.
			add(s)
			continue
		}
		for _, tok := range strings.FieldsFunc(string(b),
			func(r rune) bool { return r == ',' || r == '\n' || r == ' ' || r == '\t' }) {
			add(tok)
		}
	}
	return only
}

// provisionShard parses QESPEC_PROVISION_SHARD="i/n" (1-based) for
// CI sharding; malformed or absent values mean "no shard".
func provisionShard() (idx, n int) {
	s := os.Getenv("QESPEC_PROVISION_SHARD")
	if s == "" {
		return 0, 1
	}
	parts := strings.Split(s, "/")
	if len(parts) != 2 {
		return 0, 1
	}
	i, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	j, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || i < 1 || i > j || j < 1 {
		return 0, 1
	}
	return i, j
}

// provisionFamilyMode reports whether QESPEC_PROVISION_FAMILY=1 asks
// for the bounded sweep: exactly ONE case per OS family instead of
// every catalog cell. The matrix order is stable, so the first case
// per family is deterministic — typically its default release.
func provisionFamilyMode() bool {
	return os.Getenv("QESPEC_PROVISION_FAMILY") == "1"
}

func TestProvisionRunE2E(t *testing.T) {
	provisionE2EEnabled(t)
	bin := Bin(t, "quickprovision")
	only := provisionOnly()
	// QESPEC_PROVISION_ONLY selects by case name, provider id OR OS
	// family — "anaconda-kickstart" runs all kickstart cases,
	// "solus" runs every solus case (rotation lines use both).
	cases := make([]provisionCase, 0, len(provisionMatrix))
	for _, tc := range provisionMatrix {
		if len(only) > 0 && !only[tc.name] && !only[tc.wantProvide] && !only[tc.os] {
			continue
		}
		cases = append(cases, tc)
	}
	// QESPEC_PROVISION_BATCH restricts to manifest batches AND imposes
	// the manifest's order — the file is the campaign plan.
	if order := provisionBatchOrder(t); order != nil {
		sel := cases[:0]
		for _, tc := range cases {
			if _, ok := order[tc.name]; ok {
				sel = append(sel, tc)
			}
		}
		cases = sel
		slices.SortStableFunc(cases, func(a, b provisionCase) int {
			return order[a.name] - order[b.name]
		})
	}
	// QESPEC_PROVISION_SKIP_VERIFIED drops cases a previous campaign
	// already proved end-to-end — the verified registry is the
	// "automation works" metadata, so a relaunch validates only the
	// unproven tail instead of re-running known-good machines. Applied
	// before family dedup so a verified first-case doesn't shadow an
	// unverified sibling of the same OS family.
	if os.Getenv("QESPEC_PROVISION_SKIP_VERIFIED") == "1" {
		cases = filterUnverified(cases, provisionVerifiedNames())
	}
	// QESPEC_PROVISION_FAMILY=1 collapses the selection to the first
	// case per OS family — the bounded all-families sweep.
	if provisionFamilyMode() {
		seen := map[string]bool{}
		out := cases[:0]
		for _, tc := range cases {
			if !seen[tc.os] {
				seen[tc.os] = true
				out = append(out, tc)
			}
		}
		cases = out
	}
	shardIdx, shardN := provisionShard()
	selected, executed := 0, 0
	defer func() {
		t.Logf("provision execution: selected=%d executed=%d skipped=%d", selected, executed, selected-executed)
		if executed == 0 {
			t.Error("no selected provision cases executed; campaign is not validated")
		}
	}()
	for caseIdx, tc := range cases {
		tc := tc
		// Cases run strictly one-at-a-time — no t.Parallel anywhere:
		// a single host can neither KVM-accelerate nor disk-feed
		// concurrent installs, and the per-case teardown contract
		// (VM deleted, dl cache + ISOs gone) only holds if the next
		// case starts after the previous work dir is fully reaped.
		// QESPEC_PROVISION_SHARD=i/n splits the surviving cases
		// deterministically across CI jobs (matrix order is stable).
		if shardN > 1 && caseIdx%shardN != shardIdx-1 {
			continue
		}
		selected++
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if !t.Skipped() {
					executed++
				}
			}()
			// Proven-machine bookkeeping: a case that survives every
			// assertion (provider, steps, verify, envChecks, sealed
			// conf, teardown) is recorded as verified so a later
			// SKIP_VERIFIED launch can skip it. Registered first ⇒
			// runs last among cleanups, so t.Failed() already carries
			// teardown failures too.
			t.Cleanup(func() {
				if !t.Failed() && !t.Skipped() && provisionedUnattended(tc) {
					markProvisionCaseVerified(tc.name, tc.os)
				}
			})
			work := provisionWorkDir(t)
			// Host-capacity gate: a sparse guest disk only protects
			// the host until the installer actually writes that much.
			// RAM is already rejected by the launcher, but nothing
			// bounded disk writes — a >40 GB installer on a
			// nearly-full host ENOSPC'd the filesystem mid-run.
			if tc.minFreeGB > 0 {
				var st syscall.Statfs_t
				if err := syscall.Statfs(work, &st); err == nil {
					freeGB := st.Bavail * uint64(st.Bsize) / (1 << 30)
					if freeGB < uint64(tc.minFreeGB) {
						t.Skipf("host free space %d GiB < %d GiB required", freeGB, tc.minFreeGB)
					}
				}
			}
			// Multi-GB ISOs are reproducible — always remove them when
			// the case ends, even under QESPEC_PROVISION_KEEP (KEEP
			// preserves the VM artifacts for post-mortem, not media).
			t.Cleanup(func() { removeProvisionISOs(work) })
			// A case must not leave a guest resident nor its work dir
			// behind: visual runs end at launch with the VM still up,
			// failed runs can orphan a 4-6 GB guest, and killed runs
			// leave everything on disk.
			t.Cleanup(func() { teardownProvisionRun(t, work) })
			prof := writeProvisionProfile(t, tc)

			// 1. plan — the run must see the same provider the matrix asserts.
			r := RunArgv(t, bin, nil, "plan", "--profile", prof)
			data, _ := r.Envelope(t)["data"].(map[string]any)
			if data["provider"] != tc.wantProvide {
				t.Fatalf("provider=%v want %s", data["provider"], tc.wantProvide)
			}

			// 2. run — JSONL events on stdout; the runner is kill-safe
			// on timeout so a stuck install never orphans a QEMU.
			// QE_DL_CACHE is pinned INSIDE work: acquire() always passes
			// --cache to quickget, and the default cache root
			// (~/.cache/quickemu/dl) survives RemoveAll(work) — e2e ISOs
			// would pile up to the 10 GiB LRU bound. A per-case cache
			// dies with the work dir, so the sweep frees every byte it
			// downloaded (cross-case dedupe buys nothing: families are
			// distinct OSes anyway).
			installMin, sshMin := caseTimeouts(tc)
			runOnce := func() (Result, []map[string]any, map[string]any) {
				r := RunArgv(t, bin, []RunOpt{
					InDir(work),
					Env("QE_DL_CACHE=" + filepath.Join(work, ".dlcache")),
					Timeout(time.Duration(installMin+sshMin+30) * time.Minute),
				}, "run", "--profile", prof, "--dir", work)
				evs := parseRunEvents(r.Stdout)
				var fail map[string]any
				for _, e := range evs {
					if e["event"] == "run.failed" {
						fail = eventData(e)
					}
				}
				return r, evs, fail
			}
			var resumed bool
			r, evs, fail := runOnce()
			// One retry on recoverable failures: transient flakes —
			// DNS blips, mirror hiccups, host-resume network gaps —
			// mark recoverable/resumable precisely so a fresh attempt
			// can distinguish them from real bugs (which stay fatal on
			// the first run). The per-case dlcache survives inside work,
			// so the retry resumes the download instead of refetching.
			if fail != nil && fail["recoverable"] == true {
				t.Logf("run.failed recoverable (step=%v code=%v err=%v) — retrying once",
					fail["step"], fail["code"], fail["error"])
				// The retry must RESUME when the first attempt left run
				// state: a fresh `run` re-executes prepare over a conf whose
				// install keys (iso= and friends) the first run's
				// reconfigure already dropped, dying with a misleading
				// "conf has no iso=" before adding any signal — the
				// openbsd 2026-12-27 nightly retry is the case in point.
				if vmdir := provisionResumableVMDir(work); vmdir != "" {
					t.Logf("resuming prior run in %s", vmdir)
					// A resume re-emits only the steps it re-runs — keep
					// the first attempt's history prepended or the step
					// contract below goes blind to everything before the
					// rewind point (acquire/prepare/install completions).
					evsFirst := evs
					r = RunArgv(t, bin, []RunOpt{
						InDir(work),
						Env("QE_DL_CACHE=" + filepath.Join(work, ".dlcache")),
						Timeout(time.Duration(installMin+sshMin+30) * time.Minute),
					}, "resume", "--vmdir", vmdir)
					// fail-scan covers ONLY the resume's own events —
					// the merged history still carries the first attempt's
					// run.failed, which must not fail a successful retry.
					evsResume := parseRunEvents(r.Stdout)
					fail = nil
					for _, e := range evsResume {
						if e["event"] == "run.failed" {
							fail = eventData(e)
						}
					}
					evs = append(evsFirst, evsResume...)
					resumed = true
				} else {
					r, evs, fail = runOnce()
				}
			}

			// 3. fast-fail on an explicit failure before asserting the
			// step contract — a crashed/aborted run otherwise reports as
			// a confusing "missing step" or an index panic on empty evs.
			if len(evs) == 0 {
				t.Fatalf("no events (rc=%d) — tail: %s\nstderr: %s",
					r.Code, stdoutTail(r.Stdout, 8), stdoutTail(r.Stderr, 20))
			}
			if fail != nil {
				t.Fatalf("run.failed step=%v code=%v err=%v — tail: %s\nstderr: %s",
					fail["step"], fail["code"], fail["error"], stdoutTail(r.Stdout, 8),
					stdoutTail(r.Stderr, 20))
			}

			// 4. the step sequence must contain the ordered contract.
			var done []string
			for _, e := range evs {
				if e["event"] == "step.completed" {
					done = append(done, eventStep(e))
				}
			}
			if resumed {
				done = dedupeResumedSteps(done)
			}
			// A run that ended early without run.failed (killed,
			// panicked) leaves the cause only on the child's stderr —
			// surface it before the bare step-list assertion hides it.
			if r.Code != 0 && !assertStepsPresent(done, tc.wantSteps) {
				t.Logf("run rc=%d — stderr: %s", r.Code, stdoutTail(r.Stderr, 20))
			}
			assertStepSubset(t, done, tc.wantSteps)
			if tc.interactive || tc.selfCompletes {
				// Both shapes end the run at launch: visual hands over
				// to the user, appliances ARE the finished product.
				if last := evs[len(evs)-1]["event"]; last != "run.completed" {
					t.Fatalf("launch-ended run finished on %v", last)
				}
				assertPipelineShape(t, done, true, false)
				return
			}

			// 5. verify results all passed; run completed.
			for _, e := range evs {
				if e["event"] != "verify.result" {
					continue
				}
				if pass, _ := eventData(e)["pass"].(bool); !pass {
					t.Errorf("verify %v failed: %v", eventData(e)["name"], e)
				}
			}
			if last := evs[len(evs)-1]["event"]; last != "run.completed" {
				t.Fatalf("run ended on %v — tail: %s", last, stdoutTail(r.Stdout, 8))
			}
			assertPipelineShape(t, done, false, tc.postReboot)
			assertEnvironmentEvidence(t, work, envFailForCase(tc), tc.envNA)

			// 6. the sealed snapshot must be visible to quickemu —
			// the .conf sits beside its vm dir in the standard layout.
			confs, _ := filepath.Glob(filepath.Join(work, "*.conf"))
			nested, _ := filepath.Glob(filepath.Join(work, "*", "*.conf"))
			confs = append(confs, nested...)
			if len(confs) == 0 {
				t.Fatalf("no VM conf under %s", work)
			}
			conf := confs[0]
			// Cleanup runs even when assertions above fail — honoring
			// QESPEC_PROVISION_KEEP for post-mortem inspection. The
			// delete is permanent (no --trash): e2e guests are disposable
			// and must not pile multi-GB disks into the user's trash.
			t.Cleanup(func() {
				if os.Getenv("QESPEC_PROVISION_KEEP") == "1" {
					t.Logf("KEEP=1: VM left at %s", conf)
					return
				}
				// --delete-vm drops the vm dir — with the whole
				// .quickprovision artdir inside (guest-evidence,
				// serial.log, the post-move events journal). Preserve
				// first or the failure package keeps only the
				// pre-move stub under <os>-<release-guess>/.
				preserveProvisionArtifacts(t, work)
				Run(t, "quickemu", nil, "--vm", conf, "--delete-vm")
			})
			Run(t, "quickemu", nil, "--vm", conf, "--snapshot-list").
				Contains(t, "prepared")

			// A sealed macOS run is E2E proof — persist it as support
			// evidence so `macos-support` promotes the row to verified
			// (and expires it again when the validity window lapses).
			if tc.wantProvide == "macos-golden" || tc.wantProvide == "macos-recovery" {
				Run(t, "quickget-vm", nil, "macos-support", "--record",
					tc.wantProvide+"/"+tc.release)
			}
		})
	}
}

// teardownProvisionRun kills any QEMU still bound to the work dir and
// drops the dir itself. The graceful `--delete-vm` cleanup runs
// first (registered later); this is the safety net for visual cases —
// which end at launch with the VM up — and for dead runners. KEEP still
// preserves the files, but never a running guest.
func teardownProvisionRun(t *testing.T, work string) {
	t.Helper()
	killRunQEMU(t, work)
	// Launch-ended runs complete the moment the guest starts: a QEMU
	// born in the same second as run.completed can have neither a
	// pidfile nor a populated cmdline when the first scan reads /proc.
	// Re-scan after a short settle so a just-launched guest cannot
	// outlive the work dir that spawned it (real leak seen on dietpi).
	time.Sleep(3 * time.Second)
	killRunQEMU(t, work)
	if os.Getenv("QESPEC_PROVISION_KEEP") != "1" {
		preserveProvisionArtifacts(t, work)
		os.RemoveAll(work)
	}
}

// killRunQEMU terminates the QEMU processes this run owns — never a
// blanket `pkill -f <dir>`, which would also kill unrelated user
// processes merely mentioning the path (a `tail -f` on serial.log,
// an editor). Identity is established two ways, both verified against
// /proc so a recycled pid can never be hit:
//
//  1. `<vm>/<vm>.pid` files the launcher writes under work — the
//     authoritative record, covering VMs whose cmdline was re-written;
//  2. a /proc scan for `qemu-system-*` comm whose cmdline carries
//     work as a path PREFIX argument (pidfile/drive/serial paths) —
//     the fallback for runners killed before the pidfile landed.
//
// SIGTERM first, SIGKILL only for survivors after a bounded wait.
func killRunQEMU(t *testing.T, work string) {
	t.Helper()
	pids := map[int]bool{}
	for _, pid := range workPidFiles(work) {
		pids[pid] = true
	}
	for _, pid := range qemuPidsForWork(work) {
		pids[pid] = true
	}
	if len(pids) == 0 {
		return
	}
	for pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		alive := false
		for pid := range pids {
			if PidAlive(pid) {
				alive = true
				break
			}
		}
		if !alive {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	for pid := range pids {
		if PidAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// workPidFiles collects pids recorded in *.pid files under work whose
// /proc comm still names a qemu-system process — the comm check makes
// pid reuse harmless.
func workPidFiles(work string) []int {
	var pids []int
	_ = filepath.WalkDir(work, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".pid") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 0 || !isQemuComm(pid) {
			return nil
		}
		pids = append(pids, pid)
		return nil
	})
	return pids
}

// qemuPidsForWork scans /proc for qemu-system-* processes whose
// cmdline references work as a whole path argument or path prefix —
// `-pidfile <work>/x.pid` matches, `tail -f <work>/serial.log` does
// not (comm filter), and an unrelated substring cannot.
func qemuPidsForWork(work string) []int {
	var pids []int
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	prefix := work + string(os.PathSeparator)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if !isQemuComm(pid) {
			continue
		}
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			continue
		}
		for _, arg := range strings.Split(string(raw), "\x00") {
			if arg == work || strings.HasPrefix(arg, prefix) {
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids
}

// isQemuComm reports whether pid is a qemu-system process. The
// launcher passes `-name <vm>,process=<vm>` so comm is the VM name,
// not qemu-system-* — /proc/pid/exe (the real binary) is the
// authoritative check; comm is the fallback when exe can't be read.
func isQemuComm(pid int) bool {
	if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
		return strings.HasPrefix(filepath.Base(exe), "qemu-system-")
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(string(b)), "qemu-system-")
}

// preserveProvisionArtifacts stashes the small diagnostic files of a
// failed case — serial log, event journal, run state — under
// $QESPEC_PROVISION_DIR/artifacts/<case>-<ts>/ before the work dir is
// dropped. A timed-out install otherwise leaves zero post-mortem
// evidence and every retry is a blind coin flip.
func preserveProvisionArtifacts(t *testing.T, work string) {
	t.Helper()
	base := os.Getenv("QESPEC_PROVISION_DIR")
	if base == "" {
		return
	}
	name := strings.ReplaceAll(t.Name(), "/", "-")
	dest := filepath.Join(base, "artifacts",
		fmt.Sprintf("%s-%s", name, time.Now().Format("20060102-150405")))
	// The delete-vm cleanup preserves evidence before nuking the vm
	// dir, so a seal dir for this case may already exist — merge into
	// it instead of leaving a second package holding only the
	// pre-move stub. Directory mtimes cannot decide this (delete-vm
	// bumps the work dir's own mtime past the fresh seal's), so the
	// gate is content: a state.json inside the seal naming THIS work
	// dir means the seal belongs to this run.
	if prev, _ := filepath.Glob(filepath.Join(base, "artifacts", name+"-*")); len(prev) > 0 {
		if sealIsForWork(prev[len(prev)-1], work) {
			dest = prev[len(prev)-1]
		}
	}
	// N-001: the small evidence set (run-summary.json, boot-evidence,
	// journals, state) is stashed on PASS too — the terminal record
	// must survive the work dir cleanup or a passed case leaves no
	// machine-readable trace. serial.log joins only on failure.
	stashProvisionArtifacts(work, dest, t.Failed())
	// Manifest ties the package to case, tool version, failing phase
	// and content hashes — a bare directory of logs is not
	// self-describing post-mortem evidence (QEM-038).
	ver := ""
	if p, ok := binPath("quickprovision"); ok {
		if out, err := exec.Command(p, "--version").Output(); err == nil {
			ver = strings.TrimSpace(string(out))
		}
	}
	writeArtifactManifest(dest, name, ver)
}

// sealIsForWork reports whether a preserved artifact dir holds this
// run's state.json — i.e. it was sealed by this run's delete-vm
// cleanup rather than left over from an earlier suite.
func sealIsForWork(sealDir, work string) bool {
	states, _ := filepath.Glob(filepath.Join(sealDir, "*", ".quickprovision", "*", "state.json"))
	for _, s := range states {
		b, err := os.ReadFile(s)
		if err != nil {
			continue
		}
		var st struct {
			Workdir string `json:"workdir"`
		}
		if json.Unmarshal(b, &st) == nil && st.Workdir == work {
			return true
		}
	}
	return false
}

// stashProvisionArtifacts copies the small diagnostic files of a run —
// serial log, event journal, run state — into dest, preserving the
// work-dir relative layout. Returns the number of files stashed.
// Split from preserveProvisionArtifacts so the copy mechanics are
// testable without a failing test context.
func stashProvisionArtifacts(work, dest string, includeLogs bool) int {
	stashed := 0
	_ = filepath.WalkDir(work, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		base := filepath.Base(path)
		// Always-stashed evidence: terminal summary + boot evidence +
		// journals + state + the guest-evidence the env-acceptance
		// verdict reads (without it a failed check id is the only
		// post-mortem trace). serial.log + launch.log join only on the
		// failure package — a dead-on-start qemu's real stderr lives
		// in the launcher transcript, not the serial.
		keep := base == "run-summary.json" || base == "boot-evidence.json" ||
			base == "guest-evidence.json" ||
			base == "events.jsonl" || base == "state.json" ||
			strings.HasSuffix(base, ".events.jsonl")
		// The desktop lane's terminal proof is the frame itself — a
		// pass without the pixels is belief, not evidence (DP-02).
		// screen-final rides every package; the probe comparison frame
		// joins on failure like the logs.
		if base == "screen-final.ppm" {
			keep = true
		}
		if !keep && includeLogs && (base == "serial.log" || base == "launch.log" || base == "screen-probe.ppm") {
			keep = true
		}
		if !keep {
			return nil
		}
		rel := strings.TrimPrefix(path, work+string(filepath.Separator))
		out := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		if err := os.WriteFile(out, b, 0o600); err == nil {
			stashed++
		}
		return nil
	})
	return stashed
}

// artifactFile is one hashed entry of a preserved failure package.
type artifactFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// artifactManifest makes a preserved failure package self-describing:
// which case produced it, when, with which tool build, where it died
// and what each file's digest is (QEM-038).
type artifactManifest struct {
	Case        string         `json:"case"`
	CollectedAt string         `json:"collected_at"`
	ToolVersion string         `json:"tool_version,omitempty"`
	Phase       string         `json:"phase,omitempty"`
	Files       []artifactFile `json:"files"`
}

// writeArtifactManifest walks dest and writes manifest.json listing
// every stashed file with size+sha256, deriving the failure phase from
// the run journal (last step.failed, else last step.started). Best
// effort throughout — a manifest write must never mask the failure
// evidence it describes.
func writeArtifactManifest(dest, caseName, toolVersion string) {
	m := artifactManifest{
		Case:        caseName,
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
		ToolVersion: toolVersion,
		Phase:       artifactPhase(dest),
	}
	_ = filepath.WalkDir(dest, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(path) == "manifest.json" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dest, path)
		m.Files = append(m.Files, artifactFile{
			Path:   filepath.ToSlash(rel),
			Bytes:  int64(len(b)),
			SHA256: fmt.Sprintf("%x", sha256.Sum256(b)),
		})
		return nil
	})
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dest, "manifest.json"),
		append(out, '\n'), 0o600)
}

// artifactPhase reconstructs where a preserved run died: the step of
// the last step.failed event in any run journal under dest, else the
// last step.started (died mid-step), else "" when no journal exists.
func artifactPhase(dest string) string {
	var failed, started string
	_ = filepath.WalkDir(dest, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(path) != "events.jsonl" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		for _, e := range parseRunEvents(string(b)) {
			switch e["event"] {
			case "step.failed":
				failed = eventStep(e)
			case "step.started":
				started = eventStep(e)
			}
		}
		return nil
	})
	if failed != "" {
		return failed
	}
	return started
}

// removeProvisionISOs deletes installer media once a case ends — the
// ISOs are the bulk of a run dir's footprint and always re-downloadable.
// The per-case dl cache (.dlcache) is media too: under KEEP it would
// survive as sha-named blobs, so drop the whole subtree.
func removeProvisionISOs(dir string) {
	os.RemoveAll(filepath.Join(dir, ".dlcache"))
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		if n := fi.Name(); strings.HasSuffix(n, ".iso") || strings.HasSuffix(n, ".iso.part") {
			os.Remove(p)
		}
		return nil
	})
}

// parseRunEvents decodes the run's JSONL stream (one event per line).
// Records look like {"seq":n,"event":"step.completed","data":{…}}.
func parseRunEvents(out string) []map[string]any {
	var evs []map[string]any
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || !strings.HasPrefix(l, "{") {
			continue
		}
		var e map[string]any
		if json.Unmarshal([]byte(l), &e) == nil {
			evs = append(evs, e)
		}
	}
	return evs
}

// eventData digs the data map out of a parsed event record.
func eventData(e map[string]any) map[string]any {
	d, _ := e["data"].(map[string]any)
	return d
}

// eventStep is the step id of a step.* event ("" for anything else).
func eventStep(e map[string]any) string {
	s, _ := eventData(e)["step"].(string)
	return s
}

// stdoutTail returns the last n lines for failure diagnostics.
func stdoutTail(out string, n int) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// familyTotalsSnapshot mirrors the generated inventory JSON
// (tools/qespec/testdata/provision-family-totals.json) — the
// reviewable artifact A-002 replaces hand-pinned totals with.
type familyTotalsSnapshot struct {
	Schema        string         `json:"schema"`
	GeneratedAt   string         `json:"generatedAt"`
	CatalogSHA256 string         `json:"catalogSHA256"`
	EnumeratorSHA string         `json:"enumeratorSHA256"`
	Cases         int            `json:"cases"`
	Providers     map[string]int `json:"providers"`
	Architectures map[string]int `json:"architectures"`
	Interactive   int            `json:"interactive"`
	SelfCompletes int            `json:"selfCompletes"`
}

// TestProvisionMatrixInventory verifies the matrix against the
// generated snapshot (QEM-040 → A-002): unique case IDs, non-empty
// provider per case, and provider/arch/flag totals that must equal
// the snapshot's. An unexpected matrix change produces a diff here —
// the fix is regenerating via gen-matrix-cases.py (the only writer),
// never editing the JSON. catalogSHA256 pins the catalog revision
// the snapshot was taken against.
func TestProvisionMatrixInventory(t *testing.T) {
	var snap familyTotalsSnapshot
	b, err := os.ReadFile(filepath.Join(Root(),
		"tools", "qespec", "testdata", "provision-family-totals.json"))
	if err != nil {
		t.Fatalf("snapshot read (regen gen-matrix-cases.py): %v", err)
	}
	if json.Unmarshal(b, &snap) != nil || snap.Schema == "" {
		t.Fatalf("snapshot parse")
	}
	seen := map[string]bool{}
	gotProv := map[string]int{}
	gotArch := map[string]int{}
	var gotInter, gotSelf int
	for _, tc := range provisionMatrix {
		if tc.name == "" {
			t.Fatal("case with empty name")
		}
		if seen[tc.name] {
			t.Fatalf("duplicate case id %q", tc.name)
		}
		seen[tc.name] = true
		if tc.wantProvide == "" {
			t.Fatalf("%s: no primary provider", tc.name)
		}
		gotProv[tc.wantProvide]++
		arch := tc.arch
		if arch == "" {
			arch = "amd64"
		}
		gotArch[arch]++
		if tc.interactive {
			gotInter++
		}
		if tc.selfCompletes {
			gotSelf++
		}
	}
	var diffs []string
	diffMap := func(what string, want, got map[string]int) {
		for k, w := range want {
			if got[k] != w {
				diffs = append(diffs,
					fmt.Sprintf("%s %s: snapshot %d, matrix %d", what, k, w, got[k]))
			}
		}
		for k, g := range got {
			if _, ok := want[k]; !ok {
				diffs = append(diffs,
					fmt.Sprintf("%s %s: absent in snapshot, matrix %d", what, k, g))
			}
		}
	}
	diffMap("provider", snap.Providers, gotProv)
	diffMap("arch", snap.Architectures, gotArch)
	if snap.Cases != len(provisionMatrix) {
		diffs = append(diffs,
			fmt.Sprintf("cases: snapshot %d, matrix %d", snap.Cases, len(provisionMatrix)))
	}
	if snap.Interactive != gotInter {
		diffs = append(diffs,
			fmt.Sprintf("interactive: snapshot %d, matrix %d", snap.Interactive, gotInter))
	}
	if snap.SelfCompletes != gotSelf {
		diffs = append(diffs,
			fmt.Sprintf("selfCompletes: snapshot %d, matrix %d", snap.SelfCompletes, gotSelf))
	}
	if len(diffs) > 0 {
		t.Fatalf("inventory drift vs provision-family-totals.json "+
			"(regen with prov-e2e/gen-matrix-cases.py):\n  %s",
			strings.Join(diffs, "\n  "))
	}
	t.Logf("provision inventory: %d cases across %d providers (snapshot %s, catalog %s…)",
		len(provisionMatrix), len(gotProv), snap.GeneratedAt, snap.CatalogSHA256[:12])
}

// TestProvisionMatrixCatalog guards the matrix against typos: every
// os/release/edition a case claims must exist in the shipped catalog —
// a case for a nonexistent entry would still plan (inference never
// validates) and then fail only in the gated run nobody executes.
func TestProvisionMatrixCatalog(t *testing.T) {
	var cat struct {
		Entries []struct {
			OS            string              `json:"os"`
			Releases      []string            `json:"releases"`
			Editions      []string            `json:"editions"`
			Arch          []string            `json:"arch"`
			ReleaseArches map[string][]string `json:"release_arches"`
			EditionArches map[string][]string `json:"edition_arches"`
		} `json:"entries"`
	}
	b, err := os.ReadFile(filepath.Join(Root(), "catalog", "data", "catalog.json"))
	if err != nil {
		t.Skip("catalog not reachable")
	}
	if err := json.Unmarshal(b, &cat); err != nil {
		t.Fatal(err)
	}
	type entry struct {
		releases      map[string]bool
		editions      map[string]bool
		arch          map[string]bool
		releaseArches map[string][]string
		editionArches map[string][]string
	}
	idx := map[string]entry{}
	for _, e := range cat.Entries {
		r := map[string]bool{}
		for _, v := range e.Releases {
			r[v] = true
		}
		ed := map[string]bool{}
		for _, v := range e.Editions {
			ed[v] = true
		}
		a := map[string]bool{}
		for _, v := range e.Arch {
			a[v] = true
		}
		idx[e.OS] = entry{releases: r, editions: ed, arch: a,
			releaseArches: e.ReleaseArches, editionArches: e.EditionArches}
	}
	// effectiveArch mirrors archSupportedFor precedence:
	// release_arches → edition_arches → entry arch.
	effectiveArch := func(e entry, rel, ed string) []string {
		if a := e.releaseArches[rel]; len(a) > 0 {
			return a
		}
		if a := e.editionArches[ed]; len(a) > 0 {
			return a
		}
		out := []string{}
		for v := range e.arch {
			out = append(out, v)
		}
		return out
	}
	for _, tc := range provisionMatrix {
		t.Run("catalog/"+tc.name, func(t *testing.T) {
			e, ok := idx[tc.os]
			if !ok {
				t.Fatalf("os %q not in catalog", tc.os)
			}
			// releases/editions may be scrape-resolved (empty in
			// catalog) — only assert when the entry pins them.
			if tc.release != "" && len(e.releases) > 0 && !e.releases[tc.release] &&
				tc.release != "latest" {
				t.Errorf("%s release %q not in catalog %v",
					tc.os, tc.release, e.releases)
			}
			if tc.edition != "" && len(e.editions) > 0 && !e.editions[tc.edition] {
				t.Errorf("%s edition %q not in catalog %v",
					tc.os, tc.edition, e.editions)
			}
			if tc.arch != "" && len(e.arch) > 0 &&
				!slices.Contains(effectiveArch(e, tc.release, tc.edition), tc.arch) {
				t.Errorf("%s %s/%s arch %q not in effective catalog arches",
					tc.os, tc.release, tc.edition, tc.arch)
			}
		})
	}
}

// sizeGiB parses a "<n>G"/"<n>M" resource string into GiB — "" yields
// ok=false so callers can tell "unset" from "unparseable".
func sizeGiB(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	mult := 1.0
	if strings.HasSuffix(s, "G") {
		s = strings.TrimSuffix(s, "G")
	} else if strings.HasSuffix(s, "M") {
		s = strings.TrimSuffix(s, "M")
		mult = 1.0 / 1024.0
	} else {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n * mult, true
}

// TestProvisionMatrixGatingCoherence pins the resource gates so a new
// or edited case cannot silently under-provision the guest or leave
// the host unprotected:
//
//   - every ubuntu-desktop-autoinstall case shares the flutter
//     installer's floor with the ubuntu-desktop parent (6G/30G) —
//     respins that omit minDisk fall back to the 20G default and the
//     installer dies mid-run;
//   - any guest disk ≥64G must declare minFreeGB — the sparse image
//     only protects the host until the installer writes tens of GB,
//     which is exactly what ENOSPC'd hosts before the field existed;
//   - a declared host floor must never exceed the guest disk itself
//     (the floor covers realistic writes, not the whole image);
//   - every minRAM/minDisk value must parse — a typo like "30g" or
//     "30 GB" would silently hit the defaults.
func TestProvisionMatrixGatingCoherence(t *testing.T) {
	for _, tc := range provisionMatrix {
		t.Run(tc.name, func(t *testing.T) {
			if tc.wantProvide == "ubuntu-desktop-autoinstall" {
				ram, okR := sizeGiB(tc.minRAM)
				disk, okD := sizeGiB(tc.minDisk)
				if !okR || ram < 6 {
					t.Errorf("minRAM %q: flutter desktop installer needs ≥6G", tc.minRAM)
				}
				if !okD || disk < 30 {
					t.Errorf("minDisk %q: flutter desktop installer needs ≥30G (20G default kills it)", tc.minDisk)
				}
			}
			if tc.minRAM != "" {
				if _, ok := sizeGiB(tc.minRAM); !ok {
					t.Errorf("minRAM %q does not parse", tc.minRAM)
				}
			}
			disk, hasDisk := sizeGiB(tc.minDisk)
			if tc.minDisk != "" && !hasDisk {
				t.Errorf("minDisk %q does not parse", tc.minDisk)
			}
			if hasDisk && disk >= 64 && tc.minFreeGB <= 0 {
				t.Errorf("minDisk %q ≥64G requires minFreeGB host floor", tc.minDisk)
			}
			if tc.minFreeGB > 0 {
				// Launch-ended cases (appliance-image, visual) never
				// provision a guest disk — their minFreeGB is a pure
				// host floor for the downloaded image, nothing to
				// compare against.
				launchEnded := tc.interactive || tc.selfCompletes
				if !hasDisk {
					if !launchEnded {
						t.Errorf("minFreeGB set but minDisk %q unset/unparseable", tc.minDisk)
					}
				} else if float64(tc.minFreeGB) > disk {
					t.Errorf("minFreeGB %d exceeds guest disk %.0fG", tc.minFreeGB, disk)
				}
			}
			// Timeout/shape coherence (QEM-037/040): every case must
			// declare sane budgets and a non-empty step contract.
			if tc.installMin <= 0 {
				t.Errorf("installMin %d — every case needs an install budget", tc.installMin)
			}
			if tc.sshMin < 0 {
				t.Errorf("sshMin %d — negative budget", tc.sshMin)
			}
			if (tc.interactive || tc.selfCompletes) && tc.sshMin != 0 {
				t.Errorf("launch-ended case has sshMin %d — these runs never reach ssh", tc.sshMin)
			}
			if len(tc.wantSteps) == 0 {
				t.Error("wantSteps empty — the case asserts nothing about the pipeline")
			}
			if tc.wantProvide == "" {
				t.Error("wantProvide empty — provider inference is unpinned")
			}
			if tc.interactive && tc.selfCompletes {
				t.Error("interactive && selfCompletes — contradictory run ends")
			}
			if tc.postReboot && (tc.interactive || tc.selfCompletes) {
				t.Error("postReboot on a launch-ended case — nothing installs to reboot")
			}
			// A postReboot case must actually assert the reboot
			// triple, otherwise the flag is decorative.
			if tc.postReboot {
				var sawVerifyPost bool
				for _, s := range tc.wantSteps {
					if s == "verify-post" {
						sawVerifyPost = true
					}
				}
				if !sawVerifyPost {
					t.Error("postReboot set but wantSteps lacks verify-post")
				}
			}
			// Launch-ended pipelines end at launch — they must not
			// declare post-launch steps as required.
			if tc.interactive || tc.selfCompletes {
				for _, s := range tc.wantSteps {
					if s == "wait-ssh" || s == "verify" || s == "seal" || s == "provision" {
						t.Errorf("launch-ended case requires post-launch step %q", s)
					}
				}
			}
		})
	}
}

// --- WAN probe (QEM-031) ---------------------------------------------------

func TestWANProbeAddrsCoverFamilies(t *testing.T) {
	// One endpoint per download family — a single point of failure
	// (or a family-specific outage) must not skip the whole suite.
	if len(wanProbeAddrs) < 3 {
		t.Fatalf("wan probe has %d endpoints, want ≥3 families", len(wanProbeAddrs))
	}
	seen := map[string]bool{}
	for _, a := range wanProbeAddrs {
		host, _, err := net.SplitHostPort(a)
		if err != nil || host == "" {
			t.Fatalf("bad probe addr %q", a)
		}
		if seen[host] {
			t.Fatalf("duplicate probe host %q", host)
		}
		seen[host] = true
	}
}

func TestWANReachableAnyEndpointWins(t *testing.T) {
	defer func() {
		wanDial = func(addr string, d time.Duration) (net.Conn, error) {
			return net.DialTimeout("tcp", addr, d)
		}
		wanRetryDelay = 2 * time.Second
	}()
	wanRetryDelay = 0
	// Only the LAST endpoint answers — earlier families being down
	// must not close the gate.
	wanDial = func(addr string, d time.Duration) (net.Conn, error) {
		if addr == wanProbeAddrs[len(wanProbeAddrs)-1] {
			return &fakeConn{}, nil
		}
		return nil, fmt.Errorf("dial %s: refused", addr)
	}
	if !wanReachable() {
		t.Fatal("reachable when one family answers")
	}
	// All endpoints down → closed gate.
	wanDial = func(addr string, d time.Duration) (net.Conn, error) {
		return nil, fmt.Errorf("dial %s: timeout", addr)
	}
	if wanReachable() {
		t.Fatal("unreachable when every endpoint fails")
	}
}

func TestEnvFailForCaseReleaseScoping(t *testing.T) {
	defer func() { os.Unsetenv("QESPEC_PROVISION_ENVFAIL_EXTRA") }()
	os.Unsetenv("QESPEC_PROVISION_ENVFAIL_EXTRA")
	has := func(ids []string, want string) bool {
		for _, id := range ids {
			if id == want {
				return true
			}
		}
		return false
	}
	// The era-scoped excuses land on cirros-0.3.x rows…
	era := envFailForCase(provisionCase{os: "cirros", release: "0.3.3"})
	for _, want := range []string{"virtio-bound", "disk-write", "auth-perms", "net-selfname"} {
		if !has(era, want) {
			t.Errorf("cirros-0.3.3 missing excuse %q (got %v)", want, era)
		}
	}
	// cirros-0.4.x picks up its own era excuses — net-dns6 and
	// disk-discard are unperformable on the 0.4 era specifically
	// (busybox v1.23 cannot express AAAA; kernel 4.4 predates
	// virtio-blk discard), verified offline against the published
	// 0.4.0 image.
	mid := envFailForCase(provisionCase{os: "cirros", release: "0.4.0"})
	for _, want := range []string{"auth-perms", "net-dns6", "disk-discard"} {
		if !has(mid, want) {
			t.Errorf("cirros-0.4.0 missing excuse %q (got %v)", want, mid)
		}
	}
	// …and the 0.5 boundary holds: busybox v1.29 parses -type=AAAA
	// and kernel 5.3 binds virtio discard, so those two MUST NOT
	// leak into the 0.5 era — only auth-perms is excused there.
	five := envFailForCase(provisionCase{os: "cirros", release: "0.5.2"})
	for _, banned := range []string{"net-dns6", "disk-discard"} {
		if has(five, banned) {
			t.Errorf("cirros-0.5.2 wrongly excused %q — era boundary leaked", banned)
		}
	}
	if !has(five, "auth-perms") {
		t.Error("cirros-0.5.2 lost its era auth-perms excuse")
	}
	// …but never on modern rows of the same family — the modern gate
	// must not weaken: only the family-level excuses apply there.
	modern := envFailForCase(provisionCase{os: "cirros", release: "0.6.3"})
	for _, banned := range []string{"virtio-bound", "disk-write", "auth-perms", "disk-discard", "net-dns6", "fs-free", "boot-space"} {
		if has(modern, banned) {
			t.Errorf("cirros-0.6.3 wrongly excused %q — release scoping leaked", banned)
		}
	}
	if !has(modern, "net-selfname") {
		t.Error("cirros-0.6.3 lost its family-level net-selfname excuse")
	}
	// Other families are untouched even when the release prefix would
	// numerically match — the os gate comes first.
	if got := envFailForCase(provisionCase{os: "alpine-cloud", release: "0.3.9"}); len(got) != 0 {
		t.Errorf("alpine-cloud-0.3.9 excuses %v, want none", got)
	}
}

// fakeConn satisfies net.Conn for the probe — only Close matters.
type fakeConn struct{}

func (fakeConn) Read(b []byte) (int, error)         { return 0, io.EOF }
func (fakeConn) Write(b []byte) (int, error)        { return len(b), nil }
func (fakeConn) Close() error                       { return nil }
func (fakeConn) LocalAddr() net.Addr                { return nil }
func (fakeConn) RemoteAddr() net.Addr               { return nil }
func (fakeConn) SetDeadline(t time.Time) error      { return nil }
func (fakeConn) SetReadDeadline(t time.Time) error  { return nil }
func (fakeConn) SetWriteDeadline(t time.Time) error { return nil }

func TestProvisionShardParsing(t *testing.T) {
	defer func() { os.Unsetenv("QESPEC_PROVISION_SHARD") }()
	cases := []struct {
		v       string
		wantIdx int
		wantN   int
	}{
		{"", 0, 1}, {"1/4", 1, 4}, {"4/4", 4, 4}, {"2/3", 2, 3},
		{"0/4", 0, 1}, {"5/4", 0, 1}, {"1/0", 0, 1}, {"x/y", 0, 1},
		{"1", 0, 1}, {" 2 / 4 ", 2, 4},
	}
	for _, c := range cases {
		os.Setenv("QESPEC_PROVISION_SHARD", c.v)
		i, n := provisionShard()
		if i != c.wantIdx || n != c.wantN {
			t.Errorf("shard %q → (%d,%d), want (%d,%d)", c.v, i, n, c.wantIdx, c.wantN)
		}
	}
}
