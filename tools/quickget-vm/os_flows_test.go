// os_flows_test.go — deep offline tests: Windows Mido flow, macOS
// recovery pipeline, customConf, autoinstall, imageNormalize.
package main

import (
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// requireQemuImg skips when the real qemu-img is absent — image
// normalization, macOS recovery conversion and disk staging all run
// through the real tool: `-f raw` converts even byte-size fixtures,
// and a bogus dmg makes convert fail for real (the asserted path).
func requireQemuImg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
}

// realRecoveryPayload builds a stand-in for the Apple recovery dmg as
// downloadable bytes: a real qcow2 (the magic header lets `qemu-img
// convert` sniff the format with no -f flag) carrying >16 MiB of
// non-zero data so the converted raw image passes the hollow-output
// check exactly like a genuine recovery payload does.
func realRecoveryPayload(t *testing.T) string {
	t.Helper()
	requireQemuImg(t)
	dir := t.TempDir()
	raw := filepath.Join(dir, "seed.raw")
	f, err := os.Create(raw)
	if err != nil {
		t.Fatal(err)
	}
	block := []byte("quickemu-recovery-payload")
	for i := 0; i < 20*(1<<20)/len(block); i++ {
		if _, err := f.Write(block); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	qcow := filepath.Join(dir, "seed.qcow2")
	if out, err := exec.Command("qemu-img", "convert", "-f", "raw", "-O", "qcow2", raw, qcow).CombinedOutput(); err != nil {
		t.Fatalf("qemu-img seed: %v %s", err, out)
	}
	data, err := os.ReadFile(qcow)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDownloadWindowsWorkstation(t *testing.T) {
	stubFetchers(t)
	stubProbe(t, map[string]string{
		"software-download/windows": `<option value="1234">Windows 11`,
		"mdt.js":                    `?w=ABCDEF&rticks="+123456"`,
		"getskuinformation":         `{"Skus":[{"Id":1234,"LocalizedLanguage":"English International"}]}`,
		"GetProductDownloadLinks":   `{"ProductDownloadOptions":[{"Uri":"https://dl.microsoft.com/a/b/win-x64.iso?q=1"}]}`,
	})
	dir := t.TempDir()
	name, err := downloadWindowsWorkstation("11", "English International", dir)
	if err != nil || name == "" {
		t.Fatalf("workstation flow: %v %q", err, name)
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Fatal("iso not fetched")
	}
	// no SKU match → error
	_, err = downloadWindowsWorkstation("11", "Klingon", dir)
	if err == nil {
		t.Fatal("unknown language should fail")
	}
	// blocked flow: empty link response — the connector is dead but
	// the run must not be: evalcenter scraping yields nothing behind
	// the WAF and the static eval ISO carries the install instead
	// (probe-verified live on the Sentinel-blocked sweep host: win10
	// ENTERPRISEEVAL media downloaded and installed end to end).
	stubProbe(t, map[string]string{
		"software-download/windows": `<option value="1234">Windows 11`,
		"getskuinformation":         `{"Skus":[{"Id":1234,"LocalizedLanguage":"English International"}]}`,
		"GetProductDownloadLinks":   "",
	})
	name, err = downloadWindowsWorkstation("10", "English International", dir)
	if err != nil {
		t.Fatalf("blocked flow should recover via static eval ISO: %v", err)
	}
	if !strings.Contains(strings.ToUpper(name), "ENTERPRISEEVAL") {
		t.Fatalf("blocked flow should land the eval ISO, got %q", name)
	}
}

func TestDownloadWindowsServer(t *testing.T) {
	stubFetchers(t)
	stubProbe(t, map[string]string{
		"evalcenter": `<a href="https://go.microsoft.com/fwlink/p/?LinkID=111&clcid=0x409&culture=en-us&country=US">a</a>
			<a href="https://go.microsoft.com/fwlink/p/?LinkID=222&clcid=0x409&culture=en-us&country=US">b</a>
			<a href="https://go.microsoft.com/fwlink/p/?LinkID=333&clcid=0x409&culture=en-us&country=US">c</a>
			<a href="https://go.microsoft.com/fwlink/p/?LinkID=444&clcid=0x409&culture=en-us&country=US">d</a>`,
		"fwlink": "→https://dl.example.com/win-srv-2022.iso",
	})
	dir := t.TempDir()
	name, err := downloadWindowsServer("2022", "English", dir, "")
	if err != nil || name == "" {
		t.Fatalf("server flow: %v %q", err, name)
	}
	// enterprise/ltsc variants pick different link indexes.
	_, err = downloadWindowsServer("2022", "English", dir, "enterprise")
	if err != nil {
		t.Fatalf("enterprise: %v", err)
	}
	_, err = downloadWindowsServer("2022", "English", dir, "ltsc")
	if err != nil {
		t.Fatalf("ltsc: %v", err)
	}
	// empty page + release outside the static map → error
	stubProbe(t, map[string]string{})
	if _, err = downloadWindowsServer("2012", "English", dir, ""); err == nil {
		t.Fatal("no links and no static fallback should fail")
	}
	// empty page + known release + en-us → static ISO fallback
	// (evalcenter is a JS app now — the scrape yields nothing).
	stubProbe(t, map[string]string{
		"fwlink":                       "→https://dl.example.com/win-srv-2022.iso",
		"SERVER_EVAL_x64FRE_en-us.iso": "→https://dl.example.com/win-srv-2022.iso",
	})
	if name, err = downloadWindowsServer("2022", "English", dir, ""); err != nil || name == "" {
		t.Fatalf("static fallback: %v %q", err, name)
	}
}

func TestGetMacosFlow(t *testing.T) {
	stubFetchers(t)
	stubHTTPDL(t, realRecoveryPayload(t))
	stubProbe(t, map[string]string{
		"RecoveryImage": "https://oscdn.apple.com/x.dmg expires-dmg https://oscdn.apple.com/x.chunklist expires-cl",
	})
	dir := t.TempDir()
	// Fixed board — map iteration picks a random one and a board-
	// specific regression would flake instead of failing deterministically.
	rc := getMacos("ventura", filepath.Join(dir, "mac"), "amd64")
	if rc != 0 {
		t.Fatalf("getMacos rc=%d", rc)
	}
	if _, err := os.Stat(filepath.Join(dir, "mac", "RecoveryImage.img")); err != nil {
		t.Fatal("no RecoveryImage.img (real qemu-img convert should create it)")
	}
}

func TestAppleRecoveryUnits(t *testing.T) {
	stubProbe(t, map[string]string{
		"osrecovery.apple.com": "x",
		"RecoveryImage":        "f1 f2",
	})
	if s, err := appleRecoverySession(); err != nil || s == "" {
		t.Fatalf("session: %v", err)
	}
	fields, err := appleRecoveryInfo("sess", "mlb", "board", "os")
	if err != nil || len(fields) == 0 {
		t.Fatalf("info: %v", err)
	}
	// macFetch writes the body to dest.
	stubHTTPDL(t, "o")
	dst := filepath.Join(t.TempDir(), "o.bin")
	if rc := macFetch("https://oscdn.apple.com/x.dmg", dst, "tok"); rc != 0 {
		t.Fatal("macFetch failed")
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatal("dest not written")
	}
}

func TestCustomConfBranches(t *testing.T) {
	stubFetchers(t)
	oldU := finalURL
	finalURL = func(u string) string { return u } // passthrough
	defer func() { finalURL = oldU }()
	dir := t.TempDir()

	// URL input ending in .iso → fetch + conf.
	if rc := customConf(filepath.Join(dir, "u1"), "https://x/reactos-0.4.iso", ""); rc != 0 {
		t.Fatalf("url iso rc=%d", rc)
	}
	// URL not .iso/.img → error.
	if rc := customConf(filepath.Join(dir, "u2"), "https://x/f.txt", ""); rc != 1 {
		t.Fatal("non-iso url should fail")
	}
	// existing dir → mkdir error.
	existing := filepath.Join(dir, "u3")
	os.Mkdir(existing, 0o755)
	if rc := customConf(existing, "x.iso", ""); rc != 1 {
		t.Fatal("existing dir should fail")
	}
	// local file, OS detection variants.
	for _, tc := range []struct{ name, file, wantOS string }{
		{"freebsd", "FreeBSD-13.iso", "freebsd"},
		{"windows", "windows11.iso", "windows"},
		{"winserver", "windows-server-2022.iso", "windows-server"},
		{"qcow2", "disk.qcow2", "linux"},
		{"vmdk", "d.vmdk", "linux"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := filepath.Join(dir, tc.file)
			os.WriteFile(src, []byte("x"), 0o644)
			vm := filepath.Join(dir, "vm-"+tc.name)
			if rc := customConf(vm, src, "--disable-unattended"); rc != 0 {
				t.Fatalf("customConf rc=%d", rc)
			}
			b, _ := os.ReadFile(vm + ".conf")
			if !strings.Contains(string(b), tc.wantOS) {
				t.Fatalf("conf lacks %s: %s", tc.wantOS, b)
			}
		})
	}
}

func TestGenUbuntuAutoinstallReal(t *testing.T) {
	dir := t.TempDir()
	// Build an ISO holding casper/vmlinuz + casper/initrd — map values
	// are real source file paths on disk.
	kern, initrd := filepath.Join(dir, "vmlinuz"), filepath.Join(dir, "initrd")
	os.WriteFile(kern, []byte("k"), 0o644)
	os.WriteFile(initrd, []byte("i"), 0o644)
	iso := filepath.Join(dir, "u.iso")
	if err := qelib.WriteISO9660(iso, "u", map[string]string{
		"casper/vmlinuz": kern, "casper/initrd": initrd}, false); err != nil {
		t.Skip("WriteISO9660: " + err.Error())
	}
	vm := filepath.Join(dir, "vm")
	os.MkdirAll(vm, 0o755)
	conf := vm + ".conf"
	os.WriteFile(conf, []byte("guest_os=\"linux\"\n"), 0o644)
	t.Setenv("USER", "tester")
	t.Setenv("HOME", dir)
	rc := genUbuntuAutoinstall(vm, iso, conf)
	if rc != 0 {
		t.Fatalf("autoinstall rc=%d", rc)
	}
	b, _ := os.ReadFile(conf)
	for _, k := range []string{"kernel=", "initrd=", "autoinstall"} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("conf lacks %s", k)
		}
	}
	// The seed must carry the autoinstall user-data verbatim — the
	// stock cloud-init template would drop the autoinstall: section
	// and the install would come up interactive.
	ud, err := os.ReadFile(filepath.Join(vm, "user-data"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"autoinstall:", "version: 1", "identity:"} {
		if !strings.Contains(string(ud), k) {
			t.Fatalf("seed user-data lacks %q:\n%s", k, ud)
		}
	}
	// Passwordless sudo must ride autoinstall.user-data → first-boot
	// cloud-init write_files — late-commands /target writes do not
	// persist into the installed filesystem (verified live on 24.04).
	for _, k := range []string{"user-data:", "write_files:", "/etc/sudoers.d/"} {
		if !strings.Contains(string(ud), k) {
			t.Fatalf("seed user-data lacks %q:\n%s", k, ud)
		}
	}
	if strings.Contains(string(ud), "late-commands") {
		t.Fatalf("late-commands must not carry the sudoers write:\n%s", ud)
	}
	// bad iso → error.
	rc = genUbuntuAutoinstall(filepath.Join(dir, "v2"),
		filepath.Join(dir, "missing.iso"), conf)
	if rc != 1 {
		t.Fatal("bad iso should fail")
	}
}

