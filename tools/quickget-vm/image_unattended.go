// image_unattended — unattended & generated-image builders (split of image.go).
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
	"github.com/simia-tech/crypt"
)

// customConf: create_config parity — make a VM dir from a local image
// file or URL, move it in, detect the guest OS by filename, build
// unattended Windows media when applicable, then write the .conf.
func customConf(vmPath, input, flag string) int {
	if vmPath == "" || input == "" {
		fmt.Println("customconf: <vm-path> <input> required")
		return 2
	}
	if err := os.Mkdir(vmPath, 0755); err != nil {
		fmt.Printf("ERROR! Could not create directory: %s. Please verify that it does not already exist\n", vmPath)
		return 1
	}
	input, rc := stageCustomInput(input, vmPath)
	if rc != 0 {
		return rc
	}
	fmt.Println("Creating custom VM config for " + input + ".")
	customOS, fixedISO, rc := customOSFor(strings.ToLower(input), input, flag, vmPath)
	if rc != 0 {
		return rc
	}
	fmt.Printf("Selecting OS: %s. If this is incorrect, please modify the config file to include the correct OS.\n\n", customOS)
	return mkconf(customOS, "", "", input, fixedISO, vmPath, "", "", vomFacts{})
}

// stageCustomInput lands the image inside vmPath — fetched for URLs,
// moved for local paths (extension decides before the move, so
// unsupported types are rejected without touching the file).
func stageCustomInput(input, vmPath string) (string, int) {
	if strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://") {
		input = finalURL(input)
		if !strings.HasSuffix(input, ".iso") && !strings.HasSuffix(input, ".img") {
			fmt.Println("ERROR! Only ISO,IMG and QCOW2 file types are supported for --create-config")
			return "", 1
		}
		if fetch(input, filepath.Join(vmPath, filepath.Base(input)), "") != 0 {
			return "", 1
		}
		return filepath.Base(input), 0
	}
	low := strings.ToLower(input)
	supported := strings.HasSuffix(low, ".iso") || strings.HasSuffix(low, ".img") ||
		strings.HasSuffix(low, ".qcow2") || strings.HasSuffix(low, ".vmdk") ||
		strings.HasSuffix(low, ".raw") || strings.HasSuffix(low, ".vdi")
	if !supported {
		if _, err := os.Stat(input); err != nil {
			fmt.Println("ERROR! The input must be a valid URL or path to an ISO, IMG, or QCOW2 file.")
			return "", 1
		}
		fmt.Println("ERROR! Only ISO,IMG and QCOW2 file types are supported for --create-config")
		return "", 1
	}
	if _, err := os.Stat(input); err != nil {
		fmt.Println("ERROR! The input must be a valid URL or path to an ISO, IMG, or QCOW2 file.")
		return "", 1
	}
	fmt.Println("Moving image to VM dir")
	base := filepath.Base(input)
	if err := qelib.MoveFile(input, filepath.Join(vmPath, base)); err != nil {
		fmt.Println(err)
		return "", 1
	}
	return base, 0
}

// customOSFor guesses the guest OS from the image name — windows
// also fetches virtio-win + builds the unattended media when the
// flag/ISO name asks for it.
func customOSFor(low, input, flag, vmPath string) (customOS, fixedISO string, rc int) {
	customOS = "linux"
	switch {
	case strings.Contains(low, "freebsd"):
		customOS = "freebsd"
	case strings.Contains(low, "kolibrios"):
		customOS = "kolibrios"
	case strings.Contains(low, "reactos"):
		customOS = "reactos"
	case strings.Contains(low, "windows-server"), strings.Contains(low, "eval_oemret_x"), strings.Contains(low, "eval_x"):
		customOS = "windows-server"
	case strings.Contains(low, "windows"), strings.Contains(low, "win"):
		customOS = "windows"
		if flag != "--disable-unattended" && (flag == "--unattended" || isUnattendedWindowsISO(input)) {
			fmt.Println("Creating unattended Windows installation files. To disable, pass --disable-unattended")
			fmt.Println()
			fmt.Println("Downloading VirtIO drivers...")
			// fixed_iso references virtio-win.iso in the generated
			// conf — a failed download must abort, not leave a conf
			// pointing at a missing ISO.
			if fetch("https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso",
				filepath.Join(vmPath, "virtio-win.iso"), "") != 0 {
				return "", "", 1
			}
			fixedISO = "virtio-win.iso"
			os.Remove(filepath.Join(vmPath, "unattended.iso"))
			drv := "w11"
			// *win*10* glob: "win" must precede "10" (Bash case order).
			if i := strings.Index(low, "win"); i >= 0 && strings.Contains(low[i+3:], "10") {
				drv = "w10"
			}
			if unattendedWindows(vmPath, drv, "") != 0 {
				return "", "", 1
			}
		}
	}
	return customOS, fixedISO, 0
}

