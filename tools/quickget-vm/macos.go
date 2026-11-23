// macos.go: get_macos parity — Apple osrecovery session + recovery
// image download, chunklist verify, dmg→raw convert, OpenCore/OVMF
// fetch, then the conf.
package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// Board-ID / MLB / OS_TYPE per macOS release (get_macos case table).
var macBoards = qelib.MacBoards

// generate_id: random uppercase-hex string of n chars.
func generateID(n int) string { return qelib.MacGenID(n) }

// appleRecoverySession: replicate the curl -v cookie scrape — GET the
// osrecovery root and read the `session` cookie value (httpProbe seam).
func appleRecoverySession() (string, error) {
	return qelib.AppleSession(httpProbe)
}

// appleRecoveryInfo: POST the InstallationPayload request and split
// the space-separated response into fields (httpProbe seam).
func appleRecoveryInfo(session, mlb, boardID, osType string) ([]string, error) {
	return qelib.AppleInfo(httpProbe, session, mlb, boardID, osType)
}

// macFetch: web_get with the oscdn headers + AssetToken cookie.
func macFetch(url, dest, token string) int {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	req.Header.Set("Host", "oscdn.apple.com")
	req.Header.Set("Connection", "close")
	req.Header.Set("User-Agent", "InternetRecovery/1.0")
	req.Header.Set("Cookie", "AssetToken="+token)
	// httpDL (qelib.DLClient), not httpProbe: the recovery image is
	// ~1 GB and the probe client's 30s blanket deadline kills any
	// real transfer mid-body (observed: context deadline exceeded
	// at ~340 MB). The package var keeps the seam stub-able in tests.
	resp, err := httpDL.Do(req)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		fmt.Printf("download failed: HTTP %d\n", resp.StatusCode)
		return 1
	}
	f, err := os.Create(dest)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer f.Close()
	if _, err := io.Copy(f, resp.Body); err != nil {
		fmt.Println(err)
		return 1
	}
	return 0
}

// getMacos: the full get_macos pipeline.
func getMacos(release, dir, arch string) int {
	row, ok := macBoards[release]
	if !ok {
		fmt.Printf("ERROR! Unknown release: %s\n", release)
		return 1
	}
	boardID, mlb, osType := row[0], row[1], row[2]
	if dir == "" {
		dir = "macos-" + release
	}
	os.MkdirAll(dir, 0755)
	session, err := appleRecoverySession()
	if err != nil {
		fmt.Println("ERROR! Could not get Apple recovery session:", err)
		return 1
	}
	fields, err := appleRecoveryInfo(session, mlb, boardID, osType)
	if err != nil {
		fmt.Println("ERROR! RecoveryImage request failed:", err)
		return 1
	}
	dmgLink, dmgSession, clLink, clSession := macosRecoveryLinks(fields)
	if dmgLink == "" || clLink == "" {
		fmt.Println("ERROR! Apple did not return a recovery image URL.")
		return 1
	}
	img := filepath.Join(dir, "RecoveryImage.img")
	if _, err := os.Stat(img); err != nil {
		// $QE_FETCH_SEED/RecoveryImage-<release>.img (or the generic
		// RecoveryImage.img) pre-stages a previously converted image so
		// e2e reruns skip the ~1 GB dmg+convert. Release-scoped names
		// keep lion..tahoe seeds from colliding on one basename.
		staged := false
		if d := os.Getenv("QE_FETCH_SEED"); d != "" {
			for _, name := range []string{"RecoveryImage-" + release + ".img", "RecoveryImage.img"} {
				if seed := filepath.Join(d, name); verifyRawImgSeed(seed) {
					// Copy, never hardlink: QEMU attaches this disk
					// read-write — a shared inode would let guest
					// writes corrupt the stash silently.
					staged = seedCopy(seed, img)
					break
				}
			}
		}
		if !staged {
			if rc := macosFetchRecovery(release, dir, dmgLink, dmgSession, clLink, clSession); rc != 0 {
				return rc
			}
		}
	}
	// QE_MACOS_PAYLOAD=1 also pulls the full-installer pieces out of
	// Apple's sucatalog — the recovery image's SharedSupport is empty,
	// and macos-recovery's phase-2 needs InstallESD* staged. Default
	// stays lean: plain `quickget macos` keeps fetching recovery only.
	if os.Getenv("QE_MACOS_PAYLOAD") == "1" {
		if rc := macosFetchInstallPayload(release, dir); rc != 0 {
			return rc
		}
	}
	if rc := macosFetchFirmware(dir); rc != 0 {
		return rc
	}
	if noConf {
		return 0
	}
	return mkconf("macos", release, "", "RecoveryImage.img", "", dir, arch, catalogTagsFor("macos", release, ""), vomFacts{}, cloudInitFlag)
}

