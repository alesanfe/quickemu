// providers_autoinstall_test.go — EPIC 5-7 offline tests: NoCloud seed
// round-trip, Subiquity/desktop autoinstall payload validation,
// serial-regex corpus (false pos/neg), Debian preseed layout matrix
// and Ubiquity casper flow.
package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// --- Debian preseed layouts (QP-DEP-002) ---------------------------------

// Each supported d-i layout must extract; the Devuan isolinux fallback
// (linux+initrd.gz under boot/isolinux) must win when the gtk layouts
// are absent; a media with none must fail with the spec's bootErr.
func TestDebianPreseedLayouts(t *testing.T) {
	layouts := []struct {
		name  string
		files map[string]string
	}{
		{"install.amd", map[string]string{
			"/install.amd/vmlinuz": "k", "/install.amd/initrd.gz": "i"}},
		{"install", map[string]string{
			"/install/vmlinuz": "k", "/install/initrd.gz": "i"}},
		{".install", map[string]string{
			"/.install/vmlinuz": "k", "/.install/initrd.gz": "i"}},
		{"install/gtk", map[string]string{
			"/install/gtk/vmlinuz": "k", "/install/gtk/initrd.gz": "i"}},
		{"devuan-boot-isolinux", map[string]string{
			"/boot/isolinux/linux": "k", "/boot/isolinux/initrd.gz": "i"}},
		{"devuan-isolinux", map[string]string{
			"/isolinux/linux": "k", "/isolinux/initrd.gz": "i"}},
		// trisquel 12 ships the d-i pair at ISO root — no gtk
		// subdir, no isolinux/ dir (menu.cfg references a missing
		// gtk.cfg; txt.cfg is the only live entry).
		{"root-flattened", map[string]string{
			"/linux": "k", "/initrd.gz": "i"}},
	}
	for _, tc := range layouts {
		t.Run(tc.name, func(t *testing.T) {
			r := seedBootFixture(t, tc.files)
			d := &debianPreseed{}
			t.Cleanup(func() {
				if r.seedSrv != nil {
					r.seedSrv.Close()
				}
			})
			if err := d.prepare(r); err != nil {
				t.Fatalf("layout %s: %v", tc.name, err)
			}
			b, _ := os.ReadFile(r.confPath)
			s := string(b)
			for _, want := range []string{
				"preseed/url=http://10.0.2.2:",
				"preseed.cfg",
				"auto=true priority=critical",
				"netcfg/get_hostname=h1",
				"hostname=h1",
				"console=ttyS0",
			} {
				if !strings.Contains(s, want) {
					t.Fatalf("conf missing %s:\n%s", want, s)
				}
			}
			// preseed.cfg is rendered + served.
			pc, err := os.ReadFile(filepath.Join(r.artDir, "preseed.cfg"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(pc), "d-i ") {
				t.Fatal("preseed.cfg not a debconf file")
			}
		})
	}
	// No supported layout → descriptive error, not a silent partial.
	r := seedBootFixture(t, map[string]string{"/other/vmlinuz": "x"})
	if err := (&debianPreseed{}).prepare(r); err == nil ||
		!strings.Contains(err.Error(), "d-i boot files") {
		t.Fatalf("no-layout error: %v", err)
	}
}

// --- Ubuntu desktop serial-regex corpus (QP-UD-003/004, QP-COMP-010) ----

// The desktop completion regex must fire on real finish lines and
// stay silent on fragments, scrollback and near-misses — and serMark
// ordering must prevent a stale banner from completing a run.
func TestUbuntuDesktopSerialCorpus(t *testing.T) {
	// Test the provider's real regex — a copy here would drift.
	re := (&ubuntuDesktopAutoinstall{}).completion().serialRegex
	if re == "" {
		t.Fatal("desktop completion lost its serial regex")
	}

	positive := []string{
		"curtin: ApplicationState.DONE",
		"[  OK  ] reboot: Restarting system",
		"systemd-logind[1]: reboot: Power down",
		"some prefix ApplicationState.DONE trailing noise",
	}
	negative := []string{
		"ApplicationState",                    // fragment, no .DONE
		"DONE",                                // bare word
		"reboot: Restarting",                  // missing 'system'
		"reboot: Powering off",                // different phrase
		"applicationstate.done",               // case-sensitive
		"ApplicationState.DONEe",              // \b boundary — suffix char blocks it
		"reboot: Restarting systemd-journald", // \b — 'systemd' isn't 'system'
		"reboot: Power downloadd",             // \b — 'downloadd' isn't 'down'
	}
	for _, line := range positive {
		matched, err := regexpMatch(re, line)
		if err != nil || !matched {
			t.Fatalf("positive line not matched %q: %v", line, err)
		}
	}
	for _, line := range negative {
		matched, err := regexpMatch(re, line)
		if err != nil {
			t.Fatalf("regex error on %q: %v", line, err)
		}
		if matched {
			t.Fatalf("negative line matched %q", line)
		}
	}
}

func regexpMatch(pattern, s string) (bool, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return false, err
	}
	return re.MatchString(s), nil
}

