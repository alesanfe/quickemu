// macos_payload.go: full-installer payload fetch. Apple's recovery
// image carries InstallAssistant + startosinstall but an EMPTY
// SharedSupport — the actual install payload lives in the
// full-installer product published through Apple's sucatalog
// (swscan). Resolving the product per release and downloading the
// InstallESD* pieces into the VM dir keeps the provider
// self-sufficient: quickprovision's watcher stages them into
// "macOS Install Data" over the slirp seed server instead of
// needing a pre-assembled installer image.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// macosSucatalog: the merged sucatalog that indexes the full
// installer for each release. Apple merges eras — the
// 10.13 catalog carries lion→high-sierra installers, and each
// newer release prepends its index while keeping the tail.
var macosSucatalog = map[string]string{
	"lion":         "index-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"mountainlion": "index-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"mavericks":    "index-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"yosemite":     "index-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"elcapitan":    "index-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"sierra":       "index-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"high-sierra":  "index-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"mojave":       "index-10.14-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"catalina":     "index-10.15-10.14-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"big-sur":      "index-10.16-10.15-10.14-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"monterey":     "index-12-10.16-10.15-10.14-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"ventura":      "index-13-12-10.16-10.15-10.14-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"sonoma":       "index-14-13-12-10.16-10.15-10.14-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"sequoia":      "index-15-14-13-12-10.16-10.15-10.14-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
	"tahoe":        "index-26-15-14-13-12-10.16-10.15-10.14-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog",
}

const swscanBase = "https://swscan.apple.com/content/catalogs/others/"

// macosIAToken: the SharedSupport package identifier suffix modern
// installers carry in ExtendedMetaInfo
// ("com.apple.pkg.InstallAssistant.macOSVentura") — how the release
// is picked without a metadata fetch. Releases before Big Sur ship
// InstallESD* pieces instead and resolve by metadata title.
var macosIAToken = map[string]string{
	"big-sur":  "macosbigsur",
	"monterey": "macosmonterey",
	"ventura":  "macosventura",
	"sonoma":   "macossonoma",
	"sequoia":  "macossequoia",
	"tahoe":    "macostahoe",
}

// macosDisplayName: the title Apple's ServerMetadataURL advertises
// for each release's installer product — the deterministic key that
// picks one product out of the catalog's beta/point-release noise.
var macosDisplayName = map[string]string{
	"lion":         "Mac OS X Lion",
	"mountainlion": "OS X Mountain Lion",
	"mavericks":    "OS X Mavericks",
	"yosemite":     "OS X Yosemite",
	"elcapitan":    "OS X El Capitan",
	"sierra":       "macOS Sierra",
	"high-sierra":  "macOS High Sierra",
	"mojave":       "macOS Mojave",
	"catalina":     "macOS Catalina",
	"big-sur":      "macOS Big Sur",
	"monterey":     "macOS Monterey",
	"ventura":      "macOS Ventura",
	"sonoma":       "macOS Sonoma",
	"sequoia":      "macOS Sequoia",
	"tahoe":        "macOS Tahoe",
}

// ---------- minimal plist decoder ----------
// The sucatalog is an XML plist of ~20 MB; decoding the whole tree
// is fine memory-wise and far more robust than regex-scanning
// nested dicts.

func plistDecode(data []byte) (any, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	for {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		se, ok := t.(xml.StartElement)
		if !ok || se.Name.Local == "plist" {
			continue
		}
		return plistValue(d, se)
	}
}

