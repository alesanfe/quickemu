// providers_select_test.go — offline tests of the mainstream-OS
// providers: autounattend/preseed/desktop-autoinstall rendering,
// provider selection per catalog OS, completion modes, interactive
// step trimming and the serial-marker wait.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- inference + metadata ----------------------------------------------
func TestInferProviderMainstream(t *testing.T) {
	cases := map[string]string{
		"ubuntu-server":              "ubuntu-autoinstall",
		"ubuntu":                     "ubuntu-desktop-autoinstall",
		"ubuntu-unity":               "casper-clone",
		"ubuntucinnamon":             "ubiquity-preseed",
		"ubuntudde":                  "casper-clone",
		"debian":                     "debian-preseed",
		"kali":                       "debian-preseed",
		"devuan":                     "live-clone",
		"debian-edu":                 "debian-preseed",
		"windows":                    "windows-autounattend",
		"windows-server":             "windows-autounattend",
		"macos":                      "macos-recovery",
		"alma":                       "anaconda-kickstart",
		"centos":                     "anaconda-kickstart",
		"centos-stream":              "anaconda-kickstart",
		"rockylinux":                 "anaconda-kickstart",
		"oraclelinux":                "anaconda-kickstart",
		"tencentos":                  "anaconda-kickstart",
		"anolis":                     "anaconda-kickstart",
		"eurolinux":                  "anaconda-kickstart",
		"opencloudos":                "anaconda-kickstart",
		"openeuler":                  "anaconda-kickstart",
		"springdale":                 "anaconda-kickstart",
		"ultramarine":                "ultramarine-live",
		"opensuse-slowroll":          "opensuse-autoyast",
		"archlinux":                  "arch-pacstrap",
		"nethserver":                 "anaconda-kickstart",
		"ovirt-node":                 "anaconda-kickstart",
		"koozali":                    "anaconda-kickstart",
		"proxmox-ve":                 "proxmox-autoinstall",
		"proxmox-backup-server":      "proxmox-autoinstall",
		"proxmox-mail-gateway":       "proxmox-autoinstall",
		"proxmox-datacenter-manager": "proxmox-autoinstall",
		"nixos":                      "nixos-serial",
		"guix":                       "guix-serial",
		"openbsd":                    "openbsd-autoinstall",
		"freebsd":                    "freebsd-shell",
		"netbsd":                     "netbsd-sets",
		"void":                       "void-xbps",
		"gentoo":                     "gentoo-stage3",
		"flatcar":                    "flatcar-ignition",
		"fedora-coreos":              "coreos-ignition",
		"parabola":                   "arch-pacstrap",
		"linuxmint":                  "ubiquity-preseed",
		"zorin":                      "ubiquity-preseed",
		"bodhi":                      "ubiquity-preseed",
		"xubuntu":                    "ubuntu-desktop-autoinstall",
		"ubuntu-mate":                "ubuntu-desktop-autoinstall",
		"ubuntu-budgie":              "ubuntu-desktop-autoinstall",
		"ubuntustudio":               "ubuntu-desktop-autoinstall",
		"edubuntu":                   "ubuntu-desktop-autoinstall",
		"slackware":                  "slackware-live",
		"artixlinux":                 "artix-basestrap",
		"calculate-linux":            "calculate-clinstall",
		"nobara":                     "live-clone",
		"risios":                     "ultramarine-live",
		"securityonion":              "anaconda-kickstart",
		"freepbx":                    "anaconda-kickstart",
		"elastix":                    "debian-preseed",
		"issabel":                    "anaconda-kickstart",
		"fedoracore":                 "anaconda-kickstart",
		"parrotsec":                  "parrot-live",
		"canaima":                    "debian-preseed",
		"bosslinux":                  "debian-preseed",
		"openmediavault":             "debian-preseed",
		"yunohost":                   "debian-preseed",
		"turnkey":                    "turnkey-live",
		"turnkeylinux":               "turnkey-live",
		"linuxlite":                  "casper-clone",
		"backbox":                    "ubiquity-preseed",
		"mythbuntu":                  "casper-clone",
		"hamonikr":                   "ubiquity-preseed",
		"ubuntukylin":                "ubuntu-desktop-autoinstall",
		"hardenedbsd":                "hardenedbsd-shell",
		"vyos":                       "vyos-live",
		"openwrt":                    "openwrt-serial",
		"mikrotik-chr":               "routeros-chr",
	}
	for osName, want := range cases {
		var p Profile
		p.System.OS = osName
		if got := inferProvider(&p); got != want {
			t.Fatalf("%s → %q, want %q", osName, got, want)
		}
	}
	// fedora is edition-aware: Server + Everything netinst run
	// anaconda, spins are live.
	var srv, ev, wk Profile
	srv.System.OS, srv.System.Edition = "fedora", "Server"
	ev.System.OS, ev.System.Edition = "fedora", "Everything"
	wk.System.OS, wk.System.Edition = "fedora", "Workstation"
	if inferProvider(&srv) != "anaconda-kickstart" {
		t.Fatal("fedora Server → kickstart")
	}
	if inferProvider(&ev) != "anaconda-kickstart" {
		t.Fatal("fedora Everything netinst → kickstart")
	}
	if inferProvider(&wk) != "live-clone" {
		t.Fatal("fedora Workstation is a live image → live-clone")
	}
	// qubes runs anaconda with documented kickstart support.
	var q Profile
	q.System.OS = "qubes"
	if inferProvider(&q) != "anaconda-kickstart" {
		t.Fatal("qubes → kickstart")
	}
	// debian: only installer editions run d-i; DE editions are live.
	var dNet, dLive Profile
	dNet.System.OS, dNet.System.Edition = "debian", "netinst"
	dLive.System.OS, dLive.System.Edition = "debian", "gnome"
	if inferProvider(&dNet) != "debian-preseed" {
		t.Fatal("debian netinst → preseed")
	}
	if inferProvider(&dLive) != "live-clone" {
		t.Fatal("debian live → live-clone")
	}
	// debian-cloud: genericcloud carries cloud-init and takes the
	// NoCloud seed; the nocloud edition ships neither cloud-init nor
	// even an sshd binary (verified on the debian-11 nocloud qcow2 —
	// serial root login only), so its honest ceiling is the
	// appliance acquire+launch shape.
	var dcGen, dcNo Profile
	dcGen.System.OS, dcGen.System.Edition = "debian-cloud", "genericcloud"
	dcNo.System.OS, dcNo.System.Edition = "debian-cloud", "nocloud"
	if inferProvider(&dcGen) != "nocloud-image" {
		t.Fatal("debian-cloud genericcloud → nocloud-image")
	}
	if inferProvider(&dcNo) != "appliance-image" {
		t.Fatal("debian-cloud nocloud (cloud-init-less) → appliance-image")
	}
	// devuan: the netinst edition runs d-i; desktop-live does not.
	var dvNet, dvLive Profile
	dvNet.System.OS, dvNet.System.Edition = "devuan", "netinst"
	dvLive.System.OS = "devuan"
	if inferProvider(&dvNet) != "debian-preseed" {
		t.Fatal("devuan netinst → preseed")
	}
	if inferProvider(&dvLive) != "live-clone" {
		t.Fatal("devuan desktop-live → live-clone")
	}
	// mageia: only the classic DVD runs drakx auto_inst; Live does not.
	var mgDVD, mgLive Profile
	mgDVD.System.OS, mgDVD.System.Edition = "mageia", "DVD"
	mgLive.System.OS, mgLive.System.Edition = "mageia", "Plasma"
	if inferProvider(&mgDVD) != "mageia-autoinst" {
		t.Fatal("mageia DVD → mageia-autoinst")
	}
	if inferProvider(&mgLive) != "live-clone" {
		t.Fatal("mageia Live → live-clone")
	}
	// turnkeylinux is release-gated: <=18.x ships di-live (no
	// unattended mode) → squashfs clone; 19+ has tkl-installer.
	var tk18, tk19, tkLatest Profile
	tk18.System.OS, tk18.System.Release = "turnkeylinux", "18.1"
	tk19.System.OS, tk19.System.Release = "turnkeylinux", "19.0"
	tkLatest.System.OS, tkLatest.System.Release = "turnkey", "latest"
	if inferProvider(&tk18) != "turnkey-clone" {
		t.Fatalf("turnkeylinux 18.1 → %q, want turnkey-clone",
			inferProvider(&tk18))
	}
	if inferProvider(&tk19) != "turnkey-live" {
		t.Fatalf("turnkeylinux 19.0 → %q, want turnkey-live",
			inferProvider(&tk19))
	}
	if inferProvider(&tkLatest) != "turnkey-live" {
		t.Fatalf("turnkey latest → %q, want turnkey-live",
			inferProvider(&tkLatest))
	}
	// freepbx is release-gated: PBX17 moved to Sangoma-Debian media
	// (d-i preseed); 16 and older stayed CentOS-anaconda.
	var fp17, fp16 Profile
	fp17.System.OS, fp17.System.Release = "freepbx", "17"
	fp16.System.OS, fp16.System.Release = "freepbx", "16"
	if inferProvider(&fp17) != "debian-preseed" {
		t.Fatalf("freepbx 17 → %q, want debian-preseed",
			inferProvider(&fp17))
	}
	if inferProvider(&fp16) != "anaconda-kickstart" {
		t.Fatalf("freepbx 16 → %q, want anaconda-kickstart",
			inferProvider(&fp16))
	}
	// trisquel: only netinst runs d-i.
	var tNet, tLive Profile
	tNet.System.OS, tNet.System.Edition = "trisquel", "netinst"
	tLive.System.OS, tLive.System.Edition = "trisquel", "mate"
	if inferProvider(&tNet) != "debian-preseed" {
		t.Fatal("trisquel netinst → preseed")
	}
	if inferProvider(&tLive) != "live-clone" {
		t.Fatal("trisquel live → live-clone")
	}
	// opensuse: tumbleweed/leap autoyast; microos is nocloud-image.
	var leap, micro Profile
	leap.System.OS, leap.System.Release = "opensuse", "16.0"
	micro.System.OS, micro.System.Release = "opensuse", "microos"
	if inferProvider(&leap) != "opensuse-autoyast" {
		t.Fatal("opensuse 16.0 → autoyast")
	}
	if inferProvider(&micro) != "visual" {
		t.Fatal("opensuse release microos (DVD selfinstall) → visual")
	}
	// opensuse-microos the catalog OS resolves the OpenStack-Cloud
	// qcow2 — the only MicroOS variant carrying cloud-init.
	var mos Profile
	mos.System.OS = "opensuse-microos"
	if inferProvider(&mos) != "nocloud-image" {
		t.Fatal("opensuse-microos qcow2 → nocloud-image")
	}
	// alpine: unattended verified on v3.19–v3.22; v3.23+ fails inside
	// setup-alpine on real KVM (apk trigger fchdir/127) → visual.
	var a19, a18, a24 Profile
	a19.System.OS, a19.System.Release = "alpine", "v3.22"
	a18.System.OS, a18.System.Release = "alpine", "v3.18"
	a24.System.OS, a24.System.Release = "alpine", "v3.24"
	if inferProvider(&a19) != "alpine-unattended" {
		t.Fatal("alpine v3.22 → unattended")
	}
	if inferProvider(&a18) != "visual" {
		t.Fatal("alpine v3.18 → visual")
	}
	if inferProvider(&a24) != "visual" {
		t.Fatal("alpine v3.24 → visual (setup-alpine broken ≥v3.23)")
	}
	// Flavours that switched installer mid-history are release-gated:
	// ubiquity ≤23.04, the flutter/subiquity installer ≥23.10.
	var xuOld, xuNew, maOld, stNew Profile
	xuOld.System.OS, xuOld.System.Release = "xubuntu", "22.04.5"
	xuNew.System.OS, xuNew.System.Release = "xubuntu", "24.04"
	maOld.System.OS, maOld.System.Release = "ubuntu-mate", "18.04"
	stNew.System.OS, stNew.System.Release = "ubuntustudio", "24.04.5"
	if inferProvider(&xuOld) != "ubiquity-preseed" {
		t.Fatal("xubuntu 22.04 → ubiquity")
	}
	if inferProvider(&xuNew) != "ubuntu-desktop-autoinstall" {
		t.Fatal("xubuntu 24.04 → flutter autoinstall")
	}
	if inferProvider(&maOld) != "ubiquity-preseed" {
		t.Fatal("ubuntu-mate 18.04 → ubiquity")
	}
	if inferProvider(&stNew) != "ubuntu-desktop-autoinstall" {
		t.Fatal("ubuntustudio 24.04 → flutter autoinstall")
	}
	// Studio's KDE era (20.10–23.04) ran Calamares — casper-clone
	// installs it now; Xfce-era releases predate it and ran Ubiquity.
	// Kubuntu kept Ubiquity through 23.10 and went Calamares at 24.04.
	var stOld, kuOld, kuNew Profile
	stOld.System.OS, stOld.System.Release = "ubuntustudio", "22.04.5"
	kuOld.System.OS, kuOld.System.Release = "kubuntu", "22.04.5"
	kuNew.System.OS, kuNew.System.Release = "kubuntu", "24.04.5"
	if inferProvider(&stOld) != "casper-clone" {
		t.Fatal("ubuntustudio 22.04 → casper-clone (calamares era)")
	}
	if inferProvider(&kuOld) != "ubiquity-preseed" {
		t.Fatal("kubuntu 22.04 → ubiquity")
	}
	if inferProvider(&kuNew) != "casper-clone" {
		t.Fatal("kubuntu 24.04 → casper-clone (calamares)")
	}
	// KDE neon's installer follows the channel, not a version number:
	// user still ships ubiquity (22.04 LTS base) while testing and
	// unstable ride current Ubuntu development — subiquity only.
	var neUser, neTest, neUnst Profile
	neUser.System.OS, neUser.System.Release = "kdeneon", "user"
	neTest.System.OS, neTest.System.Release = "kdeneon", "testing"
	neUnst.System.OS, neUnst.System.Release = "kdeneon", "unstable"
	if inferProvider(&neUser) != "ubiquity-preseed" {
		t.Fatal("kdeneon user → ubiquity")
	}
	if inferProvider(&neTest) != "ubuntu-desktop-autoinstall" {
		t.Fatal("kdeneon testing → flutter autoinstall")
	}
	if inferProvider(&neUnst) != "ubuntu-desktop-autoinstall" {
		t.Fatal("kdeneon unstable → flutter autoinstall")
	}
	// ubuntukylin migrated with the same wave: ubiquity ≤23.04,
	// flutter ≥23.10 (empty release defaults to the new installer).
	var kyOld, kyNew Profile
	kyOld.System.OS, kyOld.System.Release = "ubuntukylin", "20.04.6"
	kyNew.System.OS, kyNew.System.Release = "ubuntukylin", "24.04"
	if inferProvider(&kyOld) != "ubiquity-preseed" {
		t.Fatal("ubuntukylin 20.04 → ubiquity")
	}
	if inferProvider(&kyNew) != "ubuntu-desktop-autoinstall" {
		t.Fatal("ubuntukylin 24.04 → flutter autoinstall")
	}
	// non-cloud-init disk images must not silently claim nocloud —
	// they boot as self-configured appliances under visual. openwrt and
	// mikrotik-chr left this bucket — they got real serial providers.
	for _, osName := range []string{"dietpi", "mobian"} {
		var p Profile
		p.System.OS = osName
		if inferProvider(&p) != "visual" {
			t.Fatalf("%s → visual, got %q", osName, inferProvider(&p))
		}
	}
}

