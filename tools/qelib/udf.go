// udf.go — minimal UDF (ECMA-167) volume-descriptor validation for
// the ART-001 artifact probe. Install media that carries a UDF
// filesystem alongside the ISO9660 bridge (Windows, some BSDs)
// can't be inspected by the PVD check alone — xorriso/isoinfo see
// only the stub. This walks the real descriptor chain:
//
//	sector 256          Anchor Volume Descriptor Pointer (tag id 2)
//	main VDS extent     Primary(1) … LogicalVolume(4) … FileSet(7) …
//	                    Terminating(8)
//
// Presence of a well-formed chain ending in the terminating
// descriptor is strong evidence of a structurally valid UDF volume —
// it does NOT prove file readability (no FSD/FE walk) and makes no
// integrity claim (descriptor CRCs are not verified).
package qelib

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// UDFReadAt fetches n bytes at absolute byte offset off — the probe
// calls it for the anchor sector and the main VDS extent. Production
// wires it to HTTP range fetches; tests serve an in-memory image.
type UDFReadAt func(off, n int64) ([]byte, error)

// UDFInfo summarizes a validated volume descriptor sequence.
type UDFInfo struct {
	// MainExtentBlocks is the declared main VDS length in bytes.
	MainExtentBytes int64
	// MainExtentLoc is the first block of the main VDS.
	MainExtentLoc int64
	// Tags lists descriptor tag ids seen while walking the chain,
	// in order, excluding the terminating descriptor.
	Tags []uint16
}

const (
	udfSectorSize   = 2048
	udfAnchorSector = 256
	udfAnchorOff    = udfAnchorSector * udfSectorSize
	udfTagAnchor    = 2
	udfTagPVD       = 1
	udfTagLVD       = 4
	udfTagPD        = 5
	udfTagFSD       = 7
	udfTagTerm      = 8
	// A real VDS sequence is a few dozen blocks at most; 1 MiB is
	// generous headroom while bounding hostile extent lengths.
	udfMaxVDSBytes = 1 << 20
	// Require the four descriptors that make a volume usable:
	// primary volume, logical volume, partition, file set.
	udfMinTags = 4
)

var errNoUDFAnchor = errors.New("no UDF anchor descriptor")

// ProbeUDF validates the UDF volume descriptor chain reachable via
// readAt. It returns a summary on success; any structural failure is
// an error — callers treat error as "not UDF media", not as fatal.
func ProbeUDF(read UDFReadAt) (*UDFInfo, error) {
	anchor, err := read(udfAnchorOff, 48)
	if err != nil {
		return nil, fmt.Errorf("udf anchor: %w", err)
	}
	if len(anchor) < 48 {
		return nil, errNoUDFAnchor
	}
	// ECMA-167 tag header: id u16le, version u8, checksum u8, …
	// Anchor: tag id 2, version 2 (2.01) or 3 (2.5+).
	if binary.LittleEndian.Uint16(anchor[0:2]) != udfTagAnchor ||
		(anchor[2] != 2 && anchor[2] != 3) {
		return nil, errNoUDFAnchor
	}
	// Extent ad is {length u32le, location u32le} — main VDS first.
	mainLen := int64(binary.LittleEndian.Uint32(anchor[16:20]))
	mainLoc := int64(binary.LittleEndian.Uint32(anchor[20:24]))
	if mainLen <= 0 || mainLen > udfMaxVDSBytes {
		return nil, fmt.Errorf("udf main VDS extent length %d out of bounds", mainLen)
	}
	if mainLoc <= 0 {
		return nil, errors.New("udf main VDS extent location invalid")
	}
	vds, err := read(mainLoc*udfSectorSize, mainLen)
	if err != nil {
		return nil, fmt.Errorf("udf VDS extent: %w", err)
	}
	info := &UDFInfo{MainExtentBytes: mainLen, MainExtentLoc: mainLoc}
	seen := map[uint16]bool{}
	// Walk what was actually fetched — a truncated extent simply
	// fails to reach the terminator, which is already an error.
	blocks := int64(len(vds)) / udfSectorSize
	for i := int64(0); i < blocks; i++ {
		h := vds[i*udfSectorSize:]
		if len(h) < udfSectorSize {
			break // descriptors occupy whole blocks; a partial tail isn't one
		}
		tag := binary.LittleEndian.Uint16(h[0:2])
		if tag == udfTagTerm {
			goto done
		}
		info.Tags = append(info.Tags, tag)
		seen[tag] = true
	}
	return nil, errors.New("udf VDS: terminating descriptor not found")
done:
	// Every usable volume declares these four; their absence means a
	// truncated or non-volume descriptor blob.
	for _, req := range []uint16{udfTagPVD, udfTagLVD, udfTagPD, udfTagFSD} {
		if !seen[req] {
			return nil, fmt.Errorf("udf VDS: required descriptor tag %d missing", req)
		}
	}
	if len(info.Tags) < udfMinTags {
		return nil, errors.New("udf VDS: too few descriptors")
	}
	return info, nil
}

