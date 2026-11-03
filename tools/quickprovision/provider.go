// provider.go: InstallerProvider — the per-OS strategy object. Each
// provider owns everything OS-specific: answer media, boot overrides,
// and what to undo once the installed system exists. Quicktest the
// orchestrator never embeds per-OS logic.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	// completionMode says how await-install learns the installer is
	// done: "poweroff" waits for the qemu exit the answer file
	// arranges; "serial:<regex>" watches the captured serial log for
	// a finished marker and the run kills the guest itself.
	completionMode() string
	// interactive reports whether the run ends at launch — the user
	// completes a graphical installer by hand (macOS and friends).
	interactive() bool
	// sshUser is the login the seed arranges.
	sshUser(p *Profile) string
}

func pickProvider(p *Profile) (provider, error) {
	switch p.Automation.Provider {
	case "ubuntu-autoinstall":
		return &ubuntuAutoinstall{}, nil
	case "ubuntu-desktop-autoinstall":
		return &ubuntuDesktopAutoinstall{}, nil
	case "nocloud-image":
		return &noCloudImage{}, nil
	case "debian-preseed":
		return &debianPreseed{}, nil
	case "windows-autounattend":
		return &windowsAutounattend{}, nil
	case "anaconda-kickstart":
		return &anacondaKickstart{}, nil
	case "opensuse-autoyast":
		return &opensuseAutoyast{}, nil
	case "mageia-autoinst":
		return &mageiaAutoinst{}, nil
	case "alpine-unattended":
		return &alpineUnattended{}, nil
	case "arch-pacstrap":
		return &archPacstrap{}, nil
	case "nixos-serial":
		return &nixosSerial{}, nil
	case "proxmox-autoinstall":
		return &proxmoxAutoInstall{}, nil
	case "openbsd-autoinstall":
		return &openbsdAutoinstall{}, nil
	case "freebsd-shell":
		return &freebsdShell{}, nil
	case "void-xbps":
		return &voidXbps{}, nil
	case "gentoo-stage3":
		return &gentooStage3{}, nil
	case "flatcar-ignition":
		return &flatcarIgnition{}, nil
	case "coreos-ignition":
		return &coreosIgnition{}, nil
	case "combustion":
		return &combustionConfig{}, nil
	case "ubiquity-preseed":
		return &ubiquityPreseed{}, nil
	case "slackware-live":
		return &slackwareLive{}, nil
	case "artix-basestrap":
		return &artixBasestrap{}, nil
	case "calculate-clinstall":
		return &calculateClinstall{}, nil
	case "guix-serial":
		return &guixSerial{}, nil
	case "netbsd-sets":
		return &netbsdSets{}, nil
	case "vyos-live":
		return &vyosLive{}, nil
	case "openwrt-serial":
		return &openwrtSerial{}, nil
	case "routeros-chr":
		return &routerosChr{}, nil
	case "visual":
		return &visualProvider{}, nil
	case "manual":
		return nil, fmt.Errorf(
			"%s %s has no automation provider — catalog image_type gives none; "+
				"set automation.provider to install manually-assisted", p.System.OS, p.System.Release)
	default:
		return nil, fmt.Errorf("unknown provider %q", p.Automation.Provider)
	}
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
	keys := append([]string{k.pub}, p.Identity.SSHAuthorizedKeys...)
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
		"display":       "none",
		"monitor":       "socket",
		"serial":        "socket",
		"ram":           r.p.Machine.RAM,
		"cpu_cores":     fmt.Sprint(r.p.Machine.CPUs),
		"port_forwards": fmt.Sprintf("%d:22", r.sshPort),
		"seed":          filepath.Join(r.vmDir, "seed.iso"),
		// slirp advertises this hostname over DHCP — without it the
		// guest gets the VM name and verify's uname -n check fails.
		"hostname": r.p.Identity.Hostname,
	}
	if r.p.Machine.Boot != "" {
		m["boot"] = r.p.Machine.Boot
	}
	return m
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
	got, err := extractBootfiles(iso, s.isoDir, r.vmDir,
		[]string{s.kernel, s.initrd})
	if err != nil {
		return fmt.Errorf("%s: %w", s.bootErr, err)
	}
	hash, err := pwHash(r.p)
	if err != nil {
		return fmt.Errorf("password hash: %w", err)
	}
	keys := append([]string{r.kp.pub}, r.p.Identity.SSHAuthorizedKeys...)
	if err := os.WriteFile(filepath.Join(r.artDir, s.answer),
		[]byte(s.render(r.p, hash, keys)), 0o644); err != nil {
		return err
	}
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	url := fmt.Sprintf("http://10.0.2.2:%d/%s", port, s.answer)
	r.e.progress("prepare", fmt.Sprintf("%s served at %s", s.label, url))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got[s.kernel]
	edits["initrd"] = got[s.initrd]
	edits["boot_args"] = s.bootArgs(url)
	return confSet(r.confPath, edits)
}