// genUbuntuAutoinstall: subiquity unattended install — extract casper
// kernel+initrd, write the autoinstall user-data, build the NoCloud
// seed, and append kernel/initrd/boot_args to the conf.
// cryptSalt: random SHA512-crypt salt chars — simia-tech/crypt expects
// "$6$<salt>" as the setting string.
func cryptSalt(n int) string { return qelib.CryptSalt(n) }

func genUbuntuAutoinstall(vmPath, iso, confFile string) int {
	if !isoExtractBootfiles(iso, vmPath, "casper") {
		fmt.Println("ERROR! Could not extract casper/vmlinuz+initrd from " + iso)
		return 1
	}
	// SHA512-crypt of "quickemu" — pure-Go equivalent of
	// `openssl passwd -6 quickemu` (removes the openssl dependency).
	pwHash, err := crypt.Crypt("quickemu", "$6$"+cryptSalt(8))
	if err != nil {
		fmt.Println("ERROR! could not generate the install password hash.")
		return 1
	}
	userName := safeUsername(os.Getenv("USER"))
	// Passwordless sudo goes through autoinstall.user-data → the
	// installed system's first-boot cloud-init ("None" datasource),
	// NOT late-commands: subiquity runs late-commands via `sh -c` in
	// its own mount context where /target writes do not reach the
	// installed filesystem (verified live on 24.04: exit 0, file
	// absent from /dev/vda2). user-data is merged into the first-boot
	// userdata_raw by subiquity's UserdataController — the designed
	// extension point, and it also sets the sudoers mode correctly.
	userData := "#cloud-config\nautoinstall:\n  version: 1\n  identity:\n" +
		"    hostname: " + safeHostname(vmPath) + "\n    username: " + userName +
		"\n    password: \"" + pwHash + "\"\n  ssh:\n    install-server: true\n" +
		"    allow-pw: true\n  storage:\n    layout:\n      name: direct\n" +
		"  user-data:\n    write_files:\n" +
		"      - path: /etc/sudoers.d/" + userName + "\n" +
		"        owner: root:root\n        permissions: '0440'\n" +
		"        content: |\n          " + userName + " ALL=(ALL) NOPASSWD:ALL\n"
	if err := os.WriteFile(filepath.Join(vmPath, "user-data"), []byte(userData), 0644); err != nil {
		fmt.Println(err)
		return 1
	}
	// Verbatim: the autoinstall user-data written above must reach the
	// seed untouched — the stock template would drop the autoinstall:
	// section and the install would come up interactive.
	if rc := genSeedISOOpts(vmPath, confFile, &seedOptions{userDataVerbatim: true}); rc != 0 {
		return rc
	}
	f, err := os.OpenFile(confFile, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	if _, err := fmt.Fprintf(f, "kernel=\"%s\"\ninitrd=\"%s\"\n", vmPath+"/vmlinuz", vmPath+"/initrd"); err != nil {
		f.Close()
		fmt.Println("ERROR! Could not record kernel/initrd in " + confFile + ": " + err.Error())
		return 1
	}
	// NoCloud without s=: the seed.iso is a SECOND cdrom — /cdrom is
	// the install ISO, so s=/cdrom/ pointed the datasource at a
	// filesystem with no user-data and the install came up
	// interactive (verified live: curtin ran unattended only after
	// dropping it). ds=nocloud alone scans block devices for the
	// cidata volume label, which the seed carries.
	// console=ttyS0: the launcher's serial socket is the only
	// observable console on a headless unattended install — without
	// it kernel/curtin output goes to the (display=none) virtio-gpu
	// and progress is invisible. It only shapes the installer boot
	// cmdline; the installed system's grub is written by curtin.
	if _, err := fmt.Fprintf(f, "boot_args=\"autoinstall ds=nocloud console=ttyS0\"\n"); err != nil {
		f.Close()
		fmt.Println("ERROR! Could not record boot_args in " + confFile + ": " + err.Error())
		return 1
	}
	if err := f.Close(); err != nil {
		fmt.Println("ERROR! Could not write " + confFile + ": " + err.Error())
		return 1
	}
	fmt.Println(" - Unattended install configured (user: " + userName + ", password: quickemu)")
	return 0
}

// imageNormalize: per-OS post-download fixups (decompress, convert to
// qcow2, resize). Compression is pure Go; only qemu-img and 7z stay
// external. Returns the final image filename inside vmPath.
// normRule transforms the downloaded artifact inside the VM dir and
// returns the name the conf should reference.
type normRule func(iso, vmPath string) string

// unExt returns a rule that decompresses `iso` with fn and strips
// suffix on success.
func unExt(suffix string, fn func(string) bool) normRule {
	return func(iso, vmPath string) string {
		if strings.HasSuffix(iso, suffix) && fn(filepath.Join(vmPath, iso)) {
			return strings.TrimSuffix(iso, suffix)
		}
		return iso
	}
}

// extractFind returns a rule that extracts the archive with fn and
// re-resolves the image name inside the VM dir.
func extractFind(suffix string, fn func(string, string) bool) normRule {
	return func(iso, vmPath string) string {
		if strings.HasSuffix(iso, suffix) && fn(filepath.Join(vmPath, iso), vmPath) {
			return findISO(vmPath, iso)
		}
		return iso
	}
}

var normRules = map[string]normRule{
	"batocera": func(iso, vmPath string) string {
		iso = unExt(".gz", decompressGZ)(iso, vmPath)
		// Grow the raw image so Batocera can expand its partition.
		run("qemu-img", "resize", "-f", "raw", filepath.Join(vmPath, iso), "128G")
		return iso
	},
	"dragonflybsd": unExt(".bz2", decompressBZ2),
	"harvey":       unExt(".bz2", decompressBZ2),
	"easyos": func(iso, vmPath string) string {
		if strings.HasSuffix(iso, ".img") {
			run("qemu-img", "convert", "-f", "raw", "-O", "qcow2",
				filepath.Join(vmPath, iso), filepath.Join(vmPath, "disk.qcow2"))
			return strings.TrimSuffix(iso, ".img")
		}
		return iso
	},
	"openfyde": func(iso, vmPath string) string {
		if strings.HasSuffix(iso, ".xz") && decompressXZ(filepath.Join(vmPath, iso)) {
			iso = strings.TrimSuffix(iso, ".xz")
			run("qemu-img", "convert", "-f", "raw", "-O", "qcow2",
				filepath.Join(vmPath, iso), filepath.Join(vmPath, "disk.qcow2"))
			return "disk.qcow2"
		}
		return iso
	},
	"dietpi":      unExt(".xz", decompressXZ),
	"bastillebsd": unExt(".xz", decompressXZ),
	"mobian":      unExt(".xz", decompressXZ),
	// UBports PDK raw disk image ships xz-compressed.
	"ubuntu-touch": unExt(".xz", decompressXZ),
	// sailfish-x86 disk image ships bz2-compressed.
	"sailfish-x86": unExt(".bz2", decompressBZ2),
	// Pre-installed OS images ship as .qcow2.xz — decompress so the
	// .qcow2 suffix reaches mediaLines' disk_img branch, never an
	// attached cdrom.
	"fedora-coreos":    unExt(".xz", decompressXZ),
	"opensuse-microos": unExt(".xz", decompressXZ),
	"9front":           unExt(".gz", decompressGZ),
	"plan9":            unExt(".bz2", decompressBZ2),
	"nomadbsd":         unExt(".lzma", decompressLZMA),
	"redoxos": func(iso, vmPath string) string {
		// 0.9.0+ ships .iso.zst; 0.7.x ships .iso.gz.
		for _, ext := range [][2]string{{".zst", "zstd"}, {".gz", "gz"}} {
			if !strings.HasSuffix(iso, ext[0]) {
				continue
			}
			fn := decompressZstd
			if ext[1] == "gz" {
				fn = decompressGZ
			}
			if fn(filepath.Join(vmPath, iso)) {
				os.Remove(filepath.Join(vmPath, iso))
				return strings.TrimSuffix(iso, ext[0])
			}
			fmt.Println("ERROR! Unable to extract file.")
			return iso
		}
		return iso
	},
	"freedos":   extractFind(".zip", extractZip),
	"reactos":   extractFind(".zip", extractZip),
	"kolibrios": extractFind(".7z", extract7z),
	// Pre-imaged disks — the archive must become the VM disk, never an
	// attached cdrom (OVMF can't boot a .img.gz read as a CD). Convert
	// to a fresh disk.qcow2 so mediaLines' .qcow2 branch wires it as
	// the system disk.
	"openwrt": func(iso, vmPath string) string {
		img := unExt(".gz", decompressGZ)(iso, vmPath)
		return imgToDisk(img, vmPath)
	},
	// Virtual OS Museum machine packages: a .deb whose data.tar
	// carries the preinstalled guest disk — extract and promote the
	// disk image to the VM's system disk.
	"vom": func(iso, vmPath string) string {
		if !strings.HasSuffix(iso, ".deb") {
			return iso
		}
		if name, ok := vomExtractDisk(filepath.Join(vmPath, iso), vmPath); ok {
			os.Remove(filepath.Join(vmPath, iso))
			vomFetchCommonImages(vmPath)
			vomFetchScreenshots(vmPath, vomSlugFromImageDeb(iso))
			return name
		}
		return iso
	},
	// openSUSE Aeon appliance: .raw.xz disk image — decompress to the
	// raw payload (decompressXZ leaves the .xz behind; drop the 2GiB
	// compressed copy) and let mediaLines wire .raw as system disk.
	"opensuse-aeon": func(iso, vmPath string) string {
		if strings.HasSuffix(iso, ".xz") && decompressXZ(filepath.Join(vmPath, iso)) {
			os.Remove(filepath.Join(vmPath, iso))
			return strings.TrimSuffix(iso, ".xz")
		}
		return iso
	},
	// AROS nightly boot ISO ships as a zip wrapping the .iso — extract
	// and promote the payload so mediaLines wires it as cdrom media.
	"aros": func(iso, vmPath string) string {
		if !strings.HasSuffix(iso, ".zip") ||
			!extractZip(filepath.Join(vmPath, iso), vmPath) {
			return iso
		}
		os.Remove(filepath.Join(vmPath, iso))
		if name := findLargestExt(vmPath, ".iso"); name != "" {
			return name
		}
		return iso
	},
	// webOS OSE QEMU image: tar.bz2 carrying a bootable .wic.vmdk —
	// extract and promote it to the system disk.
	"webos-ose": func(iso, vmPath string) string {
		if !strings.HasSuffix(iso, ".tar.bz2") {
			return iso
		}
		if name, ok := tarballExtractDisk(filepath.Join(vmPath, iso), vmPath); ok {
			os.Remove(filepath.Join(vmPath, iso))
			return name
		}
		return iso
	},
	// MenuetOS M64CD downloads via Google Drive — the saved name is
	// the usercontent query string; restore the real ISO filename.
	"menuetos": func(iso, vmPath string) string {
		if strings.HasPrefix(iso, "download?") {
			const real = "M64CD-1.64.00.ISO"
			if err := os.Rename(filepath.Join(vmPath, iso),
				filepath.Join(vmPath, real)); err == nil {
				return real
			}
		}
		return iso
	},
	"mikrotik-chr": func(iso, vmPath string) string {
		if !strings.HasSuffix(iso, ".zip") ||
			!extractZip(filepath.Join(vmPath, iso), vmPath) {
			return iso
		}
		os.Remove(filepath.Join(vmPath, iso))
		if m, _ := filepath.Glob(filepath.Join(vmPath, "*.img")); len(m) > 0 {
			return imgToDisk(filepath.Base(m[0]), vmPath)
		}
		return iso
	},
}

// findLargestExt walks vmPath for the largest regular file ending in
// ext and moves it to the VM dir root, returning its basename — used
// after archive extraction when the payload may sit in a subdirectory.
func findLargestExt(vmPath, ext string) string {
	var best string
	var bestSize int64
	filepath.Walk(vmPath, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		if strings.HasSuffix(strings.ToLower(p), ext) && fi.Size() > bestSize {
			best, bestSize = p, fi.Size()
		}
		return nil
	})
	if best == "" {
		return ""
	}
	if filepath.Dir(best) != vmPath {
		if err := os.Rename(best, filepath.Join(vmPath, filepath.Base(best))); err != nil {
			return ""
		}
	}
	return filepath.Base(best)
}

