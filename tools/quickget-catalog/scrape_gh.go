// scrape_gh.go — GitHub releases API resolvers (scrape batch).
package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// ghResolvers maps OS name → GitHub releases resolver; the bodies are
// the original scrapeGH switch cases, verbatim.
var ghResolvers = map[string]osResolver{
	"athenaos": func(release, edition, arch string) (string, string, error) {
		return ghISOsha("Athena-OS/athena", `athenaos-live-x86_64\.iso`, `athenaos-live-x86_64\.iso\.sha256`)
	},
	"chimeraos": func(release, edition, arch string) (string, string, error) {
		return ghISOsha("ChimeraOS/install-media", `chimeraos-[^"]*x86_64\.iso`, `sha256sum\.txt`)
	},
	"crystal-linux": func(release, edition, arch string) (string, string, error) {
		return ghISO("crystal-linux/iso", `\.iso$`)
	},
	"dahliaos": func(release, edition, arch string) (string, string, error) {
		return ghISO("dahliaOS/releases", `\.(img|zip)$`)
	},
	"haos": func(release, edition, arch string) (string, string, error) {
		// arm64: HAOS ships the generic-aarch64 board image (qcow2)
		// instead of the x86 OVA appliance.
		if arch == "arm64" {
			return ghISO("home-assistant/operating-system", `haos_generic-aarch64-.*\.qcow2\.xz`)
		}
		return ghISO("home-assistant/operating-system", `haos_ova-.*\.ova`)
	},
	"harvester": func(release, edition, arch string) (string, string, error) {
		// ISOs are hosted on releases.rancher.com keyed by release tag;
		// an explicit release pins that tag (older ISOs are much
		// smaller — useful on capacity-constrained hosts).
		tag := release
		if tag == "" || tag == "latest" {
			var err error
			if tag, err = ghLatestTag("harvester/harvester"); err != nil {
				return "", "", err
			}
		}
		return fmt.Sprintf("https://releases.rancher.com/harvester/%s/harvester-%s-amd64.iso", tag, tag), harvesterSHA256[tag], nil
	},
	"hellosystem": func(release, edition, arch string) (string, string, error) {
		// hello-<ver>_<build>-FreeBSD-<ver>-amd64.iso + .iso.sha256 sidecar.
		return ghISOsha("helloSystem/ISO",
			`hello-[^"/]*-amd64\.iso$`, `hello-[^"/]*-amd64\.iso\.sha256$`)
	},
	"k3os": func(release, edition, arch string) (string, string, error) {
		return ghISO("rancher/k3os", `k3os-amd64\.iso`)
	},
	"kairos": func(release, edition, arch string) (string, string, error) {
		return ghISO("kairos-io/kairos", `kairos-.*`+SpellArch("debian", arch)+`.*\.iso`)
	},
	"taloslinux": func(release, edition, arch string) (string, string, error) {
		return ghISO("siderolabs/talos", `metal-`+SpellArch("debian", arch)+`\.iso`)
	},
	"toaruos": func(release, edition, arch string) (string, string, error) {
		return ghISO("klange/toaruos", `\.iso$`)
	},
	"zimaos": func(release, edition, arch string) (string, string, error) {
		return ghISO("IceWhaleTech/ZimaOS", `zimaos.*\.(img|iso)`)
	},
	"vyos": func(release, edition, arch string) (string, string, error) {
		// vyos-nightly-build only keeps recent rolling nightlies —
		// pinned tags rot within weeks, so "latest" walks the newest
		// release; an explicit tag still resolves its asset directly.
		if release != "" && release != "latest" {
			return fmt.Sprintf("https://github.com/vyos/vyos-nightly-build/releases/download/%s/vyos-%s-generic-amd64.iso",
				release, release), "", nil
		}
		return ghISO("vyos/vyos-nightly-build", `vyos-[0-9.]+-[0-9]+-rolling-generic-amd64\.iso`)
	},
	"instantos": func(release, edition, arch string) (string, string, error) {
		return ghISOsha("instantOS/instantOS", `instantos-[^"]*x86_64\.iso`, `instantos-[^"]*x86_64\.iso\.sha256`)
	},
	"minios": func(release, edition, arch string) (string, string, error) {
		ed := map[string]string{"standard": "standard", "toolbox": "toolbox", "ultra": "ultra"}[edition]
		if ed == "" {
			return "", "", fmt.Errorf("minios: unknown edition %q", edition)
		}
		return ghISOsha("minios-linux/minios-live", `minios-[^"]*-`+ed+`-amd64-[^"]*\.iso`, `minios-[^"]*-`+ed+`-amd64-[^"]*\.iso\.sha256`)
	},
	"rescuezilla": func(release, edition, arch string) (string, string, error) {
		return ghISOsha("rescuezilla/rescuezilla", `rescuezilla-[0-9.]+-64bit\.`+regexp.QuoteMeta(edition)+`\.iso`, `SHA256SUM`)
	},
	"rancheros": func(release, edition, arch string) (string, string, error) {
		return ghISO("rancher/os", `rancheros\.iso`)
	},
	"shredos": func(release, edition, arch string) (string, string, error) {
		return ghISO("PartialVolume/shredos.x86_64", `shredos-[0-9._]+_x86-64_v[0-9.]+_[0-9]+\.iso`)
	},

	// --- SourceForge (batch 3) ---
	"ventoy": func(release, edition, arch string) (string, string, error) {
		return ghISOsha("ventoy/Ventoy", `ventoy-[0-9.]+-livecd\.iso`, `sha256\.txt`)
	},
	"minikube": func(release, edition, arch string) (string, string, error) {
		return ghISOsha("kubernetes/minikube", `minikube-v[0-9.]+-amd64\.iso`, `minikube-v[0-9.]+-amd64\.iso\.sha256`)
	},
	"abora": func(release, edition, arch string) (string, string, error) {
		// abora-<ed>-<date>-x86_64-v<ver>.iso + SHA256SUMS-v<ver>.txt manifest.
		ed := edition
		if ed == "" {
			ed = "gnome"
		}
		ver := `[0-9.]+`
		if release != "latest" && release != "" {
			ver = regexp.QuoteMeta(strings.TrimPrefix(release, "v"))
		}
		return ghISOsums("AnimatedGTVR/Abora-OS",
			`abora-`+ed+`-[0-9.]+-x86_64-v`+ver+`\.iso`, `SHA256SUMS-[^/"]*\.txt`)
	},
	"asterinas": func(release, edition, arch string) (string, string, error) {
		// asterinas-nixos-<ver>-x86_64.iso (Rust framekernel; Linux ABI).
		return ghISO("asterinas/asterinas", `asterinas-nixos-[0-9.]+-x86_64\.iso`)
	},
	"vinix": func(release, edition, arch string) (string, string, error) {
		// vlang/vinix: vinix-{amd64,arm64}.iso + SHA256SUMS manifest.
		a := SpellArch("debian", arch)
		return ghISOsums("vlang/vinix", `vinix-`+a+`\.iso`, `/SHA256SUMS$`)
	},
	"cervus": func(release, edition, arch string) (string, string, error) {
		// CervusOS-v<ver>.iso — self-hosted x86_64 OS written from scratch.
		return ghISO("VeoQeoOrg/Cervus", `CervusOS-[^"/]*\.iso`)
	},
	"rou2exos": func(release, edition, arch string) (string, string, error) {
		// Hobby protected-mode OS; r2.iso is the bootable asset.
		return ghISO("krustowski/rou2exOS", `/r2\.iso$`)
	},
	"lateralus": func(release, edition, arch string) (string, string, error) {
		// lateralus-os.iso research OS (only the v3.2.0 release ships it).
		return ghISO("bad-antics/lateralus-lang", `lateralus-os\.iso`)
	},
	"moros": func(release, edition, arch string) (string, string, error) {
		// moros-v<ver>.bin raw disk image (rust hobby OS).
		ver := `[0-9.]+`
		if release != "latest" && release != "" {
			ver = regexp.QuoteMeta(strings.TrimPrefix(release, "v"))
		}
		return ghISO("vinc/moros", `moros-v`+ver+`\.bin`)
	},
	"ponyos": func(release, edition, arch string) (string, string, error) {
		// Asset name varies per tag: image.iso (v9/v7), ponyos.iso
		// (v8/v5/v4), ponyos-base.iso + ponyos-grub.iso (v6 — base is
		// the system image; the grub demo must not win).
		re := `download/v[0-9.]+/(image|ponyos|ponyos-base)\.iso`
		if release != "latest" && release != "" {
			re = `download/v` + regexp.QuoteMeta(release) + `/(image|ponyos|ponyos-base)\.iso`
		}
		return ghISO("klange/ponyos", re)
	},
	"harvey": func(release, edition, arch string) (string, string, error) {
		// harvey-cdrom.iso.bz2 under the "latest" tag (Plan 9 fork).
		return ghISO("Harvey-OS/harvey", `harvey-cdrom\.iso\.bz2`)
	},
	"sailfish-x86": func(release, edition, arch string) (string, string, error) {
		// sailfish-x86/rootfs: community Sailfish OS port for x86_64
		// tablets/PCs. Assets are bootable disk images
		// (sailfish-x86_amd64-<ver>.sfos<sfos>.img.bz2, GRUB).
		// The asset name embeds the SFOS version, not the tag, so the
		// release must be matched on tag_name — ghISO can't pin it.
		body, err := fetchString("https://api.github.com/repos/sailfish-x86/rootfs/releases?per_page=20")
		if err != nil {
			return "", "", err
		}
		var rels []struct {
			Tag        string `json:"tag_name"`
			Prerelease bool   `json:"prerelease"`
			Assets     []struct {
				Name string `json:"name"`
				URL  string `json:"browser_download_url"`
			} `json:"assets"`
		}
		if err := json.Unmarshal([]byte(body), &rels); err != nil {
			return "", "", err
		}
		want := release
		if want == "" || want == "latest" {
			for _, r := range rels {
				if !r.Prerelease {
					want = r.Tag
					break
				}
			}
		}
		for _, r := range rels {
			if r.Tag != want {
				continue
			}
			for _, a := range r.Assets {
				if strings.HasSuffix(a.Name, ".img.bz2") {
					return a.URL, "", nil
				}
			}
		}
		return "", "", fmt.Errorf("sailfish-x86: no .img.bz2 asset in release %q", want)
	},
}

// harvesterSHA256 pins verified ISO digests: releases.rancher.com
// publishes no checksum sidecars, so known releases carry the sha256
// here and unknown tags fall back to transport-only trust.
var harvesterSHA256 = map[string]string{
	"v1.9.0": "33fa99d6563d2d1310c63141cc9ed15f03a37d7b11a9b92da68ff1c2bcacf216",
}

func scrapeGH(osName, release, edition, arch string) (string, string, error) {
	if fn := ghResolvers[osName]; fn != nil {
		return fn(release, edition, arch)
	}
	return "", "", errScrapeSkip
}
