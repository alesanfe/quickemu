// provider.go: InstallerProvider — the per-OS strategy object. Each
// provider owns everything OS-specific: answer media, boot overrides,
// and what to undo once the installed system exists. Quicktest the
// orchestrator never embeds per-OS logic.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
	"github.com/simia-tech/crypt"
)

// provider adapts a just-downloaded VM (conf + image) so one launch
// produces an installed, reachable system.
type provider interface {
	id() string
	// prepare writes seed media and rewrites the conf for the
	// automated boot (kernel overrides, seed, port forwards, headless
	// display, serial+monitor sockets for observability).
	prepare(r *runCtx) error
	// dropConfKeys are the conf keys to remove before the installed
	// system's first boot — whatever would re-trigger the installer.
	dropConfKeys() []string
	// postInstallFiles are vmDir files to delete at reconfigure —
	// media the launcher auto-attaches on every boot (unattended.iso)
	// that must not outlive the install.
	postInstallFiles() []string
	// needsSecondBoot reports whether the run must stop the install
	// boot and relaunch (ISO installers) or boots straight into the
	// final system (pre-imaged disks).
	needsSecondBoot() bool
	// completion says how await-install learns the installer is done —
	// a typed plan, not a "serial:<regex>" string the consumer would
	// re-parse (a misspelt prefix silently degrades to poweroff and
	// the run waits out the timeout for an exit that never comes).
	completion() completion
	// interactive reports whether the run ends at launch — the user
	// completes a graphical installer by hand (macOS and friends).
	interactive() bool
	// sshUser is the login the seed arranges.
	sshUser(p *Profile) string
}

// sshBootstrapper is implemented by providers whose guest image ships a
// fixed bootstrap account instead of a cloud-init seed — the run key is
// not authorized until a first SSH login installs it. The runner calls
// bootstrapSSH after launch and before wait-ssh; implementations must
// leave the guest reachable with r.kp authorized for sshUser(p).
type sshBootstrapper interface {
	// bootstrapSSH bridges the guest's built-in credentials to the
	// run's ephemeral key + requested identity. It runs once per launch
	// and must be idempotent (resume replays the step).
	bootstrapSSH(ctx context.Context, r *runCtx) error
}

// completionKind enumerates the install-completion signals.
type completionKind int

const (
	// completePoweroff waits for the qemu exit the answer file arranges.
	completePoweroff completionKind = iota
	// completeWebhook watches for the .install-done marker an installer
	// webhook POSTs to the seed server (or a poweroff — first wins).
	completeWebhook
	// completeSerial watches the captured serial log for a finished
	// regex; on match the run kills the guest itself.
	completeSerial
)

// completion is the provider's install-completion plan: kind selects
// the await mechanism, serialRegex the marker pattern when kind is
// completeSerial. failRegex, when set, is scanned in serial.log once
// the completion wait returns — a match means the installer aborted
// and its poweroff must not count as success (anaconda's
// non-interactive failure path powers off exactly like a finished
// install does). abortRegex, when set, is scanned in serial.log
// DURING the completion wait itself — a match means the installer
// has crashed into an unrecoverable interactive state (subiquity's
// error shell, casper's netboot fallback) that neither powers off
// nor prints the finish marker, so the wait fails immediately
// instead of burning the whole install timeout on a dead guest.
type completion struct {
	kind        completionKind
	serialRegex string
	failRegex   string
	abortRegex  string
	// minDwell overrides the global minPoweroffDwell floor for
	// installers that legitimately finish faster than 30s — k3os's
	// config-url install partitions+copies the squashfs and powers
	// off in ~25s on virtio, tripping the boot-crash guard. Zero
	// keeps the default.
	minDwell time.Duration
}