// TestInferProviderExhaustive sweeps every catalog OS through
// inference: the result must always resolve to a selectable provider
// — never "", never an id pickProvider rejects. Catalog growth can
// never silently break the contract.
func TestInferProviderExhaustive(t *testing.T) {
	var cat struct {
		Entries []struct {
			OS string `json:"os"`
		} `json:"entries"`
	}
	// test cwd is the package dir — the catalog lives at repo root;
	// dataFile() resolves from the test binary (a /tmp path) instead.
	b, err := os.ReadFile(filepath.Join("..", "..", "catalog", "data", "catalog.json"))
	if err != nil {
		b, err = os.ReadFile(dataFile("catalog", "data", "catalog.json"))
		if err != nil {
			t.Skip("catalog not reachable")
		}
	}
	if err := json.Unmarshal(b, &cat); err != nil {
		t.Fatal(err)
	}
	if len(cat.Entries) < 300 {
		t.Fatalf("catalog shrank? %d entries", len(cat.Entries))
	}
	for _, e := range cat.Entries {
		var p Profile
		p.System.OS = e.OS
		got := inferProvider(&p)
		if got == "" {
			t.Errorf("%s → empty provider", e.OS)
			continue
		}
		p.Automation.Provider = got
		if _, err := pickProvider(&p); err != nil {
			t.Errorf("%s → %q not selectable: %v", e.OS, got, err)
		}
	}
}

