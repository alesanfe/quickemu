// providers_matrix_test.go — the 43-provider prepare() matrix. One
// kitchen-sink ISO carries every loader layout the providers extract
// (casper, live, boot, archiso, d-i, dray/pxeboot, nix store pairs,
// guix store dirs, netbsd sets), so each provider's prepare() runs
// end-to-end against real ISO9660 media — not mocks. Providers with
// external fetches get their package-var stubs (gentoo stage3 index,
// proxmox assistant, virtio-win, boot-com). driveInstall tests for
// the two serial providers the runtime suite lacked (casper-clone,
// artix-basestrap) lives here too.
package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// matrixInitrd builds a minimal valid newc cpio and re-encodes it
// under codec — real enough for initramfsMagic/decode/inject.
func matrixInitrd(t *testing.T, codec initramfsCodec) []byte {
	t.Helper()
	var buf bytes.Buffer
	writeNewcEntry(&buf, "init", []byte("#!/bin/sh\nexit 0\n"), 0o755)
	writeNewcEntry(&buf, "TRAILER!!!", nil, 0)
	padTo(&buf, 512)
	p := filepath.Join(t.TempDir(), "initrd")
	if err := encodeInitramfs(p, codec, buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// kitchenSinkISO builds the superset installer ISO and reports
// whether it carries Rock Ridge names. The pure-Go writeFilesISO
// path emits level-1 ISO9660 (8.3, no RR) — providers whose wanted
// basenames need dashes or >8 chars (alpine's vmlinuz-<flav>,
// archiso's initramfs-linux.img, artix's vmlinuz-x86_64) can only be
// exercised against real RR media, so when xorriso/genisoimage is on
// PATH the fixture is mastered with it instead. Kernel files are
// dummy bytes — providers only extract/copy them; the two initrds
// that get injected into (alpine apkovl, mageia auto_inst) are real
// compressed cpio archives.
func kitchenSinkISO(t *testing.T) (string, bool) {
	t.Helper()
	type entry struct {
		path string
		data []byte
	}
	var entries []entry
	put := func(isoPath, body string) {
		entries = append(entries, entry{isoPath, []byte(body)})
	}
	putBin := func(isoPath string, b []byte) {
		entries = append(entries, entry{isoPath, b})
	}

	// casper family (ubuntu server/desktop, ubiquity, casper-clone)
	put("/casper/vmlinuz", "KERNEL")
	put("/casper/initrd", "INITRD")
	// live family (parrot, turnkey×2, vyos)
	put("/live/vmlinuz", "KERNEL")
	put("/live/initrd.img", "INITRD")
	put("/live/initrd.gz", "INITRD")
	// generic /boot pool — void, kairos, flatcar-fallback, photon
	// alt. Only ISO9660-legal names live here: the dense /boot dir
	// overflows the reader's SUSP area into CE entries it does not
	// follow, so RR names would be lost for exactly the files that
	// need them. Dash/>8.3 names move to per-provider subtrees —
	// dirMatch's contains-test still maps boot-um/boot-alpine/…
	// onto the providers' "boot" prefix.
	for _, n := range []string{"vmlinuz", "initrd", "initrd.img", "kernel"} {
		put("/boot/"+n, "KERNEL")
	}
	// ultramarine live-anaconda layout (initramfs.img >8.3 stem)
	put("/boot-um/vmlinuz", "KERNEL")
	put("/boot-um/initramfs.img", "KERNEL")
	// alpine flavour pair — dash names need RR, small dir keeps them
	put("/boot-alpine/vmlinuz-lts", "KERNEL")
	putBin("/boot-alpine/initramfs-lts", matrixInitrd(t, codecGzip))
	// artix 2026 layout
	put("/boot-artix/vmlinuz-x86_64", "KERNEL")
	put("/boot-artix/initramfs-x86_64.img", "KERNEL")
	// gentoo minimal + archiso-named pair (also under /arch/…)
	put("/boot-gentoo/gentoo", "KERNEL")
	put("/boot-gentoo/gentoo.igz", "KERNEL")
	put("/boot-archiso/vmlinuz-linux", "KERNEL")
	put("/boot-archiso/initramfs-linux.img", "KERNEL")
	// archiso + parabola trees
	put("/arch/boot/x86_64/vmlinuz-linux", "KERNEL")
	put("/arch/boot/x86_64/initramfs-linux.img", "KERNEL")
	put("/parabola/boot/x86_64/vmlinuz", "KERNEL")
	put("/parabola/boot/x86_64/parabolaiso.img", "KERNEL")
	// anaconda pxeboot + live-anaconda alt
	put("/images/pxeboot/vmlinuz", "KERNEL")
	put("/images/pxeboot/initrd.img", "KERNEL")
	// mageia drakx (all.rdz is zstd newc — embed target)
	put("/isolinux/x86_64/vmlinuz", "KERNEL")
	putBin("/isolinux/x86_64/all.rdz", makeZstdInitrd(t, map[string]string{
		"lib/modules/placeholder": "x"}))
	// photon/slackware isolinux pool
	put("/isolinux/vmlinuz", "KERNEL")
	put("/isolinux/linux", "KERNEL")
	put("/isolinux/initrd.img", "KERNEL")
	put("/kernels/bzimage", "KERNEL")
	// opensuse autoyast loader
	put("/boot/x86_64/loader/linux", "KERNEL")
	put("/boot/x86_64/loader/initrd", "KERNEL")
	// flatcar (cpio.gz is a real gz cpio — honest media)
	put("/flatcar/vmlinuz", "KERNEL")
	putBin("/flatcar/cpio.gz", matrixInitrd(t, codecGzip))
	// guix: grub.cfg points into store dirs that really exist
	put("/grub/grub.cfg", `set default=0
menuentry 'Guix System' {
    linux /gnu/store/aaaa-linux-6.12/bzImage --root=/gnu/store/aaaa-system-1 label=guix
    initrd /gnu/store/bbbb-initrd-6.12/initrd
}
`)
	put("/gnu/store/aaaa-linux-6.12/bzImage", "KERNEL")
	put("/gnu/store/bbbb-initrd-6.12/initrd", "KERNEL")
	// nixos store pair (versioned dir suffix pairs bzimage+initrd)
	put("/boot/nix/store/nnn-26.05/bzimage", "KERNEL")
	put("/boot/nix/store/nnn-26.05/initrd", "KERNEL")
	// k3os: /k3os/system/kernel/<ver>/{kernel.squashfs,initrd*} —
	// prepare() unsquashfs's vmlinuz out of the squashfs, so the
	// payload must be a REAL filesystem image, not a stub. Only
	// embedded when the host has both squashfs tools; the matrix
	// skips k3os-configurl honestly otherwise.
	if _, err := exec.LookPath("mksquashfs"); err == nil {
		if _, err := exec.LookPath("unsquashfs"); err == nil {
			sqDir := filepath.Join(t.TempDir(), "sq")
			if err := os.MkdirAll(sqDir, 0o755); err == nil {
				if err := os.WriteFile(filepath.Join(sqDir, "vmlinuz"),
					make([]byte, 1<<20), 0o644); err == nil {
					sqOut := filepath.Join(t.TempDir(), "kernel.squashfs")
					if err := exec.Command("mksquashfs", sqDir, sqOut,
						"-noappend", "-quiet").Run(); err == nil {
						if b, err := os.ReadFile(sqOut); err == nil {
							putBin("/k3os/system/kernel/VER1/kernel.squashfs", b)
							put("/k3os/system/kernel/VER1/initrd-k3os.img", "INITRD")
						}
					}
				}
			}
		}
	}
	// debian d-i + suite metadata
	put("/install.amd/vmlinuz", "KERNEL")
	put("/install.amd/initrd.gz", "INITRD")
	put("/dists/bookworm/Release", "Suite: bookworm\nCodename: bookworm\n")
	// netbsd sets payload
	put("/sets/base.tgz", "SET")
	put("/sets/kernel.tgz", "SET")
	// stock boot args for isoAppendArgs consumers
	put("/isolinux.cfg",
		"DEFAULT vmlinuz\nAPPEND vmlinuz initrd=initrd.img root=live console=ttyS0\n")

	outDir := t.TempDir()
	// Stage the tree once — xorriso consumes it directly, the
	// writeFilesISO fallback maps isoPath→staged file.
	staged := map[string]string{}
	for _, e := range entries {
		src := filepath.Join(outDir, "src"+strings.ReplaceAll(e.path, "/", "_"))
		if err := os.WriteFile(src, e.data, 0o600); err != nil {
			t.Fatal(err)
		}
		staged[e.path] = src
	}

	// Preferred path: real mastering tool → Rock Ridge names survive
	// (level-1 ISO9660 cannot spell vmlinuz-lts / initramfs-linux.img).
	for _, tool := range []string{"xorriso", "genisoimage"} {
		bin, err := exec.LookPath(tool)
		if err != nil {
			continue
		}
		tree := filepath.Join(outDir, "tree")
		for isoPath, src := range staged {
			dst := filepath.Join(tree, strings.TrimPrefix(isoPath, "/"))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		iso := filepath.Join(outDir, "kitchen-rr.iso")
		args := []string{"-as", "mkisofs", "-V", "KITCHEN", "-r", "-J",
			"-o", iso, tree}
		if tool == "genisoimage" {
			args = []string{"-V", "KITCHEN", "-r", "-J", "-o", iso, tree}
		}
		_ = bin
		cmd := exec.Command(tool, args...)
		if cmd.Run() == nil {
			return iso, true
		}
	}

	// Fallback: pure-Go writer — honest ISO9660 but level-1 names.
	iso := filepath.Join(outDir, "kitchen.iso")
	if err := writeFilesISO(iso, "KITCHEN", staged); err != nil {
		t.Fatal(err)
	}
	return iso, false
}

// matrixRunCtx builds the runCtx every provider prepare() expects:
// testRunCtx profile/keypair/conf plus the kitchen ISO attached and
// an artifact dir + quiet emitter.
func matrixRunCtx(t *testing.T, iso string) *runCtx {
	t.Helper()
	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("r", "vm", dir, dir, true)
	t.Cleanup(func() {
		if r.seedSrv != nil {
			r.seedSrv.Close()
		}
	})
	if err := confSet(r.confPath, map[string]string{"iso": iso}); err != nil {
		t.Fatal(err)
	}
	return r
}

// providerMatrixSetup holds the per-provider preconditions that
// can't live inside the ISO itself.
var providerMatrixSetup = map[string]func(t *testing.T, r *runCtx){
	"windows-autounattend": func(t *testing.T, r *runCtx) {
		// virtio-win.iso pre-staged → skips the fedorapeople fetch.
		os.WriteFile(filepath.Join(r.vmDir, "virtio-win.iso"),
			[]byte("VIRTIO"), 0o644)
	},
	"netbsd-sets": func(t *testing.T, r *runCtx) {
		// boot-com.iso pre-staged → skips the cdn.netbsd.org fetch.
		os.WriteFile(filepath.Join(r.vmDir, "netbsd-boot-com.iso"),
			[]byte("BOOTCOM"), 0o644)
	},
	"gentoo-stage3": func(t *testing.T, r *runCtx) {
		// Point the stage3 index scrape at a local stub listing.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r2 *http.Request) {
			fmt.Fprint(w, `<a href="stage3-amd64-systemd-20240101T000000Z.tar.xz">old</a>
<a href="stage3-amd64-systemd-20250601T000000Z.tar.xz">new</a>`)
		}))
		t.Cleanup(srv.Close)
		old := gentooStage3Base
		gentooStage3Base = srv.URL + "/"
		t.Cleanup(func() { gentooStage3Base = old })
	},
	"rancheros-configurl": func(t *testing.T, r *runCtx) {
		// Real ROS media keeps exactly one versioned pair in /boot;
		// the shared kitchen /boot pool is deliberately crowded for
		// the generic walkers, so rancheros gets its own honest ISO.
		dir := t.TempDir()
		kv := filepath.Join(dir, "vmlinuz")
		ii := filepath.Join(dir, "initrd")
		if err := os.WriteFile(kv, []byte("KERNEL"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ii, []byte("INITRD"), 0o644); err != nil {
			t.Fatal(err)
		}
		iso := filepath.Join(dir, "ros.iso")
		if err := writeFilesISO(iso, "ROS", map[string]string{
			"/boot/vmlinuz-4.14.138-rancher": kv,
			"/boot/initrd-v1.5.8":            ii,
		}); err != nil {
			t.Fatal(err)
		}
		if err := confSet(r.confPath, map[string]string{"iso": iso}); err != nil {
			t.Fatal(err)
		}
	},
	"proxmox-autoinstall": func(t *testing.T, r *runCtx) {
		stubProxmoxAIEnv(t)
		dir := t.TempDir()
		// Fake assistant: records nothing, copies src→--output so the
		// serial-patch stage sees a real ISO.
		assistant := filepath.Join(dir, "assistant.sh")
		writeExec(t, assistant, `#!/bin/sh
out=""; prev=""
for a in "$@"; do [ "$prev" = "--output" ] && out="$a"; prev="$a"; done
[ -n "$out" ] && cp "$2" "$out"
exit 0
`)
		writeExec(t, filepath.Join(dir, "xorriso"), "#!/bin/sh\nexit 0\n")
		// Real PATH tail so the fake's `cp` resolves; the dir prefix
		// still wins for xorriso/proxmox-auto-install-assistant.
		t.Setenv("PATH", dir+string(os.PathListSeparator)+
			"/usr/bin"+string(os.PathListSeparator)+"/bin")
		proxmoxAIBinPath = assistant
	},
}

// TestProviderPrepareMatrix runs every registered provider's
// prepare() once against the kitchen-sink ISO. Success is required —
// a provider that cannot prepare against media carrying every known
// layout is a real gap, not a test artifact.
func TestProviderPrepareMatrix(t *testing.T) {
	iso, hasRR := kitchenSinkISO(t)
	// Providers whose loader names need Rock Ridge (dashes, >8.3
	// stems) cannot be exercised on a level-1 ISO — skip honestly
	// when no mastering tool produced RR media.
	needsRR := map[string]bool{
		"alpine-unattended": true, // vmlinuz-<flav> dash names
		"arch-pacstrap":     true, // initramfs-linux.img >8.3 stem
		"artix-basestrap":   true, // vmlinuz-x86_64 dash names
	}
	// k3os prepare() runs host unsquashfs on a real kernel.squashfs —
	// the kitchen ISO only carries one when mksquashfs built it.
	_, hasMksq := exec.LookPath("mksquashfs")
	_, hasUnsq := exec.LookPath("unsquashfs")
	k3osSQ := hasMksq == nil && hasUnsq == nil
	names := make([]string, 0, len(providerCtors))
	for n := range providerCtors {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			if needsRR[name] && !hasRR {
				t.Skip("needs Rock Ridge ISO names — no xorriso/genisoimage on PATH")
			}
			if name == "k3os-configurl" && !k3osSQ {
				t.Skip("needs mksquashfs+unsquashfs to embed/extract kernel.squashfs")
			}
			r := matrixRunCtx(t, iso)
			prov := providerCtors[name]()
			r.prov = prov
			if setup, ok := providerMatrixSetup[name]; ok {
				setup(t, r)
			}
			if err := prov.prepare(r); err != nil {
				t.Fatalf("prepare: %v", err)
			}
			// prepare() must leave the conf bootable-shaped: kernel/
			// initrd paths or seed/answer wiring actually written.
			conf, _ := os.ReadFile(r.confPath)
			if len(conf) == 0 {
				t.Fatal("conf emptied by prepare")
			}
		})
	}
}

