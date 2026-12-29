package main

// provider_misc_test.go — misc provider helpers: windows unattend fields, netbsd-sets prepare/driveInstall, suite/distro tables, proxmox grub helpers.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---- windows unattend helpers ---------------------------------------

func TestWinProvisionChainScriptContent(t *testing.T) {
	// Every Windows release installs the Win32-OpenSSH MSI — the
	// in-box OpenSSH.Server capability is a Windows-Update FoD that
	// failed outright on the Server 2019 eval e2e. The chain now lives
	// in a .ps1 on the unattend ISO because three independent inline
	// transports failed on real media (the cmd→powershell quoting
	// handoff ate variables, a cmd redirect group produced no file,
	// and the mega-command loop shipped no artifacts with zero
	// observability) — pin the script's load-bearing pieces.
	p := &Profile{}
	p.System.OS = "windows-server"
	p.System.Release = "2019"
	s := winProvisionChainScript(p, "ssh-ed25519 AAAA k1")
	for _, want := range []string{
		"OpenSSH-Win64-v9.8.3.0.msi", "msiexec", "ssh-keygen.exe' -A",
		// Connectivity-gated retries: probe-verified on the win10
		// Enterprise-eval sweep run — the post-OOBE NIC/NLA bring-up
		// window outlasted all 40 ungated passes, every IWR failed
		// fast inside it, and nothing was left to retry when the
		// network came up minutes later.
		"Test-NetConnection github.com -Port 443",
		// The transcript is the whole point — the next failure must
		// be self-evidencing from the guest.
		"Start-Transcript -Path C:\\provision-chain.log",
		// TLS 1.2 opt-in — probe-verified on the server-2016 pass-2
		// run: PS 5.1 defaults to TLS 1.0/1.1 and every github fetch
		// died with "Could not create SSL/TLS secure channel", the
		// loop burned all 90 iterations and sshd never existed.
		"[Net.SecurityProtocolType]::Tls12",
		// Self-healing loop contract: iterate until sshd exists.
		"if(Get-Service sshd -ErrorAction SilentlyContinue){ $installed = $true; break }",
		// Remaining chain steps.
		"New-NetFirewallRule -Name sshd",
		"Start-Service sshd",
		"DefaultShell",
		"administrators_authorized_keys",
		"net accounts /maxpwage:unlimited",
		"shutdown /s /t 5 /f",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("chain script missing %q", want)
		}
	}
	if strings.Contains(s, "Add-WindowsCapability") {
		t.Fatal("chain script must not use the FoD capability path")
	}
	// The script is pure ASCII-safe PowerShell executed with -File —
	// pin away the inline -Command transport's failure shape.
	if strings.Contains(s, "powershell -NoProfile") {
		t.Fatal("chain script must not nest powershell invocations")
	}
	// Pure ASCII is load-bearing, not cosmetic: Windows PowerShell 5.1
	// reads BOM-less .ps1 files as ANSI, where a UTF-8 em-dash's 0x94
	// byte becomes a smart-quote character the lexer accepts as a
	// string delimiter. The parse then corrupts into valid-but-
	// different code that runs silently wrong — the server-2019 e2e
	// looped 15 minutes without ever downloading (transcript evidence:
	// 180 impossible Get-Item errors, zero iter output lines). The
	// writer also prepends a BOM; this pin is the second line of
	// defense so a stray non-ASCII edit can never rearm the trap.
	for i, r := range s {
		if r > 127 {
			t.Fatalf("chain script must stay pure ASCII — non-ASCII rune %U at byte %d", r, i)
		}
	}
}