func plistValue(d *xml.Decoder, se xml.StartElement) (any, error) {
	switch se.Name.Local {
	case "dict":
		m := map[string]any{}
		for {
			t, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch e := t.(type) {
			case xml.EndElement:
				return m, nil
			case xml.StartElement:
				if e.Name.Local != "key" {
					return nil, fmt.Errorf("plist dict: unexpected <%s>", e.Name.Local)
				}
				var k string
				if err := d.DecodeElement(&k, &e); err != nil {
					return nil, err
				}
				v, err := plistNext(d)
				if err != nil {
					return nil, err
				}
				m[k] = v
			}
		}
	case "array":
		var a []any
		for {
			t, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch e := t.(type) {
			case xml.EndElement:
				return a, nil
			case xml.StartElement:
				v, err := plistValue(d, e)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
		}
	case "true", "false":
		if err := d.Skip(); err != nil {
			return nil, err
		}
		return se.Name.Local == "true", nil
	default:
		var s string
		if err := d.DecodeElement(&s, &se); err != nil {
			return nil, err
		}
		return s, nil
	}
}

func plistNext(d *xml.Decoder) (any, error) {
	for {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := t.(xml.StartElement); ok {
			return plistValue(d, se)
		}
	}
}

// plistStrings flattens every string in a decoded plist — used to
// match a release's display name against a product's metadata.
func plistStrings(v any, out []string) []string {
	switch x := v.(type) {
	case string:
		return append(out, x)
	case map[string]any:
		for _, e := range x {
			out = plistStrings(e, out)
		}
	case []any:
		for _, e := range x {
			out = plistStrings(e, out)
		}
	}
	return out
}

// ---------- sucatalog ----------

type sucProduct struct {
	id       string
	packages []string
	metaURL  string
	postDate string
	sharedID string // ExtendedMetaInfo SharedSupport pkg identifier
}

func sucProducts(cat any) []sucProduct {
	root, ok := cat.(map[string]any)
	if !ok {
		return nil
	}
	prods, ok := root["Products"].(map[string]any)
	if !ok {
		return nil
	}
	var out []sucProduct
	for id, pv := range prods {
		pd, ok := pv.(map[string]any)
		if !ok {
			continue
		}
		p := sucProduct{id: id}
		if pkgs, ok := pd["Packages"].([]any); ok {
			for _, e := range pkgs {
				if ed, ok := e.(map[string]any); ok {
					if u, ok := ed["URL"].(string); ok && u != "" {
						p.packages = append(p.packages, u)
					}
				}
			}
		}
		if s, ok := pd["ServerMetadataURL"].(string); ok {
			p.metaURL = s
		}
		if s, ok := pd["PostDate"].(string); ok {
			p.postDate = s
		}
		if em, ok := pd["ExtendedMetaInfo"].(map[string]any); ok {
			if ids, ok := em["InstallAssistantPackageIdentifiers"].(map[string]any); ok {
				if s, ok := ids["SharedSupport"].(string); ok {
					p.sharedID = s
				}
			}
		}
		if len(p.packages) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// hasBase reports whether pkgURLs carries a file whose basename is
// base (InstallInfo.plist, InstallESD.dmg, ...).
func hasBase(pkgURLs []string, base string) bool {
	for _, u := range pkgURLs {
		if filepath.Base(u) == base {
			return true
		}
	}
	return false
}

func hasPrefixBase(pkgURLs []string, prefix string) bool {
	for _, u := range pkgURLs {
		if strings.HasPrefix(filepath.Base(u), prefix) {
			return true
		}
	}
	return false
}

// httpGetBytes fetches a URL with the download client — the sucatalog
// and metadata files are small but share the no-blanket-deadline
// contract of big downloads. Package var so tests can stub the wire.
var httpGetBytes = func(url string) ([]byte, error) {
	resp, err := httpDL.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d for %s", resp.StatusCode, url)
	}
	return io.ReadAll(resp.Body)
}

// sucatalogFetch pulls the merged catalog and decodes it — Apple's
// merged files ship plain XML for the older indexes and gzip for the
// newer ones; the magic bytes decide, not the extension.
func sucatalogFetch(name string) (any, error) {
	body, err := httpGetBytes(swscanBase + name)
	if err != nil {
		return nil, err
	}
	if len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
		r, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		if body, err = io.ReadAll(r); err != nil {
			return nil, err
		}
	}
	return plistDecode(body)
}

// normTitle collapses all whitespace (incl. Apple's non-breaking
// spaces in "macOS High Sierra") so title matching never depends on
// which space char the metadata picked.
func normTitle(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// productTitle fetches ServerMetadataURL and returns the installer
// title — the deterministic identity of the product.
func productTitle(metaURL string) string {
	body, err := httpGetBytes(metaURL)
	if err != nil {
		return ""
	}
	pl, err := plistDecode(body)
	if err != nil {
		return ""
	}
	for _, s := range plistStrings(pl, nil) {
		if ns := normTitle(strings.ToLower(s)); strings.Contains(ns, "macos") ||
			strings.Contains(ns, "os x") || strings.HasPrefix(ns, "install ") {
			return ns
		}
	}
	return ""
}

// pickInstallerProduct scans the catalog for the release's
// full-installer product. Two payload eras resolve differently:
//   - InstallESD era (≤ catalina): product carries InstallInfo.plist
//   - InstallESD* pieces; identity comes from ServerMetadataURL's
//     advertised title. Beta titles only win when no final matches
//     (041-90855 beta vs 041-91758 final for high-sierra).
//   - InstallAssistant era (big-sur+): product carries
//     InstallAssistant.pkg; ExtendedMetaInfo's SharedSupport
//     identifier names the release ("...InstallAssistant.macOSVentura").
//
// Among equal candidates the newest PostDate wins.
func pickInstallerProduct(cat any, release string) *sucProduct {
	want := normTitle(strings.ToLower(macosDisplayName[release]))
	token := macosIAToken[release]
	var best, bestBeta *sucProduct
	for _, p := range sucProducts(cat) {
		p := p
		if hasBase(p.packages, "InstallAssistant.pkg") {
			// InstallAssistant era — ExtendedMetaInfo names the
			// release directly; no title fetch needed.
			if token == "" ||
				!strings.Contains(normTitle(strings.ToLower(p.sharedID)), token) {
				continue
			}
			if best == nil || p.postDate > best.postDate {
				best = &p
			}
			continue
		}
		if want == "" || !hasBase(p.packages, "InstallInfo.plist") ||
			!hasPrefixBase(p.packages, "InstallESD") || p.metaURL == "" {
			continue
		}
		title := productTitle(p.metaURL)
		if !strings.Contains(title, want) {
			continue
		}
		if strings.Contains(title, "beta") {
			if bestBeta == nil || p.postDate > bestBeta.postDate {
				bestBeta = &p
			}
			continue
		}
		if best == nil || p.postDate > best.postDate {
			best = &p
		}
	}
	if best != nil {
		return best
	}
	return bestBeta
}

// payloadNeeds reports whether the VM dir already holds the payload
// pieces — either InstallESDDmg.pkg (pkg era) or InstallESD.dmg
// (dmg era). InstallInfo.plist alone doesn't count: the installer
// rejects a hollow payload.
func payloadNeeds(dir string) bool {
	for _, f := range []string{"InstallESDDmg.pkg", "InstallESD.dmg",
		"InstallAssistant.pkg"} {
		if st, err := os.Stat(filepath.Join(dir, f)); err == nil && st.Size() > 1<<30 {
			return false
		}
	}
	return true
}

// payloadSeedDir mirrors quickget's QE_FETCH_SEED contract, scoped
// per release so same-named pieces from different macOS versions
// never collide in the stash.
func payloadSeedDir(release string) string {
	d := os.Getenv("QE_FETCH_SEED")
	if d == "" {
		return ""
	}
	return filepath.Join(d, "macos-payload-"+release)
}

// payloadSeedStage hardlinks a stashed piece; returns false when the
// seed lacks it (the caller falls through to the network).
func payloadSeedStage(seedDir, base, dest string) bool {
	if seedDir == "" {
		return false
	}
	src := filepath.Join(seedDir, base)
	if st, err := os.Stat(src); err != nil || st.Size() == 0 {
		return false
	}
	if err := os.Link(src, dest); err == nil {
		return true
	}
	return seedCopy(src, dest)
}

// macDownload streams one package URL to dest via .part+rename so a
// torn download never masquerades as a complete payload.
func macDownload(url, dest string) error {
	part := dest + ".part"
	f, err := os.Create(part)
	if err != nil {
		return err
	}
	resp, err := httpDL.Get(url)
	if err != nil {
		f.Close()
		os.Remove(part)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		f.Close()
		os.Remove(part)
		return fmt.Errorf("HTTP %d for %s", resp.StatusCode, url)
	}
	_, err = io.Copy(f, resp.Body)
	cerr := f.Close()
	if err != nil {
		os.Remove(part)
		return err
	}
	if cerr != nil {
		os.Remove(part)
		return cerr
	}
	return os.Rename(part, dest)
}

// macosFetchInstallPayload resolves and downloads the release's
// full-installer pieces into dir: InstallESD* (pkg or dmg + its
// chunklist) and InstallInfo.plist — the files phase 2 of the
// install resolves out of "macOS Install Data". Existing files are
// kept (partial re-runs resume); the QE_FETCH_SEED stash short-cuts
// the network per piece.
func macosFetchInstallPayload(release, dir string) int {
	catName, ok := macosSucatalog[release]
	if !ok {
		fmt.Printf("ERROR! No sucatalog for macOS %s payload\n", release)
		return 1
	}
	if !payloadNeeds(dir) {
		fmt.Println(" - installer payload already present")
		return 0
	}
	seedDir := payloadSeedDir(release)
	staged := false
	for _, f := range []string{"InstallESDDmg.pkg", "InstallESD.dmg",
		"InstallAssistant.pkg"} {
		if payloadSeedStage(seedDir, f, filepath.Join(dir, f)) {
			fmt.Printf(" - %s staged from QE_FETCH_SEED\n", f)
			staged = true
		}
	}
	if staged {
		// Small pieces ride along when the big file was seeded.
		for _, f := range []string{"InstallESDDmg.chunklist",
			"InstallESD.chunklist", "InstallInfo.plist"} {
			payloadSeedStage(seedDir, f, filepath.Join(dir, f))
		}
		return 0
	}
	// Delisted releases skip the catalog round-trip entirely —
	// probe-verified dead in every index, their installers ride the
	// direct-download rescue instead.
	if _, legacy := macosLegacyDirect[release]; legacy {
		return macosLegacyPayload(release, dir)
	}
	fmt.Printf("Resolving %s installer product in sucatalog\n", release)
	cat, err := sucatalogFetch(catName)
	if err != nil {
		fmt.Println("ERROR! sucatalog fetch failed:", err)
		return 1
	}
	prod := pickInstallerProduct(cat, release)
	if prod == nil {
		fmt.Printf("ERROR! no %s installer product in sucatalog\n", release)
		return 1
	}
	fmt.Printf(" - product %s (%s)\n", prod.id, prod.postDate)
	for _, u := range prod.packages {
		base := filepath.Base(u)
		if !(strings.HasPrefix(base, "InstallESD") ||
			base == "InstallInfo.plist" ||
			base == "InstallAssistant.pkg") {
			continue
		}
		dest := filepath.Join(dir, base)
		if st, err := os.Stat(dest); err == nil && st.Size() > 0 {
			continue
		}
		fmt.Printf("Downloading %s\n", base)
		fmt.Println(" - URL: " + u)
		if err := macDownload(u, dest); err != nil {
			fmt.Println("ERROR! "+base+":", err)
			return 1
		}
	}
	fmt.Println(" - installer payload is ready.")
	return 0
}