// verifyRawImgSeed sanity-checks a QE_FETCH_SEED disk image before it is
// staged: a real file of plausible size carrying either the 55AA boot
// signature (MBR/GPT protective) or the 'PM' Apple Partition Map entry
// signature — the two layouts Mac recovery images come in. Rejects HTML
// stubs and truncated copies.
func verifyRawImgSeed(path string) bool {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() < 16<<20 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 1024)
	if _, err := f.ReadAt(buf, 0); err != nil {
		return false
	}
	if !((buf[510] == 0x55 && buf[511] == 0xAA) ||
		(buf[512] == 'P' && buf[513] == 'M')) {
		return false
	}
	return verifyRawImgContent(path)
}

// macosRecoveryLinks picks the dmg/chunklist URLs and their session
// tokens out of the RecoveryImage info fields.
func macosRecoveryLinks(fields []string) (dmgLink, dmgSession, clLink, clSession string) {
	for _, f := range fields {
		switch {
		case strings.Contains(f, "oscdn") && strings.Contains(f, "dmg"):
			dmgLink = f
		case strings.Contains(f, "expires") && strings.Contains(f, "dmg"):
			dmgSession = f
		case strings.Contains(f, "oscdn") && strings.Contains(f, "chunklist"):
			clLink = f
		case strings.Contains(f, "expires") && strings.Contains(f, "chunklist"):
			clSession = f
		}
	}
	return dmgLink, dmgSession, clLink, clSession
}

// macosFetchRecovery downloads the RecoveryImage dmg+chunklist,
// verifies and converts it to the raw .img the conf boots.
func macosFetchRecovery(release, dir, dmgLink, dmgSession, clLink, clSession string) int {
	dmg := filepath.Join(dir, "RecoveryImage.dmg")
	cl := filepath.Join(dir, "RecoveryImage.chunklist")
	img := filepath.Join(dir, "RecoveryImage.img")
	fmt.Printf("Downloading macOS (%s) RecoveryImage\n", release)
	fmt.Println(" - URL: " + dmgLink)
	if macFetch(dmgLink, dmg, dmgSession) != 0 {
		return 1
	}
	if macFetch(clLink, cl, clSession) != 0 {
		return 1
	}
	// Chunklist verification — pure-Go port of chunkcheck.py; the
	// script remains under libexec/ for the Bash backend.
	if err := checkChunklist(dmg, cl); err == nil {
		fmt.Println(" - Verification passed")
	} else {
		fmt.Println(" - WARNING! Verification failed, continuing anyway")
	}
	if qimg, err := exec.LookPath("qemu-img"); err == nil {
		fmt.Println(" - Converting RecoveryImage.dmg")
		if err := execCommand(qimg, "convert", dmg, "-O", "raw", img).Run(); err != nil {
			fmt.Fprintf(os.Stderr, "WARNING: qemu-img convert failed: %v\n", err)
		}
	}
	if _, err := os.Stat(img); err == nil && verifyRawImgContent(img) {
		// Sources are only dropped once the product is proven usable —
		// a hollow convert keeps the verified dmg+chunklist for retry.
		os.Remove(dmg)
		os.Remove(cl)
		fmt.Println(" - RecoveryImage.img is ready.")
		return 0
	}
	if _, err := os.Stat(img); err == nil {
		os.Remove(img)
	}
	fmt.Println("ERROR! RecoveryImage.img conversion produced no usable image")
	return 1
}

// seedCopy stages a seed image as an independent file (sparse-aware)
// for disks the guest may write — unlike seedStage's hardlink, guest
// writes can never reach back into $QE_FETCH_SEED.
func seedCopy(src, dst string) bool {
	in, err := os.Open(src)
	if err != nil {
		return false
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return false
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return false
	}
	return out.Close() == nil
}