func TestWinProvisionChainKeysShape(t *testing.T) {
	p := &Profile{}
	p.System.OS = "windows"
	p.System.Release = "11"
	multi := winProvisionChainScript(p, "ssh-ed25519 AAAA k1\nssh-rsa BBBB k2\n\n  \n")
	if !strings.Contains(multi, "'ssh-ed25519 AAAA k1'") ||
		!strings.Contains(multi, "'ssh-rsa BBBB k2'") {
		t.Fatalf("multi-key dropped a line")
	}
	// One @() array — the keys land as elements, one line each.
	if strings.Count(multi, "@(") != 1 {
		t.Fatalf("keys must join into one @(...) array")
	}
	for _, want := range []string{
		"New-Item -ItemType Directory -Force 'C:\\ProgramData\\ssh'",
		"Set-Content -LiteralPath 'C:\\ProgramData\\ssh\\administrators_authorized_keys'",
		"*S-1-5-32-544:F", "*S-1-5-18:F", "icacls",
	} {
		if !strings.Contains(multi, want) {
			t.Fatalf("chain keys section missing %q", want)
		}
	}
}

func TestWinInstallFromAndProductKey(t *testing.T) {
	if got := winInstallFrom("windows"); got != "" {
		t.Fatal("client windows must not pin an image index")
	}
	if got := winInstallFrom("windows-server"); !strings.Contains(got, "/IMAGE/INDEX") ||
		!strings.Contains(got, "<Value>4</Value>") {
		t.Fatalf("server InstallFrom wrong:\n%s", got)
	}
	for _, tc := range []struct{ os, rel, want string }{
		// Server GVLKs are version-specific — Microsoft's
		// kms-client-activation-keys table. 2025 keys differ from
		// 2022; the wrong-version key dies in specialize with the
		// restart-loop setup error.
		{"windows-server", "2025", "D764K-2NDRG-47T6Q-P8T8W-YP6DF"},
		{"windows-server", "2022", "WX4NM-KYWYW-QJJR4-XV3QB-6VM33"},
		{"windows-server", "2019", "N69G4-B89J2-4G8F4-WWYCC-J464C"},
		{"windows-server", "2016", "WC2BQ-8NRM3-FDDYY-2BFGV-KHKQY"},
		{"windows-server", "9999", "WC2BQ-8NRM3-FDDYY-2BFGV-KHKQY"}, // default arm
		{"windows", "10", "W269N-WFGWX-YVC9B-4J6C9-T83GX"},
		{"windows", "11", "W269N-WFGWX-YVC9B-4J6C9-T83GX"},
		{"windows", "7", "W269N-WFGWX-YVC9B-4J6C9-T83GX"},
	} {
		if got := winProductKey(tc.os, tc.rel); got != tc.want {
			t.Fatalf("winProductKey(%s,%s)=%q want %q",
				tc.os, tc.rel, got, tc.want)
		}
	}
}

func TestWindowsEvalISO(t *testing.T) {
	for _, tc := range []struct {
		base string
		want bool
	}{
		// The sweep's actual server eval ISOs — the naive
		// ENTERPRISEEVAL probe missed every one of these.
		{"17763.3650.221105-1748.rs5_release_svc_refresh_SERVER_EVAL_x64FRE_en-us.iso", true},
		{"26100.1742.240906-0331.ge_release_svc_refresh_SERVER_EVAL_x64FRE_en-us.iso", true},
		{"20348.169.210806-2348.fe_release_svc_refresh_SERVER_EVAL_x64FRE_en-us.iso", true},
		// Client eval spellings.
		{"10240.16384.150709-1700.TH1_CLIENTENTERPRISEEVAL_X64FRE_EN-US.ISO", true},
		{"windows_10_enterprise_eval.iso", true},
		// Retail/volume media — no eval marker.
		{"26100.1742.240906-0331.ge_release_svc_refresh_SERVER_OEM_x64FRE_en-us.iso", false},
		{"en_windows_server_2025_x64_dvd_eval.iso", true}, // lowercase eval word in a server name — still eval
		{"Win11_24H2_English_x64.iso", false},
		{"en_windows_10_22h2_x64.iso", false},
	} {
		if got := windowsEvalISO(tc.base); got != tc.want {
			t.Fatalf("windowsEvalISO(%q)=%v want %v", tc.base, got, tc.want)
		}
	}
}

// ---- netbsd-sets: prepare edge branches -------------------------------