// imgToDisk converts a downloaded raw disk image to disk.qcow2 in the
// VM dir — the name mediaLines maps to the system disk.
func imgToDisk(img, vmPath string) string {
	if !strings.HasSuffix(img, ".img") {
		return img
	}
	if err := run("qemu-img", "convert", "-f", "raw", "-O", "qcow2",
		filepath.Join(vmPath, img), filepath.Join(vmPath, "disk.qcow2")); err == nil {
		return "disk.qcow2"
	}
	return img
}

func imageNormalize(osName, iso, vmPath string) string {
	if rule, ok := normRules[osName]; ok {
		return rule(iso, vmPath)
	}
	return iso
}

// isUnattendedWindowsISO: retail Win10/11 ISO filename detection
// (Win10_22H2_..._x64.iso style).
var winISORx = regexp.MustCompile(`Win(10|11)_([0-9]{2}H(1|2)|[0-9]{4})_[^.]*?(x64|x32)(v[0-9])?\.iso`)

func isUnattendedWindowsISO(name string) bool {
	return winISORx.MatchString(name)
}

var winCultures = map[string][2]string{
	"Arabic": {"ar-SA", "0401"}, "Brazilian Portuguese": {"pt-BR", "0416"},
	"Bulgarian": {"bg-BG", "0402"}, "Chinese (Simplified)": {"zh-CN", "0804"},
	"Chinese (Traditional)": {"zh-TW", "0404"}, "Croatian": {"hr-HR", "041a"},
	"Czech": {"cs-CZ", "0405"}, "Danish": {"da-DK", "0406"},
	"Dutch": {"nl-NL", "0413"}, "English International": {"en-GB", "0809"},
	"Estonian": {"et-EE", "0425"}, "Finnish": {"fi-FI", "040b"},
	"French": {"fr-FR", "040c"}, "French Canadian": {"fr-CA", "0c0c"},
	"German": {"de-DE", "0407"}, "Greek": {"el-GR", "0408"},
	"Hebrew": {"he-IL", "040d"}, "Hungarian": {"hu-HU", "040e"},
	"Italian": {"it-IT", "0410"}, "Japanese": {"ja-JP", "0411"},
	"Korean": {"ko-KR", "0412"}, "Latvian": {"lv-LV", "0426"},
	"Lithuanian": {"lt-LT", "0427"}, "Norwegian": {"nb-NO", "0414"},
	"Polish": {"pl-PL", "0415"}, "Portuguese": {"pt-PT", "0816"},
	"Romanian": {"ro-RO", "0418"}, "Russian": {"ru-RU", "0419"},
	"Serbian Latin": {"sr-Latn-RS", "081a"}, "Slovak": {"sk-SK", "041b"},
	"Slovenian": {"sl-SI", "0424"}, "Spanish": {"es-ES", "0c0a"},
	"Spanish (Mexico)": {"es-MX", "080a"}, "Swedish": {"sv-SE", "041d"},
	"Thai": {"th-TH", "041e"}, "Turkish": {"tr-TR", "041f"},
	"Ukrainian": {"uk-UA", "0422"},
}

