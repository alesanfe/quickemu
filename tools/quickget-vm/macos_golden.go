// macos_golden.go: get_macos_golden — fetch a pre-imaged, SSH-ready
// macOS qcow2 (cocoonstack/cocoon-macos golden images) instead of the
// Apple recovery flow. The guest is already installed, so the VM dir
// only needs the golden disk (as a thin overlay on a shared read-only
// base), the LongQT OpenCore bootloader and the 4M OVMF pair — then a
// plain macos conf boots straight into the final system.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// goldenImage describes one published cocoon-macos golden qcow2: the
// ghcr repo:tag it is pulled from, the immutable layer digest (verified
// before the overlay is cut) and the on-disk filename.
type goldenImage struct {
	repo   string // ghcr repo path, e.g. cocoonstack/cocoon-macos/sequoia
	tag    string // image tag — sequoia:15, tahoe:26
	digest string // sha256:… layer digest
	file   string // filename inside the VM dir / base cache
}

// goldenImages maps a macos-golden release to its published image. Only
// releases cocoon actually ships SSH-ready golden tags for are listed —
// anything else falls through to an explicit error.
var goldenImages = map[string]goldenImage{
	"sequoia": {
		repo: "cocoonstack/cocoon-macos/sequoia", tag: "15",
		digest: "sha256:57e4ffb0170231a58f698d4e9af3d2619cfe67c0124d0890c23c333302774016",
		file:   "macos-sequoia-15.qcow2",
	},
	"tahoe": {
		repo: "cocoonstack/cocoon-macos/tahoe", tag: "26",
		digest: "sha256:ecc66fe74bf52d5f52d726c1ae78dd734a5f9bff516c99dedad9ae664c39f4b5",
		file:   "macos-tahoe-26.qcow2",
	},
}

// macosGoldenRelease folds the golden qcow2 variants into the macos
// family: catalog releases `golden-sequoia`/`golden-tahoe` carry the
// prefix so `quickget macos golden-sequoia` lands here instead of the
// recovery flow. Returns the goldenImages key ("" = not golden).
func macosGoldenRelease(release string) string {
	if !strings.HasPrefix(release, "golden-") {
		return ""
	}
	if _, ok := goldenImages[strings.TrimPrefix(release, "golden-")]; ok {
		return strings.TrimPrefix(release, "golden-")
	}
	return ""
}

// goldenOpenCoreISO is the LongQT OpenCore release the golden images are
// built and verified under (cocoon-macos scripts/doctor.sh LONGQT_VER).
const goldenOpenCoreISO = "v0.7"
const goldenOpenCoreISOURL = "https://github.com/LongQT-sea/OpenCore-ISO/releases/download/" +
	goldenOpenCoreISO + "/LongQT-OpenCore-" + goldenOpenCoreISO + ".iso"