// providerCtors maps the automation.provider token to its
// implementation constructor.
var providerCtors = map[string]func() provider{
	"ubuntu-autoinstall":         func() provider { return &ubuntuAutoinstall{} },
	"ubuntu-desktop-autoinstall": func() provider { return &ubuntuDesktopAutoinstall{} },
	"nocloud-image":              func() provider { return &noCloudImage{} },
	"debian-preseed":             func() provider { return &debianPreseed{} },
	"windows-autounattend":       func() provider { return &windowsAutounattend{} },
	"anaconda-kickstart":         func() provider { return &anacondaKickstart{} },
	"photon-kickstart":           func() provider { return &photonKickstart{} },
	"opensuse-autoyast":          func() provider { return &opensuseAutoyast{} },
	"mageia-autoinst":            func() provider { return &mageiaAutoinst{} },
	"alpine-unattended":          func() provider { return &alpineUnattended{} },
	"arch-pacstrap":              func() provider { return &archPacstrap{} },
	"nixos-serial":               func() provider { return &nixosSerial{} },
	"proxmox-autoinstall":        func() provider { return &proxmoxAutoInstall{} },
	"openbsd-autoinstall":        func() provider { return &openbsdAutoinstall{} },
	"freebsd-shell":              func() provider { return &freebsdShell{} },
	"void-xbps":                  func() provider { return &voidXbps{} },
	"gentoo-stage3":              func() provider { return &gentooStage3{} },
	"flatcar-ignition":           func() provider { return &flatcarIgnition{} },
	"coreos-ignition":            func() provider { return &coreosIgnition{} },
	"combustion":                 func() provider { return &combustionConfig{} },
	"ubiquity-preseed":           func() provider { return &ubiquityPreseed{} },
	"slackware-live":             func() provider { return &slackwareLive{} },
	"artix-basestrap":            func() provider { return &artixBasestrap{} },
	"calculate-clinstall":        func() provider { return &calculateClinstall{} },
	"guix-serial":                func() provider { return &guixSerial{} },
	"netbsd-sets":                func() provider { return &netbsdSets{} },
	"vyos-live":                  func() provider { return &vyosLive{} },
	"openwrt-serial":             func() provider { return &openwrtSerial{} },
	"kairos-configurl":           func() provider { return &kairosConfigURL{} },
	"harvester-configurl":        func() provider { return &harvesterConfigURL{} },
	"rancheros-configurl":        func() provider { return &rancherosConfigURL{} },
	"turnkey-live":               func() provider { return &turnkeyLive{} },
	"turnkey-clone":              func() provider { return &turnkeyClone{} },
	"solus-clone":                func() provider { return &solusClone{} },
	"parrot-live":                func() provider { return &parrotLive{} },
	"casper-clone":               func() provider { return &casperClone{} },
	"live-clone":                 func() provider { return &liveClone{} },
	"knoppix-clone":              func() provider { return &knoppixClone{} },
	"k3os-configurl":             func() provider { return &k3osConfigURL{} },
	"hardenedbsd-shell":          func() provider { return &hardenedBSDShell{} },
	"ultramarine-live":           func() provider { return &ultramarineLive{} },
	"routeros-chr":               func() provider { return &routerosChr{} },
	"macos-recovery":             func() provider { return &macosRecovery{} },
	"macos-golden":               func() provider { return &macosGolden{} },
	"appliance-image":            func() provider { return &applianceImage{} },
	"kiwi-raw":                   func() provider { return &kiwiRaw{} },
	"visual":                     func() provider { return &visualProvider{} },
	// attach has no conf to pin via TOML — findVMConf(--dir) resolves
	// it; --attach <target> pins instead.
	"attach": func() provider { return &attachProvider{} },
}

func pickProvider(p *Profile) (provider, error) {
	if p.Automation.Provider == "manual" {
		return nil, fmt.Errorf(
			"%s %s has no automation provider — catalog image_type gives none; "+
				"set automation.provider to install manually-assisted", p.System.OS, p.System.Release)
	}
	if ctor, ok := providerCtors[p.Automation.Provider]; ok {
		return ctor(), nil
	}
	return nil, fmt.Errorf("unknown provider %q", p.Automation.Provider)
}