func TestPickProviderNew(t *testing.T) {
	for _, name := range []string{
		"ubuntu-desktop-autoinstall", "debian-preseed",
		"windows-autounattend", "ubiquity-preseed", "slackware-live",
		"artix-basestrap", "calculate-clinstall", "guix-serial",
		"netbsd-sets", "visual"} {
		var p Profile
		p.Automation.Provider = name
		prov, err := pickProvider(&p)
		if err != nil || prov.id() != name {
			t.Fatalf("provider %s: %v", name, err)
		}
	}
}

func TestProviderMetaNew(t *testing.T) {
	w := &windowsAutounattend{}
	if !w.needsSecondBoot() || w.interactive() ||
		w.completion().kind != completePoweroff {
		t.Fatal("windows meta")
	}
	if got := w.postInstallFiles(); len(got) != 1 || got[0] != "unattended.iso" {
		t.Fatalf("unattended.iso must be removed post-install: %v", got)
	}
	// fixed_iso=virtio-win.iso must survive reconfigure — the second
	// boot's FirstLogonCommands install qemu-ga from it.
	if got := w.dropConfKeys(); len(got) != 2 || got[0] != "iso" ||
		got[1] != "unattended_iso" {
		t.Fatalf("windows drop keys %v", got)
	}
	d := &debianPreseed{}
	if !d.needsSecondBoot() || d.completion().kind != completePoweroff ||
		len(d.dropConfKeys()) != 5 {
		t.Fatal("preseed meta")
	}
	u := &ubuntuDesktopAutoinstall{}
	if !u.needsSecondBoot() || u.completion().kind != completeSerial {
		t.Fatal("desktop must signal completion via serial marker")
	}
	v := &visualProvider{}
	if !v.interactive() || v.needsSecondBoot() {
		t.Fatal("visual meta")
	}
	a := &anacondaKickstart{}
	if !a.needsSecondBoot() || a.interactive() ||
		a.completion().kind != completePoweroff || len(a.dropConfKeys()) != 6 {
		t.Fatal("kickstart meta")
	}
	s := &opensuseAutoyast{}
	if !s.needsSecondBoot() || s.interactive() ||
		s.completion().kind != completePoweroff || len(s.dropConfKeys()) != 6 {
		t.Fatal("autoyast meta")
	}
	al := &alpineUnattended{}
	if !al.needsSecondBoot() || al.interactive() ||
		al.completion().kind != completeSerial ||
		al.completion().serialRegex != "__ALPINE_SETUP_DONE__" ||
		len(al.dropConfKeys()) != 5 {
		t.Fatal("alpine meta")
	}
	ar := &archPacstrap{}
	if !ar.needsSecondBoot() || ar.interactive() ||
		ar.completion().kind != completePoweroff || len(ar.dropConfKeys()) != 5 {
		t.Fatal("arch meta")
	}
	var _ serialDriver = ar // must implement the serial-driving hook
	nx := &nixosSerial{}
	if !nx.needsSecondBoot() || nx.interactive() ||
		nx.completion().kind != completePoweroff || len(nx.dropConfKeys()) != 5 {
		t.Fatal("nixos meta")
	}
	var _ serialDriver = nx
	px := &proxmoxAutoInstall{}
	if !px.needsSecondBoot() || px.interactive() ||
		px.completion().kind != completeWebhook || len(px.dropConfKeys()) != 2 {
		t.Fatal("proxmox meta")
	}
	if got := px.postInstallFiles(); len(got) != 2 ||
		got[0] != "proxmox-auto.iso" {
		t.Fatalf("prepared installer ISO must be removed post-install: %v", got)
	}
	ob := &openbsdAutoinstall{}
	if !ob.needsSecondBoot() || ob.interactive() ||
		ob.completion().kind != completeSerial {
		t.Fatal("openbsd meta")
	}
	var _ serialDriver = ob
	fb := &freebsdShell{}
	if !fb.needsSecondBoot() || fb.interactive() ||
		fb.completion().kind != completePoweroff || len(fb.dropConfKeys()) != 2 {
		t.Fatal("freebsd meta")
	}
	var _ serialDriver = fb
	vx := &voidXbps{}
	if !vx.needsSecondBoot() || vx.interactive() ||
		vx.completion().kind != completePoweroff || len(vx.dropConfKeys()) != 5 {
		t.Fatal("void meta")
	}
	var _ serialDriver = vx
	gt := &gentooStage3{}
	if !gt.needsSecondBoot() || gt.interactive() ||
		gt.completion().kind != completePoweroff || len(gt.dropConfKeys()) != 5 {
		t.Fatal("gentoo meta")
	}
	var _ serialDriver = gt
	fc := &flatcarIgnition{}
	if !fc.needsSecondBoot() || fc.interactive() ||
		fc.completion().kind != completeSerial {
		t.Fatal("flatcar meta")
	}
	var _ serialDriver = fc
	ci := &coreosIgnition{}
	if ci.needsSecondBoot() || ci.interactive() ||
		len(ci.dropConfKeys()) != 1 || ci.dropConfKeys()[0] != "extra_args" {
		t.Fatal("coreos meta")
	}
	ub := &ubiquityPreseed{}
	if !ub.needsSecondBoot() || ub.interactive() ||
		ub.completion().kind != completePoweroff || len(ub.dropConfKeys()) != 5 {
		t.Fatal("ubiquity meta")
	}
	sk := &slackwareLive{}
	if !sk.needsSecondBoot() || sk.interactive() ||
		sk.completion().kind != completeSerial ||
		sk.completion().serialRegex != "__SLACKWARE_SETUP_DONE__" ||
		len(sk.dropConfKeys()) != 5 {
		t.Fatal("slackware meta")
	}
	var _ serialDriver = sk
	ax := &artixBasestrap{}
	if !ax.needsSecondBoot() || ax.interactive() ||
		ax.completion().kind != completePoweroff || len(ax.dropConfKeys()) != 5 {
		t.Fatal("artix meta")
	}
	var _ serialDriver = ax
	cl := &calculateClinstall{}
	if !cl.needsSecondBoot() || cl.interactive() ||
		cl.completion().kind != completePoweroff || len(cl.dropConfKeys()) != 5 {
		t.Fatal("calculate meta")
	}
	var _ serialDriver = cl
	gx := &guixSerial{}
	if !gx.needsSecondBoot() || gx.interactive() ||
		gx.completion().kind != completePoweroff || len(gx.dropConfKeys()) != 5 {
		t.Fatal("guix meta")
	}
	var _ serialDriver = gx
	nb := &netbsdSets{}
	if !nb.needsSecondBoot() || nb.interactive() ||
		nb.completion().kind != completePoweroff || len(nb.dropConfKeys()) != 2 {
		t.Fatal("netbsd meta")
	}
	var _ serialDriver = nb
	vy := &vyosLive{}
	if !vy.needsSecondBoot() || vy.interactive() ||
		vy.completion().kind != completePoweroff || len(vy.dropConfKeys()) != 5 {
		t.Fatal("vyos meta")
	}
	var _ serialDriver = vy
	ow := &openwrtSerial{}
	if !ow.needsSecondBoot() || ow.interactive() ||
		ow.completion().kind != completePoweroff {
		t.Fatal("openwrt meta")
	}
	var _ serialDriver = ow
	mk := &routerosChr{}
	if !mk.needsSecondBoot() || mk.interactive() ||
		mk.completion().kind != completePoweroff {
		t.Fatal("routeros meta")
	}
	var _ serialDriver = mk
}