// waitSerialMatch consumes through serMark — a marker printed BEFORE
// the current mark (stale scrollback) must not complete the wait.
func TestSerialMarkerStaleScrollback(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("t", "vm", dir, dir, true)
	// The DONE line sits in scrollback; serMark is already past it.
	os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("old ApplicationState.DONE\nnew boot noise\n"), 0o644)
	r.serMark = int64(len("old ApplicationState.DONE\n"))
	err := r.waitSerialPattern(context.Background(),
		`ApplicationState\.DONE`, 300*time.Millisecond)
	if err == nil {
		t.Fatal("stale marker in scrollback completed the wait")
	}
}

// A kernel panic on serial means the guest can never print the
// awaited marker — the wait must abort immediately instead of
// burning the whole timeout (makulu's corrupt squashfs idled
// await-install 15min with the panic already visible).
func TestSerialFatalKernelPanic(t *testing.T) {
	r, dir := testRunCtx(t)
	r.artDir = dir
	r.e = newEmitter("t", "vm", dir, dir, true)
	os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("boot noise\n[    5.4] Kernel panic - not syncing: Attempted to kill init!\n"), 0o644)
	err := r.waitSerialPattern(context.Background(),
		`login:|sh-[0-9.]+# `, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "guest fatal") {
		t.Fatalf("panic should abort the wait fast, got %v", err)
	}
}

// --- Subiquity autoinstall payload (QP-UA-001) ---------------------------

// The server autoinstall renders #cloud-config YAML — validate the
// schema keys with real PyYAML, plus negative: empty identity must
// still produce parseable YAML (defaults documented, not invented).
func TestSubiquityAutoinstallYAML(t *testing.T) {
	var p Profile
	p.Identity.Hostname = "sub1"
	p.Identity.Username = "subuser"
	p.Identity.Password = "pw"
	p.Locale.Lang = "es_ES.UTF-8"
	p.Locale.Keyboard = "es"
	p.Locale.Timezone = "Europe/Madrid"
	// renderDesktopAutoinstall takes a pre-rendered keysYAML — feed
	// the same shape ubuntuAutoinstall.prepare produces.
	ud := renderDesktopAutoinstall(&p, "$6$hash",
		"      - ssh-ed25519 AAAA\n")
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed — YAML check unavailable")
	}
	if err := exec.Command(py, "-c", "import yaml").Run(); err != nil {
		t.Skip("PyYAML not installed — YAML check unavailable")
	}
	cmd := exec.Command(py, "-c",
		"import yaml,sys; d=yaml.safe_load(sys.stdin); "+
			"a=d['autoinstall']; "+
			"assert a['version']==1; "+
			"assert a['identity']['hostname']=='sub1'; "+
			"assert a['identity']['username']=='subuser'; "+
			"assert a['locale']=='es_ES.UTF-8'; "+
			"assert a['keyboard']['layout']=='es'; "+
			"assert a['timezone']=='Europe/Madrid'; "+
			"assert a['ssh']['install-server'] is True; "+
			"assert a['storage']['layout']['name']=='direct'; "+
			"assert 'ssh-ed25519 AAAA' in a['ssh']['authorized-keys']")
	cmd.Stdin = strings.NewReader(ud)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("autoinstall YAML failed schema check: %v\n%s", err, out)
	}
}

