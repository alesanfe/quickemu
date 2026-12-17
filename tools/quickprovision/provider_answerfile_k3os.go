package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/kdomanski/iso9660"
	"path/filepath"
	"strings"
	"time"
)

// provider_answerfile_k3os.go — K3OS unattended install via the
// documented k3os.install.* kernel-arg contract.
//
// The k3os ISO is GRUB-based and boots its kernel out of
// /k3os/system/kernel/<ver>/kernel.squashfs via a loopback trick —
// there is no plain vmlinuz on the ISO root for -kernel/-initrd.
// prepare() therefore extracts kernel.squashfs + initrd from the
// ISO, runs `unsquashfs` on the host to recover /vmlinuz (the same
// file GRUB would loop-mount), and boots it directly with the
// installer cmdline:
//
//	k3os.mode=install k3os.install.silent=true
//	k3os.install.power_off=true k3os.install.device=/dev/vda
//	k3os.install.config_url=http://10.0.2.2:<port>/config.yaml
//
// install.sh inside the guest partitions the disk (K3OS_STATE +
// FAT32 K3OS_GRUB), tars the ISO's /k3os tree onto it, fetches
// config.yaml (our seed server — whitelisted name) into
// /k3os/system/config.yaml, installs GRUB and powers off. The
// second boot is a normal disk boot; SSH lands as `rancher` with
// the run pubkey from config.yaml's ssh.authorized_keys.
type k3osConfigURL struct{}

func (k *k3osConfigURL) id() string            { return "k3os-configurl" }
func (k *k3osConfigURL) needsSecondBoot() bool { return true }
func (k *k3osConfigURL) interactive() bool     { return false }
func (k *k3osConfigURL) completion() completion {
	// Verified on the real ISO: partition+format+copy of the
	// squashfs onto virtio completes and power_off fires ~25s after
	// launch — under the global 30s dwell floor, so the run read a
	// finished install as a boot crash. 15s still rejects true
	// instant-crash poweroffs (kernel panic lands <10s).
	return completion{kind: completePoweroff, minDwell: 15 * time.Second}
}
func (k *k3osConfigURL) postInstallFiles() []string { return nil }
func (k *k3osConfigURL) dropConfKeys() []string {
	return []string{"kernel", "initrd", "boot_args", "iso", "fixed_iso"}
}
func (k *k3osConfigURL) sshUser(p *Profile) string { return "rancher" }

func (k *k3osConfigURL) prepare(r *runCtx) error {
	iso := confGet(r.confPath, "iso")
	if iso == "" {
		return fmt.Errorf("conf %s has no iso= — is this a k3os ISO VM?", r.confPath)
	}
	iso = resolveConfPath(r.confPath, iso)
	if _, err := exec.LookPath("unsquashfs"); err != nil {
		return fmt.Errorf("k3os needs unsquashfs on the host to recover vmlinuz from kernel.squashfs: %w", err)
	}
	got, err := extractK3osBoot(iso, r.vmDir)
	if err != nil {
		return fmt.Errorf("k3os boot files: %w", err)
	}
	cfg := renderK3osConfig(r.p,
		append(r.kp.pubLines(), r.p.Identity.SSHAuthorizedKeys...))
	port, srv, err := startSeedHTTPServer(r.artDir)
	if err != nil {
		return err
	}
	r.seedSrv = srv
	r.artPort = port
	if err := os.WriteFile(filepath.Join(r.artDir, "config.yaml"),
		[]byte(cfg), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare",
		fmt.Sprintf("k3os config.yaml at http://10.0.2.2:%d/config.yaml", port))
	edits := commonConfEdits(r)
	delete(edits, "seed")
	edits["kernel"] = got["kernel"]
	edits["initrd"] = got["initrd"]
	edits["boot_args"] = renderK3osBootArgs(r.p.Identity.Hostname, port)
	edits["keep_media"] = "on"
	return confSet(r.confPath, edits)
}

// renderK3osConfig emits the machine config install.sh persists at
// /k3os/system/config.yaml — ssh.authorized_keys is the verified
// contract, hostname keeps the guest name honest.
func renderK3osConfig(p *Profile, keys []string) string {
	var b strings.Builder
	b.WriteString("hostname: " + p.Identity.Hostname + "\n")
	b.WriteString("ssh:\n  authorized_keys:\n")
	for _, key := range keys {
		b.WriteString("    - " + strings.TrimSpace(key) + "\n")
	}
	return b.String()
}