func TestPlanStepsVisualTrimmed(t *testing.T) {
	steps := planSteps(&visualProvider{}, &Profile{})
	want := []string{"resolve", "acquire-image", "prepare", "launch"}
	if len(steps) != len(want) {
		t.Fatalf("visual steps %v", steps)
	}
	for i := range want {
		if steps[i] != want[i] {
			t.Fatalf("visual steps %v", steps)
		}
	}
	// poweroff providers keep the full tail.
	steps = planSteps(&windowsAutounattend{}, &Profile{})
	if steps[len(steps)-1] != "seal" || len(steps) < 10 {
		t.Fatalf("windows steps %v", steps)
	}
}

// --- answer file rendering ----------------------------------------------

// TestProviderContractExhaustive walks every registered ctor and
// asserts the interface invariants: non-empty id, a completion kind
// inside the enum, and none of the metadata methods panicking on a
// zero Profile.
func TestProviderContractExhaustive(t *testing.T) {
	var p Profile
	p.Identity.Username = "u"
	for tok, ctor := range providerCtors {
		prov := ctor()
		if prov == nil {
			t.Fatalf("%s ctor returned nil", tok)
		}
		if id := prov.id(); id == "" {
			t.Fatalf("%s empty id", tok)
		}
		c := prov.completion()
		if c.kind < completePoweroff || c.kind > completeSerial {
			t.Fatalf("%s completion kind %d out of enum", tok, c.kind)
		}
		if c.kind == completeSerial && c.serialRegex == "" {
			t.Fatalf("%s serial completion without regex", tok)
		}
		// Metadata must not panic on a zero-ish profile.
		_ = prov.dropConfKeys()
		_ = prov.postInstallFiles()
		_ = prov.needsSecondBoot()
		_ = prov.interactive()
		if u := prov.sshUser(&p); u == "" {
			t.Fatalf("%s empty sshUser", tok)
		}
	}
}