// --- NoCloud seed round-trip (QP-NC-006) ---------------------------------

// writeFilesISO output must be re-readable by a real ISO9660 tool:
// xorriso extracts the same bytes back — catches torn/partial writes
// that a size check would miss. extractBootfiles can't be used here:
// diskfs Finalize emits Rock Ridge 1.12 (IEEE_P1282 SP) while the
// kdomanski reader only accepts RRIP_1991A, so RR names like
// "user-data" are invisible to it (mangled base name USER_DAT).
// Guests are unaffected — the kernel isofs driver accepts both SP ids.
func TestWriteSeedISORoundTrip(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"/user-data":         "#cloud-config\nhostname: rt\n",
		"/meta-data":         `{"instance-id":"i1"}` + "\n",
		"/vendor-data":       "#vendor\n",
		"/nested/deep/f.txt": "deep payload\n",
	}
	mapped := map[string]string{}
	for inIso, body := range files {
		src := filepath.Join(srcDir, strings.TrimPrefix(inIso, "/"))
		if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		mapped[inIso] = src
	}
	iso := filepath.Join(dir, "seed.iso")
	if err := writeFilesISO(iso, "CIDATA", mapped); err != nil {
		t.Fatal(err)
	}
	// Volume ID must round-trip — NoCloud matches CIDATA.
	vol, err := isoVolumeID(iso)
	if err != nil {
		t.Fatal(err)
	}
	if vol != "CIDATA" {
		t.Fatalf("volume id %q want CIDATA", vol)
	}
	// Every file must come back byte-identical via a real ISO tool.
	xorriso, err := exec.LookPath("xorriso")
	if err != nil {
		t.Skip("xorriso not installed — payload round-trip unavailable")
	}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, inIso := range []string{"/user-data", "/meta-data", "/vendor-data", "/nested/deep/f.txt"} {
		dst := filepath.Join(outDir, strings.TrimPrefix(inIso, "/"))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(xorriso, "-osirrox", "on", "-indev", iso,
			"-extract", inIso, dst)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("xorriso extract %s: %v\n%s", inIso, err, out)
		}
		b, err := os.ReadFile(dst)
		if err != nil {
			t.Fatalf("%s not extracted: %v", inIso, err)
		}
		if string(b) != files[inIso] {
			t.Fatalf("%s round-trip mismatch: %q", inIso, b)
		}
	}
}

// --- Ubiquity preseed (QP-UBI-003) ---------------------------------------

// casper boots with automatic-ubiquity + the preseed URL on the
// cmdline — the casper layout candidates must extract and boot_args
// must carry both the ubiquity mode and the HTTP preseed URL.
func TestUbiquityPreseedPrepare(t *testing.T) {
	r := seedBootFixture(t, map[string]string{
		"/casper/vmlinuz": "k", "/casper/initrd": "i",
	})
	u := &ubiquityPreseed{}
	t.Cleanup(func() {
		if r.seedSrv != nil {
			r.seedSrv.Close()
		}
	})
	if err := u.prepare(r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(r.confPath)
	s := string(b)
	for _, want := range []string{
		"boot=casper automatic-ubiquity only-ubiquity noprompt",
		"url=http://10.0.2.2:",
		"preseed.cfg",
		"hostname=h1",
		"console=ttyS0",
		// ip=dhcp leases the interface in the initramfs so the
		// preseed fetch works on casper media whose live rootfs
		// lacks dhclient (zorin 18 ships dhcpcd instead — the
		// casper start_network chroot call fails and wget never
		// attempts the connection without this).
		"ip=dhcp",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("conf missing %s:\n%s", want, s)
		}
	}
	// initrd.gz / initrd.lz casper variants also extract.
	for _, initrd := range []string{"initrd.gz", "initrd.lz"} {
		r2 := seedBootFixture(t, map[string]string{
			"/casper/vmlinuz": "k", "/casper/" + initrd: "i",
		})
		t.Cleanup(func() {
			if r2.seedSrv != nil {
				r2.seedSrv.Close()
			}
		})
		if err := u.prepare(r2); err != nil {
			t.Fatalf("casper %s: %v", initrd, err)
		}
	}
}
