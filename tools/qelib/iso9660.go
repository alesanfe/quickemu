// iso9660.go: single ISO9660 writer for the workspace — pure-Go
// diskfs image with Rock Ridge + Joliet, replacing the per-tool
// writeISO9660/writeFilesISO duplicates (ISO-W-001, D-1).
package qelib

import (
	"fmt"
	"os"
	"path"
	"slices"

	"github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	iso9660fs "github.com/diskfs/go-diskfs/filesystem/iso9660"
)

// WriteISO9660 builds an ISO9660 image at out with the given volume
// identifier. files maps in-ISO paths (leading "/") to host source
// paths; entries are written in sorted order so builds are
// reproducible. Rock Ridge + Joliet are always enabled — cloud-init,
// Windows setup and the various *-clone installers rely on the RR
// names, and Joliet covers readers that ignore RR.
//
// overwrite=true removes an existing destination first (rebuild-safe,
// the quickprovision semantic); false keeps diskfs' O_EXCL create —
// the call fails if out already exists (the quickget --regen-seed
// gate). The image is sized to content plus ISO9660 structural
// overhead; diskfs preallocates the backing file.
func WriteISO9660(out, volid string, files map[string]string, overwrite bool) error {
	var total int64 = 1 << 20
	for _, src := range files {
		if st, err := os.Stat(src); err == nil {
			total += st.Size() + 8192
		}
	}
	if overwrite {
		if err := os.Remove(out); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	d, err := diskfs.Create(out, total*2, diskfs.SectorSize(2048))
	if err != nil {
		return err
	}
	fs, err := d.CreateFilesystem(disk.FilesystemSpec{
		Partition: 0, FSType: filesystem.TypeISO9660})
	if err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for k := range files {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, name := range names {
		if dir := path.Dir(name); dir != "/" && dir != "." {
			if err := fs.Mkdir(dir); err != nil {
				return err
			}
		}
		fh, err := fs.OpenFile(name, os.O_CREATE|os.O_RDWR)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(files[name])
		if err == nil {
			_, err = fh.Write(b)
		}
		if cerr := fh.Close(); cerr != nil && err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	isofs, ok := fs.(*iso9660fs.FileSystem)
	if !ok {
		return fmt.Errorf("unexpected filesystem type %T", fs)
	}
	return isofs.Finalize(iso9660fs.FinalizeOptions{
		RockRidge: true, Joliet: true, VolumeIdentifier: volid})
}