// The plan preflight must flag host-incompatible profiles before the
// run commits: unknown arches, amd64-only providers on arm, and
// password-only identity that can lock the user out.
func TestPreflightWarnings(t *testing.T) {
	var p Profile
	p.System.Arch = "riscv64"
	if w := preflightWarnings(&p); len(w) != 1 || !strings.Contains(w[0], "riscv64") {
		t.Fatalf("expected unknown-arch warning, got %v", w)
	}

	p.System.Arch = "aarch64"
	p.Automation.Provider = "windows-autounattend"
	if w := preflightWarnings(&p); len(w) != 1 || !strings.Contains(w[0], "amd64") {
		t.Fatalf("expected amd64-only provider warning, got %v", w)
	}

	p.Automation.Provider = "debian-preseed"
	p.Identity.Password = "s3cret"
	if w := preflightWarnings(&p); len(w) != 1 || !strings.Contains(w[0], "SSH key") {
		t.Fatalf("expected password-without-key warning, got %v", w)
	}

	p.Identity.SSHAuthorizedKeys = []string{"ssh-ed25519 AAAA"}
	if w := preflightWarnings(&p); len(w) != 0 {
		t.Fatalf("clean profile produced warnings: %v", w)
	}

	if got := normArch("X86_64"); got != "amd64" {
		t.Fatalf("normArch(X86_64) = %q", got)
	}
	if got := normArch("arm64"); got != "aarch64" {
		t.Fatalf("normArch(arm64) = %q", got)
	}
}

