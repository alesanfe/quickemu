// xar_extract.go: minimal xar reader for Apple's installer packages.
// The direct-download InstallMacOSX.pkg stores its payload members as
// raw octet-stream runs in the xar heap — InstallESD.dmg is a 4.7 GB
// literal byte range — but the host 7z builds commonly shipped on
// Linux (16.x) decode only the small compressed members and silently
// drop the payload. Reading the TOC ourselves costs nothing (the XML
// is a few dozen KB) and turns payload extraction into a selective
// stream copy — no multi-GB intermediates.
package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// xarMember: one file entry out of the xar TOC.
type xarMember struct {
	path     string // slash-joined ancestry inside the archive
	offset   int64  // heap-relative byte offset of the stored data
	length   int64  // stored byte count in the heap
	encoding string // application/octet-stream (raw) or gzip variants
}

// xarFile mirrors the TOC's nested <file> elements.
type xarFile struct {
	Name     string    `xml:"name"`
	Data     xarData   `xml:"data"`
	Children []xarFile `xml:"file"`
}

type xarData struct {
	Length   int64 `xml:"length"`
	Offset   int64 `xml:"offset"`
	Encoding struct {
		Style string `xml:"style,attr"`
	} `xml:"encoding"`
}

// xarMembers parses the xar header + zlib TOC and flattens the file
// entries with their full archive paths. Returns the heap start
// absolute offset alongside.
func xarMembers(f *os.File) ([]xarMember, int64, error) {
	var hdr [28]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil, 0, fmt.Errorf("xar header: %w", err)
	}
	if string(hdr[:4]) != "xar!" {
		return nil, 0, fmt.Errorf("not a xar (magic %q)", hdr[:4])
	}
	hdrSize := int64(binary.BigEndian.Uint16(hdr[4:6]))
	tocComp := int64(binary.BigEndian.Uint64(hdr[8:16]))
	zr, err := zlib.NewReader(io.LimitReader(f, tocComp))
	if err != nil {
		return nil, 0, fmt.Errorf("xar toc: %w", err)
	}
	tocXML, err := io.ReadAll(zr)
	zr.Close()
	if err != nil {
		return nil, 0, fmt.Errorf("xar toc inflate: %w", err)
	}
	var root struct {
		Files []xarFile `xml:"toc>file"`
	}
	if err := xml.NewDecoder(bytes.NewReader(tocXML)).Decode(&root); err != nil {
		return nil, 0, fmt.Errorf("xar toc xml: %w", err)
	}
	var members []xarMember
	var flatten func(files []xarFile, prefix string)
	flatten = func(files []xarFile, prefix string) {
		for _, fl := range files {
			p := prefix + fl.Name
			if fl.Data.Length > 0 {
				members = append(members, xarMember{
					path:     p,
					offset:   fl.Data.Offset,
					length:   fl.Data.Length,
					encoding: fl.Data.Encoding.Style,
				})
			}
			flatten(fl.Children, p+"/")
		}
	}
	flatten(root.Files, "")
	if len(members) == 0 {
		return nil, 0, fmt.Errorf("xar toc: no file entries decoded")
	}
	return members, hdrSize + tocComp, nil
}

// xarExtractMember streams one member out of the xar heap into dest.
// Raw octet-stream members are a straight copy; gzip-encoded members
// inflate on the way.
func xarExtractMember(f *os.File, heapStart int64, m xarMember, dest string) error {
	if _, err := f.Seek(heapStart+m.offset, io.SeekStart); err != nil {
		return err
	}
	var src io.Reader = io.LimitReader(f, m.length)
	if strings.Contains(m.encoding, "gzip") {
		gr, err := zlib.NewReader(src)
		if err != nil {
			return err
		}
		defer gr.Close()
		src = gr
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, src)
	return err
}

// xarExtractPieces pulls the SharedSupport payload pieces
// (InstallESD.dmg + its chunklist) out of a xar pkg into outDir,
// returning the extracted paths. Only basename matches count — the
// .app ancestry varies across releases.
func xarExtractPieces(pkg, outDir string) (esd, chunk string, err error) {
	f, err := os.Open(pkg)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	members, heapStart, err := xarMembers(f)
	if err != nil {
		return "", "", err
	}
	for _, m := range members {
		base := filepath.Base(m.path)
		var dest string
		switch base {
		case "InstallESD.dmg":
			dest = filepath.Join(outDir, "InstallESD.dmg")
		case "InstallESD.chunklist":
			dest = filepath.Join(outDir, "InstallESD.chunklist")
		default:
			continue
		}
		if err := xarExtractMember(f, heapStart, m, dest); err != nil {
			return "", "", fmt.Errorf("%s: %w", base, err)
		}
		switch base {
		case "InstallESD.dmg":
			esd = dest
		case "InstallESD.chunklist":
			chunk = dest
		}
	}
	if esd == "" {
		return "", "", fmt.Errorf("no InstallESD.dmg member in %s", pkg)
	}
	return esd, chunk, nil
}
