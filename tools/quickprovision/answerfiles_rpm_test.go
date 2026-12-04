package main

// answerfiles_rpm_test.go — branch matrix for the kickstart media
// classifiers and mirror/source URL builders. These decide whether
// anaconda gets `url --mirrorlist` vs a spelled-out repo tree, so a
// wrong token silently breaks unattended installs.

import (
	"strings"
	"testing"
)

func profOS(os, edition string) *Profile {
	var p Profile
	p.System.OS = os
	p.System.Edition = edition
	return &p
}

func TestKickstartNetinst(t *testing.T) {
	cases := []struct {
		os, edition, iso string
		want             bool
	}{
		// OS overrides — netinst-only products.
		{"ovirt-node", "", "anything.iso", true},
		{"ultramarine", "", "x.iso", true},
		{"springdale", "", "x.iso", true},
		// Edition tokens.
		{"fedora", "Boot", "x.iso", true},
		{"fedora", "Netinst", "x.iso", true},
		{"fedora", "netboot", "x.iso", true},
		{"fedora", "Network", "x.iso", true},
		{"fedora", "Everything", "x.iso", true},
		{"fedora", "netinstall", "x.iso", true},
		{"fedora", "Workstation", "x.iso", false},
		{"fedora", "", "x.iso", false},
		// ISO basename tokens (netinst family only).
		{"fedora", "", "Fedora-netinst-x86_64.iso", true},
		{"fedora", "", "Fedora-NetBoot.iso", true},
		{"fedora", "", "fedora-netinstall.iso", true},
		// "everything"/"minimal" are full/local media — NOT netinst.
		{"fedora", "", "Fedora-Everything-x86_64.iso", false},
		{"fedora", "", "fedora-minimal.iso", false},
		// Case-insensitive basename match.
		{"fedora", "", "FEDORA-NETINST.iso", true},
	}
	for _, c := range cases {
		got := kickstartNetinst(profOS(c.os, c.edition), c.iso)
		if got != c.want {
			t.Errorf("netinst(%s,%q,%q) = %v want %v",
				c.os, c.edition, c.iso, got, c.want)
		}
	}
}