// The resolution chain after static/gated: derivative aliases inherit
// the base family's installer verbatim, then catalog image_type sends
// pre-imaged appliances to appliance-image, then the nocloud
// whitelist, then visual.
func TestInferProviderChain(t *testing.T) {
	// catalogImageType resolves via QUICKEMU_DATA_DIR — point it at
	// the dev-tree root so raw/qcow2 entries resolve appliance-image.
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUICKEMU_DATA_DIR", root)
	// Derivative aliases — each shares the parent's installer.
	derivs := map[string]string{
		"kdeneon":  "ubiquity-preseed", // Ubuntu LTS + ubiquity
		"lxle":     "ubiquity-preseed", // Lubuntu respin, ubiquity era
		"ubuntuce": "ubiquity-preseed", // CE stays on ubiquity stack
		"funtoo":   "gentoo-stage3",    // Gentoo twin, same stage3 flow
		// xcp-ng is deliberately unmapped (VISTA-048): Xen multiboot2
		// installer needs the hypervisor — falls through to "visual".
	}
	for osName, want := range derivs {
		var p Profile
		p.System.OS = osName
		if got := inferProvider(&p); got != want {
			t.Fatalf("%s → %q, want %q", osName, got, want)
		}
	}
	// Pre-imaged appliances — the image IS the system; resolves via
	// catalog image_type, not the OS name.
	for _, osName := range []string{
		"batocera", "dietpi", "haos", "mobian", "libreelec",
		"postmarketos", "zimaos", "openfyde",
	} {
		var p Profile
		p.System.OS = osName
		if got := inferProvider(&p); got != "appliance-image" {
			t.Fatalf("%s → %q, want appliance-image", osName, got)
		}
	}
	// nocloud wins over appliance for cloud images that also ship a
	// qcow2/raw image_type — cloud-init takes the full pipeline.
	for _, osName := range []string{"amazonlinux", "cirros"} {
		var p Profile
		p.System.OS = osName
		if got := inferProvider(&p); got != "nocloud-image" {
			t.Fatalf("%s → %q, want nocloud-image", osName, got)
		}
	}
	// ISO live distros with no provider still end at visual —
	// slitaz ships no clonable kernel/initrd pair (probe-verified).
	var v Profile
	v.System.OS = "slitaz"
	if got := inferProvider(&v); got != "visual" {
		t.Fatalf("slitaz → %q, want visual", got)
	}
}

// appliance-image plans report non-interactive (selfCompletes): the
// run ending at launch is a finished state for a pre-imaged disk.
func TestAppliancePlanNotInteractive(t *testing.T) {
	prov := &applianceImage{}
	// QP-CORE-006: only visual is interactive — appliance reports
	// false; the launch-ends-the-run shape comes from selfCompleter.
	if prov.interactive() {
		t.Fatal("appliance must not report interactive")
	}
	s, ok := any(prov).(selfCompleter)
	if !ok || !s.selfCompletes() {
		t.Fatal("appliance must mark itself self-completing")
	}
	steps := planSteps(prov, &Profile{})
	if steps[len(steps)-1] != "launch" {
		t.Fatalf("appliance steps must end at launch, got %v", steps)
	}
}