// getMacosGolden: download (or reuse the cached base of) the golden
// qcow2, overlay it into the VM dir, fetch the LongQT OpenCore + 4M
// OVMF firmware, then emit a macos-golden conf that boots the installed
// system. The 12–15 GiB base stays pristine in the shared base cache;
// each VM gets only a thin overlay on top.
func getMacosGolden(release, dir, arch string) int {
	gi, ok := goldenImages[release]
	if !ok {
		fmt.Printf("ERROR! No golden image for macos-golden %s (have: sequoia, tahoe)\n", release)
		return 1
	}
	if dir == "" {
		dir = "macos-golden-" + release
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Println(err)
		return 1
	}

	// 1) Golden qcow2 → shared read-only base + per-VM overlay at
	//    disk.qcow2. A cached base skips the ~12 GiB download entirely.
	baseName := baseImageName("macos-golden", release, arch)
	base := filepath.Join(baseCacheDir(), baseName)
	dst := filepath.Join(dir, "disk.qcow2")
	if _, err := os.Stat(dst); err != nil {
		if _, berr := os.Stat(base); berr != nil || !qcowMagic(base) {
			src := filepath.Join(dir, ".golden-download.qcow2")
			if rc := ghcrFetchGolden(gi, src); rc != 0 {
				return rc
			}
			if _, err := makeOverlay(src, dst, baseName); err != nil {
				fmt.Println("overlay: " + err.Error())
				return 1
			}
			os.Remove(src)
			fmt.Println(" - Golden base cached read-only at " + base)
		} else if err := qemuImg("create", "-f", "qcow2", "-b", base, "-F", "qcow2", dst); err != nil {
			fmt.Println("overlay: " + err.Error())
			return 1
		}
	}

	// 2) Firmware: LongQT OpenCore.qcow2 + the 4M OVMF pair under the
	//    filenames checkMacFirmware and the launcher expect in the dir.
	if rc := macosGoldenFirmware(dir); rc != 0 {
		return rc
	}
	if noConf {
		return 0
	}
	// 3) Conf: the catalog exposes golden images as macos releases
	//    `golden-<release>`; the release prefix routes osTweaks to the
	//    golden CPU recipe while guest_os stays "macos".
	return mkconf("macos", "golden-"+release, "", "disk.qcow2", "", dir, arch, catalogTagsFor("macos", "golden-"+release, ""), vomFacts{}, cloudInitFlag)
}

// ghcrFetchGolden downloads the golden qcow2 blob into dest, verifying
// the published sha256. ghcr needs an anonymous bearer token and serves
// the blob as a single (throttled) stream — Range resume keeps a dropped
// connection from restarting 12 GiB. A pre-staged QE_FETCH_SEED copy
// short-circuits the whole download for e2e reruns.
func ghcrFetchGolden(gi goldenImage, dest string) int {
	part := dest + ".part"
	// Seed/stash fast-path: a complete verified copy already on disk.
	if st, err := os.Stat(dest); err == nil && st.Size() > 1<<30 {
		if verifySHA256File(dest, gi.digest) == nil {
			return 0
		}
	}
	if d := os.Getenv("QE_FETCH_SEED"); d != "" {
		if seedStage(filepath.Join(d, gi.file), part) {
			// A digest-matching seed is already the verified payload:
			// install it without touching ghcr — offline-safe, and a
			// read-only stash hardlink could never be reopened
			// O_WRONLY by the fetcher anyway.
			if verifySHA256File(part, gi.digest) == nil {
				fmt.Println(" - Staged " + gi.file + " from seed")
				if err := os.Rename(part, dest); err == nil {
					return 0
				}
			} else {
				// Staged seed failed verification — drop this name
				// only (the stash keeps its own inode) and download.
				os.Remove(part)
			}
		}
	}
	tok, err := ghcrToken(gi.repo)
	if err != nil {
		fmt.Println("ghcr token: " + err.Error())
		return 1
	}
	blob := fmt.Sprintf("https://ghcr.io/v2/%s/blobs/%s", gi.repo, gi.digest)
	fmt.Printf("Downloading %s golden image (tag %s)\n", gi.repo, gi.tag)
	if ghcrFetchOnce(tok, blob, part) != 0 {
		return 1
	}
	if err := verifySHA256File(part, gi.digest); err != nil {
		fmt.Println("golden image " + gi.file + " digest mismatch: " + err.Error())
		return 1
	}
	if err := os.Rename(part, dest); err != nil {
		fmt.Println(err)
		return 1
	}
	return 0
}

// ghcrToken mints the anonymous pull token ghcr requires for blob GETs.
func ghcrToken(repo string) (string, error) {
	u := "https://ghcr.io/token?scope=repository:" + repo + ":pull"
	resp, err := httpProbe.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var v struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil || v.Token == "" {
		return "", fmt.Errorf("empty ghcr token (HTTP %d)", resp.StatusCode)
	}
	return v.Token, nil
}