// verifyRawImgContent samples blocks across a disk image and requires a
// healthy fraction to carry data. qemu-img convert can "succeed" yet
// emit a mostly-empty sparse image when the source dmg uses a layout it
// cannot decode (observed: high-sierra BaseSystem.dmg → 2 GiB file with
// ~4 MiB of real data); stat size cannot see holes.
func verifyRawImgContent(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() < 16<<20 {
		return false
	}
	const samples = 64
	buf := make([]byte, 4096)
	ok := 0
	for i := 0; i < samples; i++ {
		off := st.Size() * int64(i) / samples
		if _, err := f.ReadAt(buf, off); err != nil {
			continue
		}
		for _, b := range buf {
			if b != 0 {
				ok++
				break
			}
		}
	}
	return ok*4 >= samples
}

// macosFetchFirmware downloads OpenCore + OVMF from OSX-KVM at a
// pinned commit — failed downloads must abort, not produce a conf
// referencing missing firmware.
func macosFetchFirmware(dir string) int {
	fmt.Println("Downloading OpenCore & UEFI firmware")
	// Pin to last known-good commit; OVMF_CODE.fd was removed from
	// master on 26 Jan 2026 (same pin as the Bash get_macos).
	const commit = "da4b23b5e92c5b939568700034367e8b7649fe90"
	base := "https://github.com/kholia/OSX-KVM/raw/" + commit + "/"
	if fetch(base+"OpenCore/OpenCore.qcow2", filepath.Join(dir, "OpenCore.qcow2"), "") != 0 {
		return 1
	}
	if fetch(base+"OVMF_CODE.fd", filepath.Join(dir, "OVMF_CODE.fd"), "") != 0 {
		return 1
	}
	if _, err := os.Stat(filepath.Join(dir, "OVMF_VARS-1920x1080.fd")); err != nil {
		if fetch(base+"OVMF_VARS-1920x1080.fd", filepath.Join(dir, "OVMF_VARS-1920x1080.fd"), "") != 0 {
			return 1
		}
	}
	return 0
}

// checkChunklist verifies a dmg against a CNKL chunklist — pure-Go
// equivalent of libexec/quickemu/chunkcheck.py.
const chunklistPubkeyV1Hex = "C3E748CAD9CD384329E10E25A91E43E1A762FF529ADE578C935BDDF9B13F2179D4855E6FC89E9E29CA12517D17DFA1EDCE0BEBF0EA7B461FFE61D94E2BDF72C196F89ACD3536B644064014DAE25A15DB6BB0852ECBD120916318D1CCDEA3C84C92ED743FC176D0BACA920D3FCF3158AFF731F88CE0623182A8ED67E650515F75745909F07D415F55FC15A35654D118C55A462D37A3ACDA08612F3F3F6571761EFCCBCC299AEE99B3A4FD6212CCFFF5EF37A2C334E871191F7E1C31960E010A54E86FA3F62E6D6905E1CD57732410A3EB0C6B4DEFDABE9F59BF1618758C751CD56CEF851D1C0EAA1C558E37AC108DA9089863D20E2E7E4BF475EC66FE6B3EFDCF"

type cnklChunk struct {
	size   uint32
	digest [32]byte
}

func checkChunklist(dmgPath, clPath string) error {
	cl, err := os.Open(clPath)
	if err != nil {
		return err
	}
	defer cl.Close()
	chunks, digest, sigMethod, err := readChunklist(cl)
	if err != nil {
		return err
	}
	if err := verifyChunklistSig(cl, sigMethod, digest); err != nil {
		return err
	}
	if n, _ := cl.Read(make([]byte, 1)); n != 0 {
		return fmt.Errorf("trailing bytes after chunklist signature")
	}
	return verifyDmgChunks(dmgPath, chunks)
}

