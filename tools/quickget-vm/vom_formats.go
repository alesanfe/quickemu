package main

// Museum-proprietary disk formats. Non-QEMU machine packages carry
// payloads in their period emulator's native container — QEMU cannot
// open them directly. This file sniffs the format by magic bytes and
// converts the ones with a documented, verified layout to raw images:
//
//	PIMG  PCE hard disk: 512-byte header + contiguous raw sectors
//	      (geometry fields in header; data is plain LBA sectors).
//	PFDC  PCE floppy: chunked SECT(18B)/DATA(512B) records, big-endian;
//	      sectors without a DATA chunk are compressed-empty.
//
// Formats deliberately NOT converted (reported as unsupported so the
// failure is honest instead of a silently wrong conf): PSI / PBI /
// IMD — each needs its own emulator's toolchain (pce-img, …) or
// carries structure QEMU cannot express. CHD is handled separately:
// it converts through the external `chdman` tool when available.

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// vomDiskFormat names the payload container detected by magic bytes.
// "" means raw/QEMU-native (qcow2/vmdk/raw/img…) — handled elsewhere.
func vomDiskFormat(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var hdr [8]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return ""
	}
	switch string(hdr[:4]) {
	case "PIMG":
		return "pimg"
	case "PFDC":
		return "pfdc"
	case "PSI ":
		return "psi"
	case "PBI ":
		return "pbi"
	case "MCom": // MAME CHD: "MComprHD"…
		return "chd"
	}
	return ""
}

// vomConvertPimg strips the 512-byte PIMG header, leaving the raw
// sector stream. dst receives the converted image.
func vomConvertPimg(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if _, err := in.Seek(512, io.SeekStart); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

// vomDecodePfdc converts a PCE PFDC floppy image to a raw sector
// stream. Layout (all integers big-endian):
//
//	"PFDC" u32 version u32 format u32 crc            (16-byte header)
//	then chunks: u32 id, u32 size, data[size], u32 crc
//	  "SECT" size=18: cylinder/head/sector descriptor
//	  "DATA" size=N:   raw sector bytes (usually 512)
//	  "END " size=0
//
// Sectors arrive in LBA order; a SECT without a following DATA chunk
// is a compressed-empty sector filled with the descriptor's fill
// byte (index 13 — verified against sibling raw images).
func vomDecodePfdc(src string) ([]byte, error) {
	d, err := os.ReadFile(src)
	if err != nil {
		return nil, err
	}
	if len(d) < 16 || string(d[:4]) != "PFDC" {
		return nil, fmt.Errorf("not a PFDC image")
	}
	type sect struct {
		fill byte
		data []byte
	}
	var sects []sect
	off := 16
	for off+8 <= len(d) {
		id := string(d[off : off+4])
		sz := binary.BigEndian.Uint32(d[off+4 : off+8])
		body := off + 8
		if body+int(sz)+4 > len(d) {
			break
		}
		switch id {
		case "SECT":
			s := sect{}
			if sz >= 14 {
				s.fill = d[body+13]
			}
			// A DATA chunk may follow this SECT.
			noff := body + int(sz) + 4
			if noff+8 <= len(d) && string(d[noff:noff+4]) == "DATA" {
				dsz := binary.BigEndian.Uint32(d[noff+4 : noff+8])
				dbody := noff + 8
				if dbody+int(dsz) <= len(d) {
					s.data = d[dbody : dbody+int(dsz)]
				}
			}
			sects = append(sects, s)
		case "END ":
			off = len(d)
			continue
		}
		off = body + int(sz) + 4
	}
	if len(sects) == 0 {
		return nil, fmt.Errorf("PFDC image has no sectors")
	}
	// Sector size from the first DATA payload; empty PFDC images fall
	// back to 512 (PC floppy standard).
	secSize := 512
	for _, s := range sects {
		if len(s.data) > 0 {
			secSize = len(s.data)
			break
		}
	}
	img := make([]byte, len(sects)*secSize)
	for i, s := range sects {
		if len(s.data) > 0 {
			copy(img[i*secSize:], s.data)
		} else {
			for j := i * secSize; j < (i+1)*secSize; j++ {
				img[j] = s.fill
			}
		}
	}
	return img, nil
}

// vomMediaNeedsConvert reports whether path is a proprietary museum
// payload that must go through vomConvertMediaToRaw rather than
// qemu-img or a rename.
func vomMediaNeedsConvert(path string) bool {
	return vomDiskFormat(path) != ""
}

// vomConvertMediaToRaw converts a museum-proprietary payload to a raw
// image at dst. Returns "" on success, or a short reason string when
// the format is unsupported so callers can report it honestly.
func vomConvertMediaToRaw(src, dst string) string {
	switch vomDiskFormat(src) {
	case "pimg":
		if err := vomConvertPimg(src, dst); err != nil {
			return "pimg convert: " + err.Error()
		}
		return ""
	case "pfdc":
		img, err := vomDecodePfdc(src)
		if err != nil {
			return "pfdc decode: " + err.Error()
		}
		if err := os.WriteFile(dst, img, 0644); err != nil {
			return "pfdc write: " + err.Error()
		}
		return ""
	case "chd":
		return vomConvertChd(src, dst)
	case "psi", "pbi":
		return "unsupported " + vomDiskFormat(src) + " format (needs the period emulator's tools)"
	}
	return "unrecognised format"
}

// vomFindChdman locates the MAME CHD manager: PATH first, then the
// conventional games-tool dirs distros use when /usr/games is not on
// PATH (Debian mame-tools ships /usr/games/chdman).
func vomFindChdman() string {
	if p, err := exec.LookPath("chdman"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, c := range []string{
		"/usr/games/chdman", "/usr/local/games/chdman",
		"/usr/bin/chdman", "/usr/local/bin/chdman",
		filepath.Join(home, ".local", "bin", "chdman"),
		filepath.Join(home, ".local", "games", "chdman"),
	} {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// vomConvertChd extracts a MAME CHD hard disk to a raw image via
// chdman. The tool is optional — when absent the caller reports the
// machine as unsupported rather than wiring the .chd as a disk.
func vomConvertChd(src, dst string) string {
	tool := vomFindChdman()
	if tool == "" {
		return "unsupported chd format (install mame-tools for chdman)"
	}
	if out, err := exec.Command(tool, "extractraw",
		"-i", src, "-o", dst).CombinedOutput(); err != nil {
		return "chdman extractraw: " + strings.TrimSpace(string(out))
	}
	return ""
}
