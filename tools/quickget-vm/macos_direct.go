// macos_direct.go: direct-download payload rescue for the releases
// Apple delisted from every sucatalog index. Around the Catalina
// launch (sept→nov 2019, wayback snapshots verify) the pre-high-sierra
// full installers vanished from all merged catalogs, and delisting is
// terminal — probe-verified: an indexed product's payload answers 200
// while a delisted one answers 404, so no archived catalog snapshot
// can resurrect the URLs. The same installers survive as direct
// downloads on Apple's support CDN (HT211683) — dmg-wrapped packages
// carrying the full .app — except mavericks, which never got a direct
// link; its payload comes from an archive.org copy of the App Store
// installer, pinned to the community-documented InstallESD sha1.
//
// The container chain peels InstallMacOSX.dmg → xar pkg → gzipped
// cpio payload → .app/Contents/SharedSupport/InstallESD.dmg (+ its
// chunklist), which then rides the exact payload path the sucatalog
// pieces would: quickprovision's watcher stages them into "macOS
// Install Data" over the slirp seed server.
package main

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// macosDirectSource: one direct-download full installer. esdSHA1
// pins the extracted InstallESD.dmg — the integrity anchor that
// makes even the non-Apple mavericks host safe: the bytes are the
// ones the community checksums document for Apple's own installer.
type macosDirectSource struct {
	url     string
	esdSHA1 string
}

// macosLegacyDirect: the delisted releases and where their installers
// live now. Lion/mountain-lion are Apple's 2021 free re-release;
// yosemite/el-capitan/sierra are the HT211683 support-download dmgs
// (206-probed live); mavericks is the archive.org zip of the App
// Store .app — the only one never re-published by Apple.
var macosLegacyDirect = map[string]macosDirectSource{
	"lion": {
		url:     "https://updates.cdn-apple.com/2021/macos/041-7683-20210614-E610947E-C7CE-46EB-8860-D26D71F0D3EA/InstallMacOSX.dmg",
		esdSHA1: "79e39ccb6f8a8c40e500be55a9bf8de0275bd669",
	},
	"mountainlion": {
		url:     "https://updates.cdn-apple.com/2021/macos/031-0627-20210614-90D11F33-1A65-42DD-BBEA-E1D9F43A6B3F/InstallMacOSX.dmg",
		esdSHA1: "b8fa63882f06b52eb73f6ecc6661858de32e70e9",
	},
	"mavericks": {
		url:     "https://archive.org/download/install-os-x-mavericks_app/Install%20OS%20X%20Mavericks.zip",
		esdSHA1: "73cdd9440fe5efa79763f5461ec4ad9a59cdd1df",
	},
	"yosemite": {
		url:     "http://updates-http.cdn-apple.com/2019/cert/061-41343-20191023-02465f92-3ab5-4c92-bfe2-b725447a070d/InstallMacOSX.dmg",
		esdSHA1: "bb8d0f0da204afb244ec5928402b083166ae73f9",
	},
	"elcapitan": {
		url:     "http://updates-http.cdn-apple.com/2019/cert/061-41424-20191024-218af9ec-cf50-4516-9011-228c78eda3d2/InstallMacOSX.dmg",
		esdSHA1: "732f873cbcf38d9e544e659d2429bd4444416cda",
	},
	"sierra": {
		url:     "http://updates-http.cdn-apple.com/2019/cert/061-39476-20191023-48f365f4-0015-4c41-9f44-39d3d2aca067/InstallOS.dmg",
		esdSHA1: "ad57937cf83b1ef874f64b9518f026e1fcdf7b7a",
	},
}

// macosLegacyPayload fetches and peels the release's direct-download
// installer into the payload pieces the provider expects in dir:
// InstallESD.dmg (>1 GB, so payloadNeeds closes) plus its chunklist
// when the container carries one. Returns 0 on success.
func macosLegacyPayload(release, dir string) int {
	src, ok := macosLegacyDirect[release]
	if !ok {
		return 1
	}
	work, err := os.MkdirTemp(dir, ".legacy-extract-")
	if err != nil {
		fmt.Println("ERROR! legacy payload workspace:", err)
		return 1
	}
	defer os.RemoveAll(work)
	base := filepath.Base(strings.SplitN(src.url, "?", 2)[0])
	base = strings.ReplaceAll(base, "%20", " ")
	container := filepath.Join(work, base)
	fmt.Printf("Downloading %s legacy installer\n", release)
	fmt.Println(" - URL: " + src.url)
	if err := macDownload(src.url, container); err != nil {
		fmt.Println("ERROR! legacy installer download:", err)
		return 1
	}
	fmt.Println(" - peeling installer container (dmg/pkg/cpio layers)")
	esd, chunk, err := peelInstallESD(container, work)
	if err != nil {
		fmt.Println("ERROR! legacy payload extract:", err)
		return 1
	}
	if src.esdSHA1 != "" {
		fmt.Println(" - verifying InstallESD.dmg sha1")
		sum, err := fileSHA1(esd)
		if err != nil {
			fmt.Println("ERROR! InstallESD.dmg hash:", err)
			return 1
		}
		if !strings.EqualFold(sum, src.esdSHA1) {
			fmt.Printf("ERROR! InstallESD.dmg sha1 %s != pinned %s\n",
				sum, src.esdSHA1)
			return 1
		}
	}
	if err := os.Rename(esd, filepath.Join(dir, "InstallESD.dmg")); err != nil {
		if !seedCopy(esd, filepath.Join(dir, "InstallESD.dmg")) {
			fmt.Println("ERROR! staging InstallESD.dmg into the VM dir")
			return 1
		}
	}
	if chunk != "" {
		if err := os.Rename(chunk, filepath.Join(dir, "InstallESD.chunklist")); err != nil {
			_ = seedCopy(chunk, filepath.Join(dir, "InstallESD.chunklist"))
		}
	}
	fmt.Println(" - installer payload is ready (legacy direct download).")
	return 0
}