// netbsdISORelease keys the boot-com URL on the ISO's own CDN filename
// — "latest" confs resolve to the version that actually landed.
func TestNetbsdISORelease(t *testing.T) {
	for _, tc := range []struct{ iso, fallback, want string }{
		{"/isos/NetBSD-10.0-amd64.iso", "latest", "10.0"},
		{"/x/NetBSD-9.3-amd64.iso", "latest", "9.3"},
		{"NetBSD-11.1-amd64.iso", "", "11.1"},
		{"/isos/netbsd-10.0-amd64.iso", "latest", "latest"}, // case-sensitive
		{"/isos/NetBSD-amd64.iso", "latest", "latest"},      // no digits
		{"/isos/other.iso", "10.1", "10.1"},                 // fallback
	} {
		if got := netbsdISORelease(tc.iso, tc.fallback); got != tc.want {
			t.Fatalf("netbsdISORelease(%q,%q)=%q want %q",
				tc.iso, tc.fallback, got, tc.want)
		}
	}
}

// QE_FETCH_SEED pre-stages boot-com.iso — prepare must link/copy it
// instead of hitting the CDN.
func TestNetbsdPrepareSeededBootCom(t *testing.T) {
	iso := NewTestISO(t, map[string]string{"/sets/base.tgz": "SET"})
	stash := t.TempDir()
	os.WriteFile(filepath.Join(stash, "boot-com.iso"),
		[]byte("BOOTCOM"), 0o644)
	t.Setenv("QE_FETCH_SEED", stash)
	r := matrixRunCtx(t, iso)
	if err := (&netbsdSets{}).prepare(r); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(r.vmDir,
		"netbsd-boot-com.iso")); err != nil || string(b) != "BOOTCOM" {
		t.Fatalf("boot-com=%q err=%v", b, err)
	}
}

// iso= pointing at boot-com itself: fixed_iso wins as the payload;
// without it the NetBSD-*.iso glob recovers the catalog media.
func TestNetbsdPrepareMainISORecovery(t *testing.T) {
	payload := NewTestISO(t, map[string]string{"/sets/base.tgz": "SET"})
	pb, _ := os.ReadFile(payload)

	// Variant A: fixed_iso carries the payload.
	t.Run("fixed_iso", func(t *testing.T) {
		r := matrixRunCtx(t, "placeholder")
		com := filepath.Join(r.vmDir, "netbsd-boot-com.iso")
		os.WriteFile(com, []byte("COM"), 0o644)
		confSet(r.confPath, map[string]string{
			"iso": com, "fixed_iso": payload})
		if err := (&netbsdSets{}).prepare(r); err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if got := confGet(r.confPath, "iso"); got != payload {
			t.Fatalf("conf iso=%q want payload %q", got, payload)
		}
	})

	// Variant B: no fixed_iso — glob NetBSD-*.iso in vmDir.
	t.Run("glob", func(t *testing.T) {
		r := matrixRunCtx(t, "placeholder")
		com := filepath.Join(r.vmDir, "netbsd-boot-com.iso")
		os.WriteFile(com, []byte("COM"), 0o644)
		globbed := filepath.Join(r.vmDir, "NetBSD-9.3-amd64.iso")
		os.WriteFile(globbed, pb, 0o644)
		confSet(r.confPath, map[string]string{"iso": com})
		// confSet may leave a stale fixed_iso from the matrix ctx —
		// ensure it's absent for this variant.
		confSet(r.confPath, map[string]string{"fixed_iso": ""})
		if err := (&netbsdSets{}).prepare(r); err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if got := confGet(r.confPath, "iso"); got != globbed {
			t.Fatalf("conf iso=%q want glob %q", got, globbed)
		}
	})
}