// extractCandidates tries each {dir, file, file...} ISO layout until
// one extracts — boot-file names differ across distros (flatcar's
// kernel is vmlinuz-a, gentoo's is gentoo.igz, void ships an
// initramfs…). First entry to succeed wins.
func extractCandidates(iso, vmDir string, cands [][]string) (map[string]string, error) {
	var last error
	for _, c := range cands {
		if len(c) < 2 {
			continue
		}
		if got, err := extractBootfiles(iso, c[0], vmDir, c[1:]); err == nil {
			return got, nil
		} else {
			last = err
		}
	}
	return nil, last
}

// yamlQ quotes a scalar for inline YAML. user-data is generated text —
// the values come from a validated profile, but quoting defends
// against colons/spaces all the same.
func yamlQ(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// pwHash resolves the profile password to a SHA512-crypt hash —
// empty password yields a locked-but-key-only account hash of a
// random secret so nothing is guessable.
func pwHash(p *Profile) (string, error) {
	pw := p.Identity.Password
	if pw == "" {
		pw = qelib.CryptSalt(24)
	}
	return crypt.Crypt(pw, "$6$"+qelib.CryptSalt(8))
}

// authKeysYAML renders the run key + profile keys as a YAML list.
func authKeysYAML(p *Profile, k *keypair) string {
	keys := append(k.pubLines(), p.Identity.SSHAuthorizedKeys...)
	var b strings.Builder
	for _, key := range keys {
		fmt.Fprintf(&b, "      - %s\n", strings.TrimSpace(key))
	}
	return b.String()
}

// baseMetaData is the NoCloud meta-data every provider emits. It is
// JSON rather than YAML: cloud-init accepts both (JSON ⊂ YAML) but
// cirros-init feeds meta-data to json2fstree and rejects anything
// else. The public-keys map is EC2-style metadata that installs the
// run key for the guest's default user (CirrOS: cirros).
func baseMetaData(p *Profile, r *runCtx) string {
	md, _ := json.Marshal(map[string]any{
		"instance-id":    r.runID,
		"local-hostname": p.Identity.Hostname,
		"public-keys":    map[string]string{"quickprovision": strings.TrimSpace(r.kp.pub)},
	})
	return string(md) + "\n"
}

// commonConfEdits: the headless/observable launch every provider
// wants — no display, HMP+QMP+serial sockets for automation, the
// profile's resources and the SSH forward.
func commonConfEdits(r *runCtx) map[string]string {
	m := map[string]string{
		// VNC surface instead of bare -display none: QMP screendump
		// then yields real frames for failure diagnostics and
		// interactive installs (QP-INF-008). Loopback-only, display
		// 0 → TCP 5900, no GL cost. A free display is probed so two
		// concurrent runs (or a user VM already on :0) don't collide —
		// screendump goes over QMP, never this TCP port.
		"display":    "vnc",
		"vnc_listen": freeVNCDisplay(),
		// viewer=none: the launch path refuses to boot without an
		// installed GUI viewer (spicy default) unless the conf opts
		// out — a provisioned guest is automation-driven headless, so
		// the host needing spice-gtk at all is wrong (and false on a
		// bare CI runner: launch dies before qemu even starts).
		// viewer=none emits -display none; the -vnc server above is
		// independent of the local UI and keeps serving screendumps.
		"viewer":        "none",
		"monitor":       "socket",
		"serial":        "socket",
		"ram":           r.p.Machine.RAM,
		"cpu_cores":     fmt.Sprint(tcgFloorCPUs(r)),
		"port_forwards": fmt.Sprintf("%d:22", r.sshPort),
		"seed":          filepath.Join(r.vmDir, "seed.iso"),
		// slirp advertises this hostname over DHCP — without it the
		// guest gets the VM name and verify's uname -n check fails.
		"hostname": r.p.Identity.Hostname,
	}
	if r.p.Machine.Boot != "" {
		m["boot"] = r.p.Machine.Boot
	}
	if r.p.Machine.SecureBoot {
		m["secureboot"] = "on"
	}
	return m
}

// fixupSerialConsole retargets console=ttyS0 boot args to the serial
// device the machine actually exposes: aarch64's virt machine wires
// -serial to the PL011 (ttyAMA0), not the x86 16550 — a cmdline that
// only names ttyS0 leaves the kernel printing to a nonexistent port
// (alpine-arm64's run showed the UEFI banner, then silence for the
// whole 45m install window). Runs after every provider's prepare so
// the ~100 hardcoded console=ttyS0 sites stay untouched.
func (r *runCtx) fixupSerialConsole() error {
	if r.p.System.Arch != "arm64" && r.p.System.Arch != "aarch64" {
		return nil
	}
	args := confGet(r.confPath, "boot_args")
	if args == "" || !strings.Contains(args, "console=ttyS0") {
		return nil
	}
	args = strings.ReplaceAll(args, "console=ttyS0", "console=ttyAMA0")
	return confSet(r.confPath, map[string]string{"boot_args": args})
}

// freeVNCDisplay returns "host:display" for the lowest VNC display
// whose TCP port (5900+display) is bindable on loopback — i.e. free
// for QEMU to claim. A bind probe is authoritative where a dial is
// not: a listening server with a full accept backlog still refuses
// new connects, which a dial would misread as "port free". Falls back
// to :0 when every probed display is taken, preserving the historical
// single-VM behaviour.
func freeVNCDisplay() string {
	for d := 0; d < 32; d++ {
		addr := fmt.Sprintf("127.0.0.1:%d", 5900+d)
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			ln.Close()
			return fmt.Sprintf("127.0.0.1:%d", d)
		}
	}
	return "127.0.0.1:0"
}

