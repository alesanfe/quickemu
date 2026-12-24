// tools/quickemu-vm/luks_rekey.go: LUKS passphrase rotation (STO-05
// hardening). qemu-img has no in-place amend for encrypt.key-secret,
// so rotation is a convert to a new LUKS image under the fresh key
// followed by a swap — same shape as compact.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// opLuksRekey — quickemu-vm rekey <vmdir>: rotate the LUKS passphrase
// of the VM's system disk. The VM must be stopped (the image is fully
// rewritten); a plain qcow2 without a .key sidecar is refused.
func opLuksRekey(dir string, _ []string) int {
	vmStoppedOrDie(dir, "rekeying the disk")
	disk := confDisk(dir)
	key := disk + ".key"
	if _, err := os.Stat(disk); err != nil {
		die("NOT_FOUND", disk+" not found")
	}
	if _, err := os.Stat(key); err != nil {
		die("NOT_LUKS",
			disk+" has no "+filepath.Base(key)+" sidecar — only LUKS disks can be rekeyed")
	}
	if dryRun {
		if _, err := exec.LookPath("qemu-img"); err != nil {
			die("NO_QEMU_IMG", "qemu-img not found on PATH")
		}
		var sz int64
		if st, err := os.Stat(disk); err == nil {
			sz = st.Size()
		}
		return dryOK(map[string]any{
			"disk": disk, "key": key, "currentBytes": sz,
		},
			" - Would rotate the LUKS key of "+disk+": generate a fresh random key, convert the full image under it, then swap key and image keeping .old recovery backups until success.",
			"             No key material or disk bytes were changed.")
	}

	newKey := key + ".new"
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		die("REKEY_FAILED", err.Error())
	}
	if err := os.WriteFile(newKey,
		[]byte(hex.EncodeToString(b[:])+"\n"), 0o600); err != nil {
		die("REKEY_FAILED", err.Error())
	}
	esc := strings.ReplaceAll(disk, ",", ",,")
	out := disk + ".rekey"
	conv := execCommand("qemu-img",
		"convert", "-O", "qcow2",
		"-o", "encrypt.format=luks,encrypt.key-secret=secNew",
		"--object", "secret,id=sec0,file="+key,
		"--object", "secret,id=secNew,file="+newKey,
		"--image-opts",
		"driver=qcow2,file.driver=file,file.filename="+esc+",encrypt.key-secret=sec0",
		out)
	if err := conv.Run(); err != nil {
		os.Remove(newKey)
		os.Remove(out)
		die("REKEY_FAILED", "qemu-img convert failed — the disk keeps its old key")
	}
	// Swap order matters for crash windows: key files first (the
	// launcher reads .key at boot), image last. .old backups let a
	// manual recovery undo either rename.
	keyOld, imgOld := key+".old", disk+".old"
	cleanup := func() {
		os.Remove(keyOld)
		os.Remove(imgOld)
	}
	rollback := func() {
		os.Rename(keyOld, key)
		os.Rename(imgOld, disk)
	}
	if err := os.Rename(key, keyOld); err != nil {
		os.Remove(newKey)
		os.Remove(out)
		die("REKEY_FAILED", err.Error())
	}
	if err := os.Rename(newKey, key); err != nil {
		rollback()
		os.Remove(out)
		die("REKEY_FAILED", err.Error()+" — recovered the old key")
	}
	if err := os.Rename(disk, imgOld); err != nil {
		rollback()
		os.Remove(out)
		die("REKEY_FAILED", err.Error()+" — recovered the old key")
	}
	if err := os.Rename(out, disk); err != nil {
		rollback()
		die("REKEY_FAILED",
			err.Error()+" — recovered the old image and key")
	}
	cleanup()
	info(" - Rotated the LUKS key of " + disk + ".")
	okMap(map[string]any{"rekeyed": disk})
	return 0
}
