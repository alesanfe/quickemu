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