// seedBootSpec describes a DVD-boot answer-file provider: the loader
// kernel+initrd live inside the install ISO, the rendered answer file
// is served to the guest over slirp's 10.0.2.2 HTTP and the kernel
// cmdline points at it.
type seedBootSpec struct {
	noISO    string // error suffix when the conf has no iso=
	isoDir   string // ISO directory holding the loader pair
	kernel   string // loader kernel filename → conf kernel=
	initrd   string // loader initrd filename → conf initrd=
	bootErr  string // extractBootfiles error prefix
	answer   string // answer-file name written into the artifacts dir
	label    string // progress label for the served file
	render   func(p *Profile, hash string, keys []string) string
	bootArgs func(url string) string
	// embedAnswerInInitrd, when non-empty, is the cpio path the
	// rendered answer file is injected into inside the loader initrd
	// (e.g. drakx all.rdz). The seed HTTP server is skipped and
	// bootArgs receives an empty url — the provider points
	// kickstart=/… at the in-guest path instead. Needed when the
	// installer fetches its answer file before any network exists
	// (Mageia 9 stage1 never brings up net for met:cdrom).
	embedAnswerInInitrd string
	// defaultBoot is applied as conf boot= only when the profile
	// leaves Machine.Boot empty — e.g. drakx auto_allocate cannot
	// satisfy its UEFI ESP requirement on this path, so mageia
	// defaults to a BIOS install unless the user asked for efi.
	defaultBoot string
	// alts are fallback {dir,kernel,initrd} layouts tried in order
	// when the primary pair is absent — live-anaconda ISOs (ultramarine)
	// keep the loader under boot/ with an initramfs.img name.
	alts []seedBootLayout
	// tcgUpdates, when set, stages an anaconda updates.img alongside
	// the answer file and appends inst.updates= to boot_args whenever
	// the install VM will emulate — the TCG-only dbus
	// service_start_timeout raise in anaconda_updates.go. Only the
	// kickstart provider sets it: the payload is anaconda-specific.
	tcgUpdates bool
}

// seedBootLayout is one {isoDir,kernel,initrd} candidate inside a
// seedBootSpec.
type seedBootLayout struct {
	isoDir string
	kernel string
	initrd string
}

