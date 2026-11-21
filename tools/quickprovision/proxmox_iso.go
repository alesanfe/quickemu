// proxmox_iso.go: acquisition of proxmox-auto-install-assistant —
// the official Proxmox tool that rewrites an installer ISO for
// automated installation (auto-installer-mode.toml + embedded
// answer.toml + an "Automated Installation" boot entry). The stock
// ISO cannot self-configure: unconfigured.sh only enters auto mode
// when /cdrom/auto-installer-mode.toml exists, and that file must
// live inside the installer media itself.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// proxmoxAISEnv holds the resolved tool locations for one prepare —
// package vars so tests can stub the network/toolchain.
var (
	// proxmoxAIBinPath, when set, skips discovery entirely.
	proxmoxAIBinPath string
	// proxmoxAICacheDir overrides the download cache root.
	proxmoxAICacheDir string
	// proxmoxAIHTTPClient is the downloader; tests inject a fake.
	proxmoxAIHTTPClient = &http.Client{Timeout: 120 * time.Second}
	// proxmoxAIDebBase lists the Debian dists tried, in order, when
	// resolving the .deb name from the pool listing.
	proxmoxAIDebDists = []string{"trixie", "bookworm", "forky"}
)

// proxmoxAutoInstallAssistant locates a runnable
// proxmox-auto-install-assistant binary: PATH first (a distro package
// or a previous manual install wins), then the per-user cache where
// prepare downloads and extracts the official .deb. Returns the
// binary path.
func proxmoxAutoInstallAssistant() (string, error) {
	if proxmoxAIBinPath != "" {
		return proxmoxAIBinPath, nil
	}
	if p, err := exec.LookPath("proxmox-auto-install-assistant"); err == nil {
		return p, nil
	}
	cache := proxmoxAICache()
	bin := filepath.Join(cache, "proxmox-auto-install-assistant")
	if st, err := os.Stat(bin); err == nil && !st.IsDir() &&
		st.Mode()&0o111 != 0 {
		return bin, nil
	}
	if err := fetchProxmoxAIAssistant(cache); err != nil {
		return "", err
	}
	if st, err := os.Stat(bin); err != nil || st.Mode()&0o111 == 0 {
		return "", fmt.Errorf("proxmox-auto-install-assistant: fetched but %s not executable", bin)
	}
	return bin, nil
}

// proxmoxAICache is the download cache root — user cache dir by
// default, overridable for tests and odd XDG setups.
func proxmoxAICache() string {
	if proxmoxAICacheDir != "" {
		return proxmoxAICacheDir
	}
	d, err := os.UserCacheDir()
	if err != nil || d == "" {
		d = os.TempDir()
	}
	return filepath.Join(d, "quickprovision", "proxmox-auto-install-assistant")
}

var proxmoxAIDebRe = regexp.MustCompile(
	`proxmox-auto-install-assistant_([0-9][^/"]*?)_amd64\.deb`)

// fetchProxmoxAIAssistant resolves the newest .deb name from the
// Proxmox pve-no-subscription pool listing, downloads it and extracts
// just the installer binary into cache.
func fetchProxmoxAIAssistant(cache string) error {
	var debURL string
	for _, dist := range proxmoxAIDebDists {
		listURL := fmt.Sprintf(
			"http://download.proxmox.com/debian/pve/dists/%s/"+
				"pve-no-subscription/binary-amd64/", dist)
		body, err := proxmoxAIGet(listURL)
		if err != nil {
			continue
		}
		if m := proxmoxAIDebRe.FindSubmatch(body); m != nil {
			debURL = strings.TrimSuffix(listURL, "/") + "/" +
				string(m[0])
			break
		}
	}
	if debURL == "" {
		return fmt.Errorf("proxmox-auto-install-assistant: no .deb found "+
			"in the Proxmox Debian pool (tried %s)",
			strings.Join(proxmoxAIDebDists, ", "))
	}
	deb, err := proxmoxAIGet(debURL)
	if err != nil {
		return fmt.Errorf("download %s: %w", debURL, err)
	}
	bin, err := extractProxmoxAIBin(deb)
	if err != nil {
		return fmt.Errorf("extract %s: %w", debURL, err)
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return err
	}
	out := filepath.Join(cache, "proxmox-auto-install-assistant")
	// Random O_EXCL temp name — a predictable ".tmp" suffix would let
	// a planted symlink in the cache dir redirect the write.
	tf, err := os.CreateTemp(cache, ".ai-*")
	if err != nil {
		return err
	}
	tmp := tf.Name()
	if _, err := tf.Write(bin); err != nil {
		tf.Close()
		os.Remove(tmp)
		return err
	}
	if err := tf.Chmod(0o755); err != nil {
		tf.Close()
		os.Remove(tmp)
		return err
	}
	if err := tf.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, out)
}