// renderK3osBootArgs emits the documented automated-install cmdline
// (rancher/k3os README + install.sh env mapping). install.device is
// the virtio disk quickemu always provisions; power_off ends the
// installer boot.
func renderK3osBootArgs(hostname string, port int) string {
	return "printk.devkmsg=on loglevel=4 " +
		"k3os.mode=install k3os.install.silent=true " +
		"k3os.install.power_off=true k3os.install.device=/dev/vda " +
		"k3os.install.config_url=http://10.0.2.2:" +
		fmt.Sprint(port) + "/config.yaml " +
		"k3os.hostname=" + hostname + " " +
		"console=ttyS0 console=tty1"
}

// extractK3osBoot locates /k3os/system/kernel/<ver>/{kernel.squashfs,
// initrd} inside the ISO, copies both out, and recovers vmlinuz from
// the squashfs with the host's unsquashfs — exactly what GRUB's
// loopback entry does at ISO boot time. Exactly one kernel image and
// one initrd must exist or extraction fails honestly.
func extractK3osBoot(isoPath, outDir string) (got map[string]string, err error) {
	defer isoPanicGuard(isoPath, &err)
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := iso9660.OpenImage(f)
	if err != nil {
		return nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, err
	}
	// Walk until /k3os/system/kernel/<ver>/ — bounded by isoBudget.
	var kernSq, initrd *iso9660.File
	var kernSqName, initrdName string
	budget := &isoBudget{}
	isoSeg := func(k *iso9660.File) string {
		nm := strings.ToLower(strings.SplitN(k.Name(), ";", 2)[0])
		return strings.TrimSuffix(nm, ".")
	}
	var walk func(dir *iso9660.File, path string, depth int) error
	walk = func(dir *iso9660.File, path string, depth int) error {
		if err := budget.enter(depth); err != nil {
			return err
		}
		kids, err := isoChildren(dir)
		if err != nil {
			return nil
		}
		// Files directly inside /k3os/system/kernel/<ver>/ — the
		// version dir is one level below the kernel dir, so the
		// normalized path must have exactly one segment after it.
		rest := strings.TrimPrefix(path, "k3os/system/kernel/")
		inKernelDir := strings.HasPrefix(path, "k3os/system/kernel/") &&
			rest != path && !strings.Contains(rest, "/")
		for _, k := range kids {
			seg := isoSeg(k)
			next := seg
			if path != "" {
				next = path + "/" + seg
			}
			if k.IsDir() {
				if err := walk(k, next, depth+1); err != nil {
					return err
				}
				continue
			}
			if k.Mode()&os.ModeSymlink != 0 || !inKernelDir {
				continue
			}
			nn := dirNorm(isoSeg(k))
			switch {
			case strings.HasPrefix(nn, "kernel") && strings.Contains(nn, "squ"):
				// kernel.squashfs / kernel.squ — normalized name has
				// no dots, so match on the squashed-kernel shape.
				if kernSq != nil {
					return fmt.Errorf("multiple kernel.squashfs under %s", path)
				}
				kernSq, kernSqName = k, isoSeg(k)
			case strings.HasPrefix(nn, "initrd"):
				if initrd != nil {
					return fmt.Errorf("multiple initrd under %s", path)
				}
				initrd, initrdName = k, isoSeg(k)
			}
		}
		return nil
	}
	if err := walk(root, "", 0); err != nil {
		return nil, err
	}
	if kernSq == nil || initrd == nil {
		return nil, fmt.Errorf("%s: k3os kernel pair not found (sq=%v initrd=%v)",
			isoPath, kernSq != nil, initrd != nil)
	}
	got = map[string]string{}
	for _, s := range []struct {
		canon string
		file  *iso9660.File
		name  string
	}{{"kernelsquashfs", kernSq, kernSqName}, {"initrd", initrd, initrdName}} {
		dst := filepath.Join(outDir, s.name)
		w, err := os.Create(dst)
		if err != nil {
			return nil, err
		}
		err = budget.copy(w, s.file.Reader(), s.file.Size())
		w.Close()
		if err != nil {
			return nil, err
		}
		got[s.canon] = dst
	}
	// Recover vmlinuz — GRUB mounts kernel.squashfs and boots
	// (loop0)/vmlinuz, so the kernel lives at that path inside.
	kernDir := filepath.Join(outDir, "k3os-kernel")
	if err := os.MkdirAll(kernDir, 0o755); err != nil {
		return nil, err
	}
	vmlinuz := filepath.Join(kernDir, "vmlinuz")
	cmd := exec.Command("unsquashfs", "-f", "-d", kernDir, got["kernelsquashfs"], "vmlinuz")
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("unsquashfs vmlinuz: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if st, err := os.Stat(vmlinuz); err != nil || st.Size() < 1_000_000 {
		return nil, fmt.Errorf("unsquashfs produced no usable vmlinuz (%v)", err)
	}
	got["kernel"] = vmlinuz
	return got, nil
}