// peelInstallESD walks container layers down to the payload pieces:
//   - zip (mavericks): the .app tree is plain members — unzip and walk
//   - dmg (the five Apple directs): 7z decodes the UDZO volume and the
//     InstallMacOSX.pkg inside, whose xar heap carries InstallESD.dmg
//     as a raw byte range the pure-Go reader copies out selectively
//
// Returns the paths of InstallESD.dmg and its chunklist ("" when the
// container carries none) inside work.
func peelInstallESD(container, work string) (string, string, error) {
	tree := filepath.Join(work, "tree")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		return "", "", err
	}
	if strings.HasSuffix(container, ".zip") {
		if !extractZip(container, tree) {
			return "", "", fmt.Errorf("zip extract failed for %s", container)
		}
		if esd := findFile(tree, "InstallESD.dmg"); esd != "" {
			return esd, findFile(tree, "InstallESD.chunklist"), nil
		}
		return "", "", fmt.Errorf("no InstallESD.dmg inside %s", container)
	}
	if !extract7zBin(container, tree) {
		return "", "", fmt.Errorf("dmg extract failed for %s", container)
	}
	// The .app may sit loose in the volume (some dmgs), but the
	// documented HT211683 shape wraps it in Install*.pkg.
	if esd := findFile(tree, "InstallESD.dmg"); esd != "" {
		return esd, findFile(tree, "InstallESD.chunklist"), nil
	}
	pkg := firstNested(tree)
	if pkg == "" {
		// el-capitan/sierra dmgs are GPT-partitioned volumes: the
		// first pass yields the partition blobs, not the file tree,
		// so the HFS partition needs a second 7z pass of its own.
		inner, err := extractHFSBlob(tree, work)
		if err != nil {
			return "", "", err
		}
		if inner != "" {
			if esd := findFile(inner, "InstallESD.dmg"); esd != "" {
				return esd, findFile(inner, "InstallESD.chunklist"), nil
			}
			pkg = firstNested(inner)
		}
	}
	if pkg == "" {
		return "", "", fmt.Errorf("no installer pkg inside %s", container)
	}
	return xarExtractPieces(pkg, tree)
}

// extractHFSBlob extracts the HFS partition blob a GPT-partitioned
// dmg's first 7z pass leaves behind (N.hfs, multi-GB). Returns the
// inner tree dir, or "" when the first pass carried no such blob.
func extractHFSBlob(tree, work string) (string, error) {
	blob := ""
	var size int64
	_ = filepath.Walk(tree, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if strings.HasSuffix(filepath.Base(p), ".hfs") && info.Size() > size {
			blob, size = p, info.Size()
		}
		return nil
	})
	if blob == "" {
		return "", nil
	}
	inner := filepath.Join(work, "hfs-tree")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		return "", err
	}
	if !extract7zBin(blob, inner) {
		return "", fmt.Errorf("hfs partition extract failed for %s", blob)
	}
	return inner, nil
}

// firstNested picks the next container candidate inside dir — the
// pkg the dmg wrapped, or the Payload the pkg wrapped.
func firstNested(dir string) string {
	var pkg, payload string
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		base := filepath.Base(p)
		switch {
		case strings.HasSuffix(base, ".pkg") && pkg == "":
			pkg = p
		case base == "Payload" && payload == "":
			payload = p
		}
		return nil
	})
	if pkg != "" {
		return pkg
	}
	return payload
}

// findFile locates base anywhere under dir, biggest first so a stub
// never shadows the real payload.
func findFile(dir, base string) string {
	best := ""
	var bestSize int64
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || filepath.Base(p) != base {
			return nil
		}
		if info.Size() > bestSize {
			best, bestSize = p, info.Size()
		}
		return nil
	})
	return best
}

// extract7zBin shells to the host 7z — the dmg/xar/cpio formats sit
// outside the pure-Go sevenzip reader's coverage, mirroring the
// module's bsdtar/7z fallback for UDF ISOs.
func extract7zBin(arc, dir string) bool {
	for _, bin := range []string{"7z", "7za", "7zz"} {
		if err := run(bin, "x", "-y", "-o"+dir, arc); err == nil {
			return true
		}
	}
	return false
}

// fileSHA1 streams the file's sha1 — the pinned integrity anchor.
func fileSHA1(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