// proxmoxAIGet fetches a small text/binary resource — listings are
// HTML, the .deb is ~1.5MB.
func proxmoxAIGet(url string) ([]byte, error) {
	resp, err := proxmoxAIHTTPClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

// extractProxmoxAIBin pulls usr/bin/proxmox-auto-install-assistant
// out of a .deb (ar archive → data.tar.* → tar member). dpkg-deb is
// preferred when present; the ar|tar pipeline covers minimal hosts.
func extractProxmoxAIBin(deb []byte) ([]byte, error) {
	// ar member headers: "<name>/ <decimal size>\n" padded to even.
	var dataTar []byte
	for off := 8; off+60 <= len(deb); {
		hdr := deb[off : off+60]
		name := strings.TrimSpace(string(hdr[0:16]))
		size := 0
		if _, err := fmt.Sscanf(string(hdr[48:58]), "%d", &size); err != nil ||
			size < 0 || off+60+size > len(deb) {
			break
		}
		body := deb[off+60 : off+60+size]
		if strings.HasPrefix(name, "data.tar") {
			dataTar = body
			break
		}
		off += 60 + size
		if size%2 == 1 {
			off++
		}
	}
	if len(dataTar) == 0 {
		return nil, fmt.Errorf("no data.tar.* member in .deb")
	}
	raw, err := decompressTar(dataTar)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Name == "./usr/bin/proxmox-auto-install-assistant" ||
			hdr.Name == "usr/bin/proxmox-auto-install-assistant" {
			return io.ReadAll(io.LimitReader(tr, 32<<20))
		}
	}
	return nil, fmt.Errorf("binary not found in .deb data.tar")
}

// decompressTar sniffs the payload compression (xz/gz/zstd/none) and
// returns the raw tar stream. xz has no stdlib reader — dpkg-deb or
// the xz CLI covers Debian hosts; everywhere else gz/zst/none work.
func decompressTar(b []byte) ([]byte, error) {
	switch {
	case bytes.HasPrefix(b, []byte{0xfd, '7', 'z', 'X', 'Z', 0}):
		cmd := exec.Command("xz", "-dc")
		cmd.Stdin = bytes.NewReader(b)
		if out, err := cmd.Output(); err == nil {
			return out, nil
		}
		return nil, fmt.Errorf("data.tar.xz needs the xz tool")
	case bytes.HasPrefix(b, []byte{0x1f, 0x8b}):
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return io.ReadAll(zr)
	case bytes.HasPrefix(b, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		zr, err := zstd.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return io.ReadAll(zr.IOReadCloser())
	default:
		return b, nil
	}
}

// prepareProxmoxISO rewrites the installer ISO for automated
// installation: auto-installer-mode.toml selecting ISO mode, the
// answer.toml embedded at /answer.toml, the first-boot script via
// --on-first-boot, and an "Automated Installation" boot entry — all
// via the official tool, which owns the El Torito/bootloader details
// a hand-rolled ISO edit would get wrong.
func prepareProxmoxISO(srcISO, answerFile, firstBootFile, outISO, tmpDir string) error {
	bin, err := proxmoxAutoInstallAssistant()
	if err != nil {
		return err
	}
	if _, err := exec.LookPath("xorriso"); err != nil {
		return fmt.Errorf("proxmox autoinstall needs xorriso on PATH " +
			"(prepare-iso uses it to rewrite the ISO)")
	}
	args := []string{
		"prepare-iso", srcISO,
		"--fetch-from", "iso",
		"--answer-file", answerFile,
		"--on-first-boot", firstBootFile,
		"--output", outISO,
		"--tmp", tmpDir,
	}
	cmd := exec.Command(bin, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("prepare-iso %s: %w: %s",
			filepath.Base(srcISO), err,
			strings.TrimSpace(stderr.String()))
	}
	return nil
}
