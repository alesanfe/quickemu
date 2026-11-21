// seed.go: NoCloud seed assembly. A cidata seed is just an ISO9660
// (volid "cidata", Rock Ridge + Joliet) holding user-data/meta-data —
// the same pure-Go diskfs path quickget-vm's seed.go uses, replacing
// the cloud-localds > genisoimage > xorrisofs external chain.
package main

import (
	"os"
	"path/filepath"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// writeSeedISO builds a cidata ISO in dir from files keyed by their
// in-ISO path ("/user-data" → local file). Deterministic order keeps
// builds reproducible.
func writeSeedISO(out string, files map[string]string) error {
	return writeFilesISO(out, "cidata", files)
}

// writeFilesISO is writeSeedISO with the volume label parameterised —
// non-cloud answer media (Windows autounattend, preseed payloads) use
// the same pure-Go ISO9660 path with their own volid. The writer lives
// in qelib (ISO-W-001); rebuilds overwrite the previous image.
func writeFilesISO(out, volid string, files map[string]string) error {
	return qelib.WriteISO9660(out, volid, files, true)
}

// buildSeed writes user-data + meta-data (+ vendor-data when present)
// into the VM dir and packs them as seed.iso, returning its path.
func buildSeed(vmDir, userData, metaData, vendorData string) (string, error) {
	ud := filepath.Join(vmDir, "user-data")
	md := filepath.Join(vmDir, "meta-data")
	if err := os.WriteFile(ud, []byte(userData), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(md, []byte(metaData), 0o644); err != nil {
		return "", err
	}
	files := map[string]string{"/user-data": ud, "/meta-data": md}
	if vendorData != "" {
		vd := filepath.Join(vmDir, "vendor-data")
		if err := os.WriteFile(vd, []byte(vendorData), 0o644); err != nil {
			return "", err
		}
		files["/vendor-data"] = vd
	}
	seed := filepath.Join(vmDir, "seed.iso")
	if err := writeSeedISO(seed, files); err != nil {
		return "", err
	}
	return seed, nil
}