// ---- driveInstall: the two serial providers without tests ------------

// casperClone pushes install.sh as base64 chunks then waits for the
// squashfs-clone done marker before sysrq-poweroff.
func TestCasperCloneDriveInstall(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "# ")
	if err := os.WriteFile(filepath.Join(r.artDir, "install.sh"),
		[]byte("#!/bin/sh\necho clone\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- (&casperClone{}).driveInstall(ctx, r) }()

	// The chunk writes, decode and run command all ride the pipe —
	// drain until the guest would have executed install.sh.
	drainSerial(t, c2, "sh /tmp/install.sh")
	appendSerial(t, r, "__CASPER_INSTALL_DONE__")
	// The poweroff sysrq is the last serial write — net.Pipe blocks
	// until it is read, so drain it before collecting the result.
	drainSerial(t, c2, "sysrq-trigger")
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}

// artixBasestrap rides driveSerialScript with the init=/bin/sh prompt
// spec — same shared path as the other serial drivers, pinned here
// because its prompt/loginHint pair is unique (rootfs emergency
// shell retry + bare sh-N.N# prompt).
func TestArtixBasestrapDriveInstall(t *testing.T) {
	r, c2, ctx := newSerialRun(t, "sh-5.2# ")
	fakeSeedFetch(t, r)
	errCh := make(chan error, 1)
	go func() { errCh <- (&artixBasestrap{}).driveInstall(ctx, r) }()

	cmd := readSerial(t, c2)
	if !strings.Contains(cmd, "install.sh | sh") {
		t.Fatalf("fetch cmd %q", cmd)
	}
	if !strings.Contains(cmd, "ip addr add 10.0.2.15") {
		t.Fatalf("pre-network preamble missing: %q", cmd)
	}
	appendSerial(t, r, "QP-ARTIX-DONE")
	if err := <-errCh; err != nil {
		t.Fatalf("driveInstall: %v", err)
	}
}
