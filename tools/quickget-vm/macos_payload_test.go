package main

import (
	"os"
	"testing"
)

// fixtureCatalog is a minimal sucatalog covering both payload eras:
// one InstallESD product set and one InstallAssistant.pkg product.
const fixtureCatalog = `<?xml version="1.0"?><plist version="1.0"><dict>
<key>Products</key><dict>
<key>041-91758</key><dict>
  <key>ServerMetadataURL</key><string>http://x/hs.smd</string>
  <key>PostDate</key><string>2019-10-19T18:19:55Z</string>
  <key>Packages</key><array>
    <dict><key>URL</key><string>http://x/InstallESDDmg.pkg</string></dict>
    <dict><key>URL</key><string>http://x/InstallESDDmg.chunklist</string></dict>
    <dict><key>URL</key><string>http://x/InstallInfo.plist</string></dict>
    <dict><key>URL</key><string>http://x/BaseSystem.dmg</string></dict>
  </array>
</dict>
<key>041-90855</key><dict>
  <key>ServerMetadataURL</key><string>http://x/hs-beta.smd</string>
  <key>PostDate</key><string>2019-10-23T14:41:18Z</string>
  <key>Packages</key><array>
    <dict><key>URL</key><string>http://x/InstallESDDmg.pkg</string></dict>
    <dict><key>URL</key><string>http://x/InstallInfo.plist</string></dict>
  </array>
</dict>
<key>093-22004</key><dict>
  <key>PostDate</key><string>2025-08-27T17:09:43Z</string>
  <key>ExtendedMetaInfo</key><dict>
    <key>InstallAssistantPackageIdentifiers</key><dict>
      <key>SharedSupport</key><string>com.apple.pkg.InstallAssistant.macOSVentura</string>
    </dict>
  </dict>
  <key>Packages</key><array>
    <dict><key>URL</key><string>http://x/InstallAssistant.pkg</string></dict>
    <dict><key>URL</key><string>http://x/InstallInfo.plist</string></dict>
  </array>
</dict>
<key>000-00001</key><dict>
  <key>PostDate</key><string>2020-01-01T00:00:00Z</string>
  <key>Packages</key><array>
    <dict><key>URL</key><string>http://x/UpdateBrain.zip</string></dict>
  </array>
</dict>
</dict>
</dict></plist>`

func TestPlistDecodeCatalog(t *testing.T) {
	cat, err := plistDecode([]byte(fixtureCatalog))
	if err != nil {
		t.Fatal(err)
	}
	prods := sucProducts(cat)
	if len(prods) != 4 {
		t.Fatalf("got %d products, want 4", len(prods))
	}
	byID := map[string]sucProduct{}
	for _, p := range prods {
		byID[p.id] = p
	}
	if len(byID["041-91758"].packages) != 4 {
		t.Errorf("041-91758: %d packages", len(byID["041-91758"].packages))
	}
	if byID["093-22004"].sharedID != "com.apple.pkg.InstallAssistant.macOSVentura" {
		t.Errorf("093-22004 sharedID=%q", byID["093-22004"].sharedID)
	}
}

// fixtureMeta stubs ServerMetadataURL responses: each product's
// advertised title, including Apple's non-breaking-space quirk on
// 041-91758 and a beta sibling that must not win.
func fixtureMeta(t *testing.T) {
	t.Helper()
	old := httpGetBytes
	t.Cleanup(func() { httpGetBytes = old })
	httpGetBytes = func(url string) ([]byte, error) {
		var title string
		switch url {
		case "http://x/hs.smd":
			title = "macOS High Sierra"
		case "http://x/hs-beta.smd":
			title = "Install macOS High Sierra Beta"
		default:
			return nil, os.ErrNotExist
		}
		return []byte(`<?xml version="1.0"?><plist version="1.0"><dict>` +
			`<key>title</key><string>` + title + `</string>` +
			`</dict></plist>`), nil
	}
}

func TestPickInstallerProductEsdEra(t *testing.T) {
	fixtureMeta(t)
	cat, err := plistDecode([]byte(fixtureCatalog))
	if err != nil {
		t.Fatal(err)
	}
	p := pickInstallerProduct(cat, "high-sierra")
	if p == nil || p.id != "041-91758" {
		t.Fatalf("high-sierra → %v, want 041-91758 (final, nbsp title)", p)
	}
}

func TestPickInstallerProductIAEra(t *testing.T) {
	cat, err := plistDecode([]byte(fixtureCatalog))
	if err != nil {
		t.Fatal(err)
	}
	p := pickInstallerProduct(cat, "ventura")
	if p == nil || p.id != "093-22004" {
		t.Fatalf("ventura → %v, want 093-22004", p)
	}
	// InstallESD-era releases must not match an InstallAssistant
	// product, and vice versa.
	if p := pickInstallerProduct(cat, "sonoma"); p != nil {
		t.Errorf("sonoma wrongly resolved InstallESD-era %s", p.id)
	}
}

func TestNormTitle(t *testing.T) {
	// Apple's metadata ships non-breaking spaces in titles
	// ("macOS High Sierra"); matching must survive them.
	if got := normTitle("macOS High Sierra"); got != "macOS High Sierra" {
		t.Errorf("normTitle nbsp: %q", got)
	}
	if got := normTitle("  macOS   Tahoe\n"); got != "macOS Tahoe" {
		t.Errorf("normTitle collapse: %q", got)
	}
}

func TestPayloadNeeds(t *testing.T) {
	dir := t.TempDir()
	if !payloadNeeds(dir) {
		t.Error("empty dir should need payload")
	}
	// A stub file under the 1G floor doesn't count as payload.
	writeSized(t, dir+"/InstallESDDmg.pkg", 1<<20)
	if !payloadNeeds(dir) {
		t.Error("stub pkg should still need payload")
	}
	writeSized(t, dir+"/InstallAssistant.pkg", 2<<30-1)
	if payloadNeeds(dir) {
		t.Error("real InstallAssistant.pkg should satisfy payload")
	}
}

func writeSized(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.WriteFile(path, []byte{1}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

func TestSucatalogURLCoverage(t *testing.T) {
	for _, rel := range []string{
		"lion", "mountainlion", "mavericks", "yosemite", "elcapitan",
		"sierra", "high-sierra", "mojave", "catalina", "big-sur",
		"monterey", "ventura", "sonoma", "sequoia", "tahoe",
	} {
		if macosSucatalog[rel] == "" {
			t.Errorf("no sucatalog for %s", rel)
		}
	}
	// InstallAssistant-era releases need the identifier token; older
	// ones need the display name.
	for _, rel := range []string{"big-sur", "monterey", "ventura",
		"sonoma", "sequoia", "tahoe"} {
		if macosIAToken[rel] == "" {
			t.Errorf("no IA token for %s", rel)
		}
	}
	for _, rel := range []string{"high-sierra", "mojave", "catalina"} {
		if macosDisplayName[rel] == "" {
			t.Errorf("no display name for %s", rel)
		}
	}
}