func TestImageNormalizeMatrix(t *testing.T) {
	requireQemuImg(t)
	dir := t.TempDir()
	// .gz payload for batocera.
	gzf := filepath.Join(dir, "b.img.gz")
	f, _ := os.Create(gzf)
	w := gzip.NewWriter(f)
	w.Write([]byte("data"))
	w.Close()
	f.Close()
	if got := imageNormalize("batocera", "b.img.gz", dir); got != "b.img" {
		t.Fatalf("batocera: %q", got)
	}
	// .zip for freedos (extractZip already covered).
	os.WriteFile(filepath.Join(dir, "r.iso"), []byte("x"), 0o644)
	imageNormalize("freedos", "r.iso", dir)
	// easyos .img → qemu-img convert (stub creates disk.qcow2).
	os.WriteFile(filepath.Join(dir, "e.img"), []byte("x"), 0o644)
	if got := imageNormalize("easyos", "e.img", dir); got != "e" {
		t.Fatalf("easyos: %q", got)
	}
	// unknown os → passthrough.
	if got := imageNormalize("ubuntu", "u.iso", dir); got != "u.iso" {
		t.Fatalf("passthrough: %q", got)
	}
	// kolibrios .7z invalid → extract fails gracefully.
	os.WriteFile(filepath.Join(dir, "k.7z"), []byte("not-7z"), 0o644)
	imageNormalize("kolibrios", "k.7z", dir)
}