// ---- File-set walk (HP-10): FSD → File Entry → FID chain ----
//
// The descriptor-chain probe proves the volume is well-formed but not
// that a file exists. UDFStatPath resolves a POSIX-style absolute
// path against the file set — real evidence (e.g. /efi/boot/
// bootx64.efi present on Windows media), not just format labels.

const (
	udfTagFSDesc    = 256 // file set descriptor
	udfTagFID       = 257 // file identifier descriptor
	udfTagFileEntry = 261 // file entry

	udfFileTypeDir = 5
	// ICBTag.flags low bits: 0 short_ad, 1 long_ad, 2 ext_ad,
	// 3 = data embedded in the descriptor area itself.
	udfICBShort = 0
	udfICBLong  = 1
	udfICBImm   = 3
)

// udfVDSLayout locates the structures the walk needs inside the VDS
// extent: logical block size + FileSet address (LVD) and the
// partition's physical start (PD). Only tag-4/5 descriptors feed it.
type udfVDSLayout struct {
	blockSize      int64
	fileSetLBN     int64
	fileSetLen     int64
	partitionStart int64
}

// UDFFile is a resolved path's endpoint metadata.
type UDFFile struct {
	FileType uint8
	Size     int64
}

// probeUDFLayout re-walks the VDS extent to extract the layout fields
// the file-set walk needs. Same reads ProbeUDF already performs —
// separated so the cheap chain-check path stays unchanged.
func probeUDFLayout(read UDFReadAt, info *UDFInfo) (*udfVDSLayout, error) {
	vds, err := read(info.MainExtentLoc*udfSectorSize, info.MainExtentBytes)
	if err != nil {
		return nil, fmt.Errorf("udf VDS extent: %w", err)
	}
	lay := &udfVDSLayout{blockSize: udfSectorSize}
	blocks := int64(len(vds)) / udfSectorSize
	for i := int64(0); i < blocks; i++ {
		h := vds[i*udfSectorSize:]
		if len(h) < udfSectorSize {
			break
		}
		switch binary.LittleEndian.Uint16(h[0:2]) {
		case udfTagLVD:
			// LVD: blockSize @149, FileSet long_ad @185
			// (tag16 volSeq4 descChar1 logVolID128 blockSize4
			// domainID32 contentsUse long_ad16).
			if sz := int64(binary.LittleEndian.Uint32(h[149:153])); sz > 0 {
				lay.blockSize = sz
			}
			lay.fileSetLen = int64(binary.LittleEndian.Uint32(h[185:189]))
			lay.fileSetLBN = int64(binary.LittleEndian.Uint32(h[189:193]))
		case udfTagPD:
			// PD: PartitionStartLocation u32le @68.
			lay.partitionStart = int64(binary.LittleEndian.Uint32(h[68:72]))
		case udfTagTerm:
			return lay, nil
		}
	}
	return nil, errors.New("udf VDS: layout scan hit no terminator")
}

// long_ad LBN → physical byte offset: partition-relative.
func (l *udfVDSLayout) phys(lbn int64) int64 {
	return (l.partitionStart + lbn) * l.blockSize
}

// udfFIDName decodes an OSTA-Unicode dstring: byte 0 is the
// compression hint (8 = 8-bit bytes, 16 = UTF-16BE).
func udfFIDName(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	switch b[0] {
	case 8:
		return string(b[1:])
	case 16:
		var sb strings.Builder
		for i := 1; i+1 < len(b); i += 2 {
			r := rune(binary.BigEndian.Uint16(b[i : i+2]))
			if r < 128 {
				sb.WriteRune(r)
			} else {
				sb.WriteRune(r)
			}
		}
		return sb.String()
	}
	return ""
}