// winDriverPathsXML emits the DriverPaths block. Windows assigns
// optical-drive letters by device-enumeration order, which shifts
// with the attached media — a single hardcoded letter silently drops
// every virtio driver when it guesses wrong. Only virtio-win.iso
// carries these directories, so listing each driver under every
// plausible letter (D:–H:) costs a few KB and Setup skips the paths
// that don't exist.
func winDriverPathsXML(driverDir string) string {
	cats := []string{"qemufwcfg", "vioinput", "vioscsi", "viostor",
		"vioserial", "viorng", "NetKVM", "viofs", "Balloon"}
	var b strings.Builder
	n := 0
	add := func(letter, cat string) {
		n++
		fmt.Fprintf(&b, `        <PathAndCredentials wcm:action="add" wcm:keyValue="%d">
          <Path>%s:\%s\%s\amd64</Path>
        </PathAndCredentials>
`, n, letter, cat, driverDir)
	}
	for _, c := range cats {
		for _, l := range []string{"D", "E", "F", "G", "H"} {
			add(l, c)
		}
	}
	if driverDir == "w10" {
		for _, l := range []string{"D", "E", "F", "G", "H"} {
			add(l, "qxldod")
		}
	}
	return b.String()
}

// unattendedWindows: write autounattend.xml (culture + driver dir
// substitutions), download the SPICE guest tools, and build
// unattended.iso via mkisofs.
func unattendedWindows(vmPath, driverDir, i18n string) int {
	dir := filepath.Join(vmPath, "unattended")
	os.MkdirAll(dir, 0755)
	if driverDir == "" {
		driverDir = "w10"
	}
	cult := [2]string{"en-US", "0409"}
	if c, ok := winCultures[i18n]; ok {
		cult = c
	}
	xml := strings.ReplaceAll(unattendXML, "${CULTURE}", cult[0])
	xml = strings.ReplaceAll(xml, "${LANGID}", cult[1])
	xml = strings.ReplaceAll(xml, "${DRIVER_DIR}", driverDir)
	xml = strings.ReplaceAll(xml, "${DRIVER_PATHS}", winDriverPathsXML(driverDir))
	if err := os.WriteFile(filepath.Join(dir, "autounattend.xml"), []byte(xml), 0644); err != nil {
		fmt.Println(err)
		return 1
	}
	fmt.Println("Downloading Spice drivers...")
	// autounattend.xml runs msiexec on these files — a failed fetch
	// must abort rather than ship an ISO missing promised drivers.
	if fetch("https://www.spice-space.org/download/windows/spice-webdavd/spice-webdavd-x64-latest.msi",
		filepath.Join(dir, "spice-webdavd-x64-latest.msi"), "") != 0 {
		return 1
	}
	if fetch("https://www.spice-space.org/download/windows/vdagent/vdagent-win-0.10.0/spice-vdagent-x64-0.10.0.msi",
		filepath.Join(dir, "spice-vdagent-x64-0.10.0.msi"), "") != 0 {
		return 1
	}
	fmt.Println("Making unattended.iso")
	iso := filepath.Join(vmPath, "unattended.iso")
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		files["/"+filepath.ToSlash(rel)] = p
		return nil
	})
	if err == nil {
		// Rebuild-safe: unattended.iso is regenerated per run.
		err = qelib.WriteISO9660(iso, "unattended", files, true)
	}
	if err != nil {
		fmt.Println("ERROR! Could not build unattended.iso: " + err.Error())
		return 1
	}
	return 0
}