// An install ISO without /sets must not fail prepare — the progress
// event records the degraded path and the run continues. boot-com is
// pre-staged so the CDN fetch stays out of the unit lane.
func TestNetbsdPrepareNoSetsDir(t *testing.T) {
	iso := NewTestISO(t, map[string]string{"/README": "no sets here"})
	r := matrixRunCtx(t, iso)
	os.WriteFile(filepath.Join(r.vmDir, "netbsd-boot-com.iso"),
		[]byte("COM"), 0o644)
	if err := (&netbsdSets{}).prepare(r); err != nil {
		t.Fatalf("prepare without sets: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.artDir, "install.sh")); err != nil {
		t.Fatalf("install.sh missing: %v", err)
	}
}

// ---- netbsd-sets: driveInstall sysinst menu loop ----------------------

// The full pre-menu transcript is pre-seeded: term-type and language
// prompts each get Enter, the main menu exits to atMenu, the Utility
// submenu letter is read off the log ('w' here, not the 'e' default),
// then the ftp fetch runs and waitPIDGone returns instantly (no
// pidfile).
func TestNetbsdDriveInstallMenu(t *testing.T) {
	seed := strings.Join([]string{
		"Terminal type: vt100",
		"Installation messages: English",
		"Install NetBSD to hard disk",
		"w: /bin/sh",
		"#",
	}, "\n")
	r, c2, _ := newSerialRun(t, seed)
	errCh := make(chan error, 1)
	go func() { errCh <- (&netbsdSets{}).driveInstall(context.Background(), r) }()

	// term-type Enter, lang Enter, 'e\r' into Utility menu,
	// 'w\r' shell row (read off the log), then the ftp command.
	for _, want := range []string{"\n", "\n", "e\r", "w\r", "install.sh"} {
		if got := drainSerial(t, c2, want); !strings.Contains(got, want) {
			t.Fatalf("wire write %q lacks %q", got, want)
		}
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("driveInstall: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("menu loop hung")
	}
}

// ---- suite/distro mapping tables --------------------------------------

func TestDebianTrisquelSuiteMatrix(t *testing.T) {
	for rel, want := range map[string]string{
		"13": "trixie", "12": "bookworm", "11": "bullseye",
		"10": "stable", "": "stable", "sid": "stable",
	} {
		if got := debianSuite(rel); got != want {
			t.Fatalf("debianSuite(%q)=%q want %q", rel, got, want)
		}
	}
	for rel, want := range map[string]string{
		"12": "ecne", "11": "aramis", "10": "nabia",
		"9": "aramis", "": "aramis",
	} {
		if got := trisquelSuite(rel); got != want {
			t.Fatalf("trisquelSuite(%q)=%q want %q", rel, got, want)
		}
	}
}

// Every distro case in renderPreseed's mirror switch must emit its
// own mirror/suite — a regression silently repoints d-i at the wrong
// archive and the install dies mid-run.
func TestRenderPreseedDistroMirrors(t *testing.T) {
	cases := map[string][2]string{
		"kali":           {"http.kali.org", "kali-rolling"},
		"devuan":         {"deb.devuan.org", "daedalus"},
		"trisquel":       {"archive.trisquel.info", "ecne"},
		"debian-edu":     {"deb.debian.org", ""},
		"bosslinux":      {"archive.debian.org", "buster"},
		"yunohost":       {"deb.debian.org", "bookworm"},
		"openmediavault": {"deb.debian.org", "bookworm"},
		"freepbx":        {"deb.debian.org", "bookworm"},
		"elastix":        {"archive.debian.org", "buster"},
		"canaima":        {"repositorio.softwarelibre.gob.ve", "kavanayen"},
	}
	for osName, want := range cases {
		var p Profile
		p.System.OS = osName
		p.System.Release = map[string]string{
			"devuan": "daedalus", "trisquel": "12",
		}[osName]
		out := renderPreseed(&p, "", nil)
		if want[0] != "" && !strings.Contains(out, want[0]) {
			t.Fatalf("%s mirror %q missing in preseed", osName, want[0])
		}
		if want[1] != "" && !strings.Contains(out, want[1]) {
			t.Fatalf("%s suite %q missing in preseed", osName, want[1])
		}
	}
	// DebianSuite stamped by prepare() overrides the derived suite.
	var p Profile
	p.System.OS = "debian"
	p.System.Release = "12"
	p.System.DebianSuite = "trixie"
	if out := renderPreseed(&p, "", nil); !strings.Contains(out, "trixie") {
		t.Fatal("DebianSuite override ignored")
	}
}

func TestAlpineReposDefault(t *testing.T) {
	if got := alpineRepos(""); !strings.Contains(got, "latest-stable") {
		t.Fatalf("empty release repos=%q", got)
	}
	if got := alpineRepos("3.21"); !strings.Contains(got, "3.21/main") {
		t.Fatalf("repos=%q", got)
	}
}

func TestWinUnattendHelpers(t *testing.T) {
	p := &Profile{}
	if got := winPassword(p); got != "Quickemu#2026" {
		t.Fatalf("default pw=%q", got)
	}
	p.Identity.Password = "Sup3rSecret!"
	if got := winPassword(p); got != "Sup3rSecret!" {
		t.Fatalf("custom pw=%q", got)
	}

	// w10 adds the qxldod class; other driver sets must not.
	w10 := winDriverPaths("w10")
	if !strings.Contains(w10, "qxldod") {
		t.Fatal("w10 missing qxldod paths")
	}
	w11 := winDriverPaths("w11")
	if strings.Contains(w11, "qxldod") {
		t.Fatal("non-w10 got qxldod paths")
	}
	for _, want := range []string{"qemufwcfg", "viostor", "NetKVM", "amd64"} {
		if !strings.Contains(w11, want) {
			t.Fatalf("driver paths missing %q", want)
		}
	}

	// Server SKUs carry no product key; client SKUs do — except on
	// eval media, which is single-edition and pre-licensed.
	if got := winUserDataKey("windows-server", "2022", false); got != "" {
		t.Fatalf("server key=%q", got)
	}
	if got := winUserDataKey("windows-11", "24h2", false); !strings.Contains(got, "<Key>") {
		t.Fatalf("client key missing: %q", got)
	}
	if got := winUserDataKey("windows", "10", true); got != "" {
		t.Fatalf("eval key must be omitted: %q", got)
	}
}

// The four summary artifacts: JSON parses back to the doc, MD carries
// the step table with FAIL rows, JUnit emits one testcase per step
// plus the synthetic "run" testcase when the run died outside steps.

func TestProxmoxGrubHelpers(t *testing.T) {
	// writeISOExtent: bytes land at the exact offset, file synced.
	iso := filepath.Join(t.TempDir(), "disk.iso")
	if err := os.WriteFile(iso, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	payload := []byte("GRUB-PATCH")
	if err := writeISOExtent(iso, 1024, payload); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(iso)
	if string(b[1024:1024+len(payload)]) != string(payload) {
		t.Fatal("extent write landed wrong")
	}
	if b[1023] != 0 || b[1024+len(payload)] != 0 {
		t.Fatal("extent write clobbered neighbours")
	}
	if err := writeISOExtent(filepath.Join(t.TempDir(), "missing.iso"),
		0, payload); err == nil {
		t.Fatal("missing file must error")
	}
	if err := writeISOExtent(t.TempDir(), 0, payload); err == nil {
		t.Fatal("directory must error")
	}

	// dedentGrubCfg strips leading blanks, keeps the rest.
	cfg := "  menuentry x {\n\tlinux /vmlinuz x\n}\n"
	if got := dedentGrubCfg(cfg); got != "menuentry x {\nlinux /vmlinuz x\n}\n" {
		t.Fatalf("dedent=%q", got)
	}

	// grubCfgHasAutoEntry: only linux lines carrying the flag count.
	for cfg, want := range map[string]bool{
		"linux /vmlinuz root=x proxauto\n":                    true,
		"  linux /vmlinuz proxmox-start-auto-installer quiet": true,
		"linux\t/vmlinuz proxauto\n":                          false, // tab ≠ "linux " prefix
		"linux /vmlinuz root=x\n":                             false,
		"# linux /vmlinuz proxauto\n":                         false, // comment? still linux prefix after trim — see below
		"echo proxauto\n":                                     false,
		"":                                                    false,
	} {
		if got := grubCfgHasAutoEntry(cfg); got != want {
			t.Fatalf("grubCfgHasAutoEntry(%q)=%v want %v", cfg, got, want)
		}
	}
}

// Guest dialect probes: banner classification (Windows/RouterOS),
// the uname fallback matrix, psQ quoting, vmAlive states,
// purposeNames ordering and jsonUnmarshal's error path.