// Regression: customConf ignored the virtio-win fetch result — a
// failed driver download left a conf whose fixed_iso pointed at a
// missing ISO. It must abort like the sibling URL fetch does.
func TestCustomConfVirtioFetchFailure(t *testing.T) {
	dir := t.TempDir()
	old := fetch
	fetch = func(url, dest, sha string) int { return 1 }
	t.Cleanup(func() { fetch = old })
	src := filepath.Join(dir, "windows11.iso")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	vm := filepath.Join(dir, "vmw")
	if rc := customConf(vm, src, "--unattended"); rc == 0 {
		t.Fatal("failed virtio-win download must abort customConf")
	}
	if _, err := os.Stat(vm + ".conf"); err == nil {
		t.Fatal("no conf must be written over a failed driver download")
	}
}

// Regression: unattendedWindows ignored the SPICE MSI fetch results —
// autounattend.xml runs msiexec on both files, so a failed download
// shipped an ISO missing promised drivers.
func TestUnattendedDriverFetchFailure(t *testing.T) {
	dir := t.TempDir()
	old := fetch
	fetch = func(url, dest, sha string) int { return 1 }
	t.Cleanup(func() { fetch = old })
	if rc := unattendedWindows(dir, "w10", ""); rc == 0 {
		t.Fatal("failed SPICE driver download must abort")
	}
	if _, err := os.Stat(filepath.Join(dir, "unattended.iso")); err == nil {
		t.Fatal("unattended.iso must not be built over failed drivers")
	}
}