// prepareSeedBoot is the shared prepare() for ISO-boot answer-file
// providers (kickstart, drakx auto_inst, autoyast): extract the loader
// pair off the DVD, render+serve the answer file and point boot_args
// at it.
func prepareSeedBoot(r *runCtx, s seedBootSpec) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — %s", r.confPath, s.noISO)
	}
	iso = resolveConfPath(r.confPath, iso)
	layouts := append([]seedBootLayout{{s.isoDir, s.kernel, s.initrd}}, s.alts...)
	var got map[string]string
	var kern, init string
	var err error
	for _, l := range layouts {
		if got, err = extractBootfiles(iso, l.isoDir, r.vmDir,
			[]string{l.kernel, l.initrd}); err == nil {
			kern, init = l.kernel, l.initrd
			break
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", s.bootErr, err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...)
	answer := []byte(s.render(r.p, hash, keys))
	if err := os.WriteFile(filepath.Join(r.artDir, s.answer),
		answer, 0o644); err != nil {
		return err
	}
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got[kern]
	edits["initrd"] = got[init]
	if s.defaultBoot != "" && r.p.Machine.Boot == "" {
		edits["boot"] = s.defaultBoot
	}
	var url string
	if s.embedAnswerInInitrd != "" {
		if err := injectInitramfsFile(got[init], s.embedAnswerInInitrd,
			answer, 0o644); err != nil {
			return fmt.Errorf("embed %s in initrd: %w",
				s.embedAnswerInInitrd, err)
		}
		r.e.progress("prepare", fmt.Sprintf(
			"%s embedded in initrd as %s", s.label, s.embedAnswerInInitrd))
	} else {
		// The seed handler default-denies anything outside
		// seedPublicFiles — an unlisted answer name would 404 the
		// guest's installer loop for hours. Fail here, in seconds.
		if !seedPublicFiles[s.answer] {
			return fmt.Errorf("answer file %q not in seed allowlist "+
				"— the guest would fetch a 404", s.answer)
		}
		port, srv, err := startSeedHTTPServer(r.artDir)
		if err != nil {
			return err
		}
		r.seedSrv = srv
		url = fmt.Sprintf("http://10.0.2.2:%d/%s", port, s.answer)
		r.e.progress("prepare", fmt.Sprintf("%s served at %s", s.label, url))
	}
	args := s.bootArgs(url)
	if s.tcgUpdates && url != "" {
		extra, err := tcgAnacondaUpdates(r,
			strings.TrimSuffix(url, "/"+s.answer))
		if err != nil {
			return err
		}
		if extra != "" {
			r.e.progress("prepare",
				"anaconda dbus timeout raised for TCG via updates.img")
			args += extra
		}
	}
	// aarch64 anaconda must boot with EFI services or platform.py's
	// get_platform() raises SystemError at Storage-module import —
	// the -kernel stub provides none. A generated ESP carrying the
	// ISO's shim+grub plus these same args gives AAVMF something to
	// chain-load; failure keeps the -kernel path (no regression).
	if s.tcgUpdates && isARM64Conf(r.confPath) {
		if esp, err := buildAnacondaESP(r, iso, got[kern], got[init], args); err == nil {
			// "" scrubs the key from the conf entirely (confSet drops
			// empty values) — a stale kernel= from an earlier prepare
			// would re-trigger directKernel and lose EFI again.
			edits["kernel"], edits["initrd"] = "", ""
			edits["boot_esp"] = esp
			// -cpu max makes AAVMF's DXE phase pathological under TCG
			// (10+ min without reaching BdsDxe, verified live on this
			// host) — neoverse-v1 keeps ARMv8.4+SVE for el8..el10 while
			// firmware completes in seconds. Only pinned when no model
			// is set, and quirkCPU only applies it under TCG.
			if confGet(r.confPath, "tcg_cpu_model") == "" {
				edits["tcg_cpu_model"] = "neoverse-v1"
			}
			args = ""
		} else {
			r.e.progress("prepare",
				"aarch64 ESP boot unavailable: "+err.Error()+" — keeping -kernel")
		}
	}
	edits["boot_args"] = args
	return confSet(r.confPath, edits)
}