func TestKickstartMinimalMedia(t *testing.T) {
	cases := []struct {
		os, edition, iso string
		want             bool
	}{
		{"rockylinux", "minimal", "Rocky-9-x86_64.iso", true},
		{"rockylinux", "Minimal", "x.iso", true}, // EqualFold
		{"rockylinux", "", "Rocky-9-x86_64-minimal.iso", true},
		{"rockylinux", "", "Rocky-9-x86_64.iso", false},
		{"rockylinux", "everything", "Rocky-9-Everything.iso", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		got := kickstartMinimalMedia(profOS(c.os, c.edition), c.iso)
		if got != c.want {
			t.Errorf("minimal(%s,%q,%q) = %v want %v",
				c.os, c.edition, c.iso, got, c.want)
		}
	}
}

func TestKickstartMirrorRepos(t *testing.T) {
	// Non-minimal media → no supplement repos.
	if got := kickstartMirrorRepos(profOS("rockylinux", ""),
		"Rocky-9-x86_64.iso"); got != nil {
		t.Fatalf("non-minimal repos = %v", got)
	}
	// Rocky minimal: repo trees are keyed by MAJOR only — 9.5 → /9/.
	got := kickstartMirrorRepos(profOS("rockylinux", "minimal"),
		"Rocky-9.5-x86_64-minimal.iso")
	if len(got) != 2 {
		t.Fatalf("rocky repos = %v", got)
	}
	wantBase := "https://dl.rockylinux.org/pub/rocky/9/"
	if got[0].url != wantBase+"BaseOS/x86_64/os/" ||
		got[1].url != wantBase+"AppStream/x86_64/os/" {
		t.Fatalf("rocky urls = %v", got)
	}
	if got[0].name != "rockylinux-baseos" {
		t.Fatalf("repo name = %q", got[0].name)
	}
	// Alma → almalinux.org mirror.
	got = kickstartMirrorRepos(profOS("alma", "minimal"),
		"AlmaLinux-10-x86_64-minimal.iso")
	if len(got) != 2 ||
		!strings.HasPrefix(got[0].url, "https://repo.almalinux.org/almalinux/10/") {
		t.Fatalf("alma repos = %v", got)
	}
	// TencentOS/OpenCloudOS → tencent mirrors keyed by full rel.
	for _, os := range []string{"tencentos", "opencloudos"} {
		got = kickstartMirrorRepos(profOS(os, "minimal"),
			"TencentOS-Server-4.4-20260625.4-x86_64-minimal.iso")
		if len(got) != 2 || !strings.Contains(got[0].url, "/4.4/") {
			t.Fatalf("%s repos = %v", os, got)
		}
	}
	// Minimal media but no version token → nil (can't key the tree).
	if got := kickstartMirrorRepos(profOS("rockylinux", "minimal"),
		"rocky-minimal.iso"); got != nil {
		t.Fatalf("versionless repos = %v", got)
	}
	// Unknown OS with minimal media → nil.
	if got := kickstartMirrorRepos(profOS("fedora", "minimal"),
		"fedora-minimal.iso"); got != nil {
		t.Fatalf("fedora repos = %v", got)
	}
}

func TestISOVersionMajor(t *testing.T) {
	cases := []struct{ in, ver, maj string }{
		{"Rocky-10.1-x86_64-minimal.iso", "10.1", "10"},
		{"AlmaLinux-10-x86_64-minimal.iso", "", "10"},
		{"TencentOS-Server-4.4-20260625.4-x86_64.iso", "4.4", "4"},
		{"no-version.iso", "", ""},
		{"v2.iso", "", "2"},
	}
	for _, c := range cases {
		if got := isoVersion(c.in); got != c.ver {
			t.Errorf("isoVersion(%q) = %q want %q", c.in, got, c.ver)
		}
		if got := isoMajor(c.in); got != c.maj {
			t.Errorf("isoMajor(%q) = %q want %q", c.in, got, c.maj)
		}
	}
}

func TestNetinstSourceURL(t *testing.T) {
	// springdale with version.
	if got := netinstSourceURL("springdale", "sl-9.6-x86_64.iso"); !strings.Contains(got, "/9.6/") {
		t.Fatalf("springdale = %q", got)
	}
	// springdale without version → "".
	if got := netinstSourceURL("springdale", "sl-x86_64.iso"); got != "" {
		t.Fatalf("springdale noversion = %q", got)
	}
	// openeuler: LTS-SP preferred, LTS fallback, none → "".
	if got := netinstSourceURL("openeuler", "openEuler-24.03-LTS-SP2.iso"); !strings.Contains(got, "openEuler-24.03-LTS-SP2") {
		t.Fatalf("openeuler sp = %q", got)
	}
	if got := netinstSourceURL("openeuler", "openEuler-22.03-LTS.iso"); !strings.Contains(got, "openEuler-22.03-LTS/") {
		t.Fatalf("openeuler lts = %q", got)
	}
	if got := netinstSourceURL("openeuler", "euler.iso"); got != "" {
		t.Fatalf("openeuler none = %q", got)
	}
	// Unknown OS → "".
	if got := netinstSourceURL("fedora", "Fedora-netinst.iso"); got != "" {
		t.Fatalf("fedora = %q", got)
	}
}

// The classifiers feed renderKickstartISO — a smoke assertion that
// the netinst branch actually emits the repo sources end-to-end.
// springdale's tree is a compose root (no repodata of its own), so
// the kickstart carries per-variant repo= lines, not url=.
func TestRenderKickstartNetinstURL(t *testing.T) {
	p := profOS("springdale", "")
	out := renderKickstartISO(p, "h4sh", nil, "sl-9.6-x86_64.iso")
	for _, want := range []string{
		"repo --name=baseos --baseurl=http://springdale.princeton.edu/data/springdale/9.6/x86_64/os/BaseOS/",
		"repo --name=appstream --baseurl=http://springdale.princeton.edu/data/springdale/9.6/x86_64/os/AppStream/",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("netinst repo missing %q:\n%s", want, out[:600])
		}
	}
}

// alma/rocky netinst boot media can't rely on anaconda's default
// mirror discovery — alma-8.10's boot ISO dies on the source spoke
// ("Error setting up software source"). Explicit BaseOS+AppStream
// repo lines keyed by major version give the payload a deterministic
// source, same shape as the springdale compose variants.
func TestRenderKickstartNetinstAlma(t *testing.T) {
	p := profOS("alma", "boot")
	out := renderKickstartISO(p, "h4sh", nil, "AlmaLinux-8.10-x86_64-boot.iso")
	for _, want := range []string{
		"repo --name=alma-baseos --baseurl=https://repo.almalinux.org/almalinux/8/BaseOS/x86_64/os/",
		"repo --name=alma-appstream --baseurl=https://repo.almalinux.org/almalinux/8/AppStream/x86_64/os/",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("alma netinst repo missing %q:\n%s", want, out[:600])
		}
	}
	// Full media still sources from cdrom — the netinst repo lines
	// must not leak into DVD installs.
	out = renderKickstartISO(profOS("alma", "dvd"), "h4sh", nil, "AlmaLinux-8.10-x86_64-dvd.iso")
	if !strings.Contains(out, "cdrom\n") {
		t.Fatalf("dvd install lost cdrom source:\n%s", out[:300])
	}
}

func TestRenderKickstartNetinstRocky(t *testing.T) {
	out := renderKickstartISO(profOS("rockylinux", "boot"), "h4sh", nil,
		"Rocky-9.6-x86_64-boot.iso")
	for _, want := range []string{
		"repo --name=rockylinux-baseos --baseurl=https://dl.rockylinux.org/pub/rocky/9/BaseOS/x86_64/os/",
		"repo --name=rockylinux-appstream --baseurl=https://dl.rockylinux.org/pub/rocky/9/AppStream/x86_64/os/",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("rocky netinst repo missing %q:\n%s", want, out[:600])
		}
	}
}