// ghcrFetchOnce streams one Range-resumed GET of the blob into part.
// Mirrors fetchOnce's staging semantics: append from the bytes already
// on disk, treat 416 (range past EOF) as complete; the caller checks
// the whole-file digest afterwards.
func ghcrFetchOnce(tok, url, part string) int {
	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	for {
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			return 1
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/octet-stream")
		if have > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		}
		resp, err := httpDL.Do(req)
		if err != nil {
			return 1
		}
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0 {
			resp.Body.Close()
			return 0 // already complete
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			resp.Body.Close()
			return 1
		}
		// Open for append only once a body is actually coming: a
		// seed-staged .part may be a read-only stash hardlink, which
		// the 416 path above never needs to write.
		f, err := os.OpenFile(part, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			resp.Body.Close()
			return 1
		}
		n, err := io.Copy(f, resp.Body)
		f.Close()
		resp.Body.Close()
		have += n
		if err != nil {
			// Dropped mid-body: loop resumes from the new offset.
			continue
		}
		// Clean EOF on a 200 (no range support) or a satisfied 206.
		if resp.StatusCode == http.StatusOK || n == 0 {
			return 0
		}
	}
}

// verifySHA256File checks a file against a "sha256:<hex>" digest.
func verifySHA256File(path, digest string) error {
	hexPart := strings.TrimPrefix(digest, "sha256:")
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != hexPart {
		return fmt.Errorf("sha256 %s != %s", got, hexPart)
	}
	return nil
}

// macosGoldenFirmware drops LongQT OpenCore.qcow2 + the 4M OVMF pair into
// the VM dir under the names checkMacFirmware and the launcher expect.
// OVMF comes from the host's ovmf package (the same source
// cocoon-macos uses); the 4M build is required — the 2M recovery pair
// lacks the varstore Sequoia/Tahoe NVRAM needs.
func macosGoldenFirmware(dir string) int {
	oc := filepath.Join(dir, "OpenCore.qcow2")
	if _, err := os.Stat(oc); err != nil {
		iso := filepath.Join(dir, "LongQT-OpenCore-"+goldenOpenCoreISO+".iso")
		if _, err := os.Stat(iso); err != nil {
			fmt.Println("Downloading LongQT OpenCore " + goldenOpenCoreISO)
			if fetch(goldenOpenCoreISOURL, iso, "") != 0 {
				return 1
			}
		}
		if rc := bakeOpenCoreQcow2(iso, oc); rc != 0 {
			return rc
		}
	}
	if rc := macosGoldenOVMF(dir); rc != 0 {
		return rc
	}
	return 0
}

// macosGoldenOVMF copies the host's 4M OVMF code/vars into the VM dir
// under the launcher-expected names. cocoon-macos requires the same
// host package, so a missing file is a hard error, not a silent 2M
// fallback that would fail to boot the golden image.
func macosGoldenOVMF(dir string) int {
	code := filepath.Join(dir, "OVMF_CODE.fd")
	vars := filepath.Join(dir, "OVMF_VARS-1920x1080.fd")
	if _, err := os.Stat(code); err != nil {
		if !copyOVMFFile("OVMF_CODE_4M.fd", code) {
			fmt.Println("ERROR! OVMF 4M firmware not found — install the ovmf package " +
				"(provides /usr/share/OVMF/OVMF_*_4M.fd) or set QE_FIRMWARE_DIR")
			return 1
		}
	}
	if _, err := os.Stat(vars); err != nil {
		if !copyOVMFFile("OVMF_VARS_4M.fd", vars) {
			fmt.Println("ERROR! OVMF 4M vars firmware not found — install the ovmf package")
			return 1
		}
	}
	return 0
}

// ovmfSearchPaths are the distro locations the 4M build may live under,
// plus $QE_FIRMWARE_DIR (the devshell/Nix override quickemu-launch uses).
var ovmfSearchPaths = []string{
	"/usr/share/OVMF",
	"/usr/share/edk2",
	"/usr/share/qemu",
}