// readChunklist parses the CNKL header and chunk records, hashing
// every byte for the signature check. chunkCount is
// attacker-controlled → make(..., 0, chunkCount) would
// capacity-allocate 36B×count before any signature check (a 1<<32
// count is ~150GiB — instant OOM). Only the real file size bounds
// it: header + records + signature must equal st.Size() exactly.
func readChunklist(cl *os.File) ([]cnklChunk, []byte, byte, error) {
	h := sha256.New()
	hdr := make([]byte, 36)
	if _, err := io.ReadFull(cl, hdr); err != nil {
		return nil, nil, 0, err
	}
	h.Write(hdr)
	if string(hdr[:4]) != "CNKL" || binary.LittleEndian.Uint32(hdr[4:8]) != 36 ||
		hdr[8] != 1 || hdr[9] != 1 || (hdr[10] != 1 && hdr[10] != 2) {
		return nil, nil, 0, fmt.Errorf("invalid chunklist header")
	}
	chunkCount := binary.LittleEndian.Uint64(hdr[12:20])
	chunkOffset := binary.LittleEndian.Uint64(hdr[20:28])
	sigOffset := binary.LittleEndian.Uint64(hdr[28:36])
	if chunkCount == 0 || chunkOffset != 36 || sigOffset != 36+36*chunkCount {
		return nil, nil, 0, fmt.Errorf("invalid chunklist geometry")
	}
	sigLen := int64(32)
	if hdr[10] == 1 {
		sigLen = 256
	}
	if st, serr := cl.Stat(); serr != nil || st.Size() != int64(sigOffset)+sigLen {
		return nil, nil, 0, fmt.Errorf("invalid chunklist size for %d chunks", chunkCount)
	}
	chunks := make([]cnklChunk, 0, chunkCount)
	for i := uint64(0); i < chunkCount; i++ {
		var rec [36]byte
		if _, err := io.ReadFull(cl, rec[:]); err != nil {
			return nil, nil, 0, err
		}
		h.Write(rec[:])
		var c cnklChunk
		c.size = binary.LittleEndian.Uint32(rec[:4])
		copy(c.digest[:], rec[4:36])
		chunks = append(chunks, c)
	}
	return chunks, h.Sum(nil), hdr[10], nil
}

// verifyChunklistSig checks the trailing signature — RSA PKCS#1 v1.5
// for method 1, a constant-time digest compare for method 2.
func verifyChunklistSig(cl *os.File, sigMethod byte, digest []byte) error {
	if sigMethod == 1 {
		sig := make([]byte, 256)
		if _, err := io.ReadFull(cl, sig); err != nil {
			return err
		}
		for i, j := 0, len(sig)-1; i < j; i, j = i+1, j-1 {
			sig[i], sig[j] = sig[j], sig[i] // little-endian → big.Int
		}
		pubkey, _ := new(big.Int).SetString(chunklistPubkeyV1Hex, 16)
		got := new(big.Int).Exp(new(big.Int).SetBytes(sig), big.NewInt(0x10001), pubkey)
		// PKCS#1 v1.5: 0x01 FF...FF 00 <SHA-256 DigestInfo prefix> 00*8 <digest>
		prefix := make([]byte, 0, 256)
		prefix = append(prefix, 0x01)
		for i := 0; i < 202; i++ {
			prefix = append(prefix, 0xFF)
		}
		prefix = append(prefix, 0x00, 0x30, 0x31, 0x30, 0x0D, 0x06, 0x09, 0x60,
			0x86, 0x48, 0x01, 0x65, 0x03, 0x04, 0x02, 0x01, 0x05, 0x00, 0x04, 0x20)
		for i := 0; i < 32; i++ {
			prefix = append(prefix, 0x00)
		}
		want := new(big.Int).Or(new(big.Int).SetBytes(prefix), new(big.Int).SetBytes(digest))
		if got.Cmp(want) != 0 {
			return fmt.Errorf("chunklist RSA signature mismatch")
		}
		return nil
	}
	sig := make([]byte, 32)
	if _, err := io.ReadFull(cl, sig); err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(sig, digest) != 1 {
		return fmt.Errorf("chunklist digest mismatch")
	}
	return nil
}

// verifyDmgChunks re-hashes each dmg chunk against its chunklist
// digest and rejects trailing bytes after the last chunk.
func verifyDmgChunks(dmgPath string, chunks []cnklChunk) error {
	dmg, err := os.Open(dmgPath)
	if err != nil {
		return err
	}
	defer dmg.Close()
	for i, c := range chunks {
		buf := make([]byte, c.size)
		if _, err := io.ReadFull(dmg, buf); err != nil {
			return fmt.Errorf("chunk %d short: %w", i, err)
		}
		sum := sha256.Sum256(buf)
		if sum != c.digest {
			return fmt.Errorf("chunk %d sha256 mismatch", i)
		}
	}
	if n, _ := dmg.Read(make([]byte, 1)); n != 0 {
		return fmt.Errorf("trailing bytes after last chunk")
	}
	return nil
}