// udfFileEntry reads the file entry at lbn and returns its directory
// payload bytes (or inline data) plus file type + information length.
func udfFileEntry(
	read UDFReadAt,
	l *udfVDSLayout,
	lbn int64,
) (data []byte, fileType uint8, infoLen int64, err error) {
	head, err := read(l.phys(lbn), udfSectorSize)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("udf file entry: %w", err)
	}
	if len(head) < udfSectorSize ||
		binary.LittleEndian.Uint16(head[0:2]) != udfTagFileEntry {
		return nil, 0, 0, errors.New("udf: not a file entry")
	}
	fileType = head[27]
	flags := binary.LittleEndian.Uint16(head[34:36])
	infoLen = int64(binary.LittleEndian.Uint64(head[56:64]))
	lenEA := int64(binary.LittleEndian.Uint32(head[184:188]))
	lenAD := int64(binary.LittleEndian.Uint32(head[188:192]))
	need := int64(192) + lenEA + lenAD
	if need > udfSectorSize {
		if need > 4*udfSectorSize {
			return nil, 0, 0, errors.New("udf: file entry descriptors too large")
		}
		head, err = read(l.phys(lbn), ((need+udfSectorSize-1)/udfSectorSize)*udfSectorSize)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("udf file entry ext: %w", err)
		}
	}
	ads := head[192+lenEA:]
	if int64(len(ads)) < lenAD {
		return nil, 0, 0, errors.New("udf: truncated allocation descriptors")
	}
	switch flags & 3 {
	case udfICBImm:
		data = ads[:lenAD]
	case udfICBShort:
		for off := int64(0); off+8 <= lenAD; off += 8 {
			extLen := int64(binary.LittleEndian.Uint32(ads[off:off+4]) & 0x3FFFFFFF)
			pos := int64(binary.LittleEndian.Uint32(ads[off+4 : off+8]))
			if extLen == 0 {
				continue
			}
			if extLen > 64<<20 {
				return nil, 0, 0, errors.New("udf: extent too large")
			}
			b, err := read(l.phys(pos), extLen)
			if err != nil {
				return nil, 0, 0, fmt.Errorf("udf dir extent: %w", err)
			}
			data = append(data, b...)
		}
	case udfICBLong:
		for off := int64(0); off+16 <= lenAD; off += 16 {
			extLen := int64(binary.LittleEndian.Uint32(ads[off:off+4]) & 0x3FFFFFFF)
			pos := int64(binary.LittleEndian.Uint32(ads[off+4 : off+8]))
			if extLen == 0 {
				continue
			}
			b, err := read(l.phys(pos), extLen)
			if err != nil {
				return nil, 0, 0, fmt.Errorf("udf dir extent: %w", err)
			}
			data = append(data, b...)
		}
	default:
		return nil, 0, 0, errors.New("udf: ext_ad descriptors unsupported")
	}
	return data, fileType, infoLen, nil
}

// udfFindFID scans directory payload for a File Identifier Descriptor
// whose decoded name matches component (case-insensitive — Windows
// media mixes cases freely). Deleted/padding records are skipped.
func udfFindFID(dir []byte, component string) (lbn int64, ok bool) {
	for off := 0; off+38 <= len(dir); {
		fid := dir[off:]
		if binary.LittleEndian.Uint16(fid[0:2]) != udfTagFID {
			return 0, false
		}
		lenFI := int(fid[19])
		lenIU := int(binary.LittleEndian.Uint16(fid[36:38]))
		if lenFI > 0 {
			name := udfFIDName(fid[38+lenIU : 38+lenIU+lenFI])
			if strings.EqualFold(name, component) {
				return int64(binary.LittleEndian.Uint32(fid[24:28])), true
			}
		}
		rec := 38 + lenIU + lenFI
		off += (rec + 3) &^ 3 // FID records are 4-byte aligned
	}
	return 0, false
}

// UDFStatPath resolves an absolute POSIX-style path inside the UDF
// file set ("/EFI/BOOT/BOOTX64.EFI"). It validates the descriptor
// chain, walks FSD → root File Entry → per-component FID and returns
// the endpoint's file type + size. Any structural failure is an
// error — callers treat it as "no such file / not walkable".
func UDFStatPath(read UDFReadAt, pth string) (*UDFFile, error) {
	info, err := ProbeUDF(read)
	if err != nil {
		return nil, err
	}
	lay, err := probeUDFLayout(read, info)
	if err != nil {
		return nil, err
	}
	// File Set Descriptor → root directory ICB (long_ad @400).
	fsd, err := read(lay.phys(lay.fileSetLBN), udfSectorSize)
	if err != nil {
		return nil, fmt.Errorf("udf FSD: %w", err)
	}
	if len(fsd) < 512 ||
		binary.LittleEndian.Uint16(fsd[0:2]) != udfTagFSDesc {
		return nil, errors.New("udf: not a file set descriptor")
	}
	rootLBN := int64(binary.LittleEndian.Uint32(fsd[404:408]))

	comps := strings.Split(strings.Trim(pth, "/"), "/")
	lbn := rootLBN
	var last *UDFFile
	for i, comp := range comps {
		dir, ft, _, err := udfFileEntry(read, lay, lbn)
		if err != nil {
			return nil, err
		}
		if ft != udfFileTypeDir {
			return nil, fmt.Errorf("udf: %q: not a directory", comp)
		}
		next, ok := udfFindFID(dir, comp)
		if !ok {
			return nil, fmt.Errorf("udf: %q: not found", comp)
		}
		lbn = next
		if i == len(comps)-1 {
			// Stat the endpoint entry for type + size.
			_, ft, size, err := udfFileEntry(read, lay, lbn)
			if err != nil {
				return nil, err
			}
			last = &UDFFile{FileType: ft, Size: size}
		}
	}
	if last == nil {
		return nil, errors.New("udf: empty path")
	}
	return last, nil
}