// copyOVMFFile finds srcName under the OVMF search paths (or
// QE_FIRMWARE_DIR) and copies it to dst. False when absent.
func copyOVMFFile(srcName, dst string) bool {
	candidates := []string{}
	if d := os.Getenv("QE_FIRMWARE_DIR"); d != "" {
		candidates = append(candidates, filepath.Join(d, srcName))
	}
	for _, d := range ovmfSearchPaths {
		candidates = append(candidates, filepath.Join(d, srcName))
	}
	for _, c := range candidates {
		if err := copyFile(c, dst); err == nil {
			return true
		}
	}
	return false
}

// bakeOpenCoreQcow2 builds the GPT+ESP qcow2 the launcher boots: a 384M
// qcow2 carrying one EFI system partition (FAT32) populated with the
// LongQT ISO's EFI_RELEASE/EFI tree. File-based (xorriso/mtools/sgdisk/
// qemu-img) — no loop/nbd mount needed, matching cocoon's doctor.sh.
func bakeOpenCoreQcow2(iso, out string) int {
	for _, tool := range []string{"xorriso", "mformat", "mcopy", "sgdisk", "qemu-img"} {
		if _, err := exec.LookPath(tool); err != nil {
			fmt.Printf("bakeOpenCore: missing tool %s\n", tool)
			return 1
		}
	}
	tmp, err := os.MkdirTemp("", "oc-efi-")
	if err != nil {
		return 1
	}
	defer os.RemoveAll(tmp)

	// Extract EFI_RELEASE/EFI — xorriso writes the dir's *contents*
	// (BOOT/, OC/, …) directly into efiDir.
	efiDir := filepath.Join(tmp, "efi")
	if err := os.MkdirAll(efiDir, 0o755); err != nil {
		return 1
	}
	if outb, err := execCommand("xorriso", "-osirrox", "on", "-indev", iso,
		"-extract", "/EFI_RELEASE/EFI", efiDir).CombinedOutput(); err != nil {
		fmt.Printf("bakeOpenCore: xorriso extract failed: %v\n%s\n", err, outb)
		return 1
	}

	// GPT disk + EFI system partition at sector 2048 (1MiB).
	raw := filepath.Join(tmp, "oc.raw")
	if err := qemuImg("create", "-f", "raw", raw, "384M"); err != nil {
		fmt.Println("bakeOpenCore: " + err.Error())
		return 1
	}
	if outb, err := execCommand("sgdisk", "-Z", raw).CombinedOutput(); err != nil {
		fmt.Printf("bakeOpenCore: sgdisk zap: %v\n%s\n", err, outb)
		return 1
	}
	if outb, err := execCommand("sgdisk", "-n", "1:2048:0", "-t", "1:ef00", "-c", "1:EFI", raw).CombinedOutput(); err != nil {
		fmt.Printf("bakeOpenCore: sgdisk partition: %v\n%s\n", err, outb)
		return 1
	}
	// FAT32 filesystem inside the partition — mtools @@offset addresses
	// the partition region of the raw image directly (no mount needed).
	const espOff = "1048576" // sector 2048 * 512
	if outb, err := execCommand("mformat", "-i", raw+"@@"+espOff, "-F", "-v", "EFI", "::").CombinedOutput(); err != nil {
		fmt.Printf("bakeOpenCore: mformat: %v\n%s\n", err, outb)
		return 1
	}
	// mcopy -s SRC ::/EFI copies SRC's contents onto the ESP as /EFI/…
	if outb, err := execCommand("mcopy", "-s", "-o", "-i", raw+"@@"+espOff, efiDir, "::/EFI").CombinedOutput(); err != nil {
		fmt.Printf("bakeOpenCore: mcopy: %v\n%s\n", err, outb)
		return 1
	}
	if err := qemuImg("convert", "-O", "qcow2", raw, out); err != nil {
		fmt.Println("bakeOpenCore: " + err.Error())
		return 1
	}
	return 0
}
