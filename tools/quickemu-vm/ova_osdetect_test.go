package main

// ova_osdetect_test.go: QE-18 verification — OS detection from imported
// images. The OVA path reads the OVF OperatingSystemSection; quickvm
// archives carry their original conf so detection is moot there, and
// bare-disk detection is libguestfs territory (out of scope).

import "testing"

func TestOvaGuessOSTable(t *testing.T) {
	for _, tc := range []struct {
		name, xml, want string
	}{
		{"windows10", `<OperatingSystemSection ovf:id="Windows10_64"><Info>x</Info></OperatingSystemSection>`, "windows"},
		{"windows server", `<OperatingSystemSection ovf:id="Windows2022Server_64"><Info>x</Info></OperatingSystemSection>`, "windows"},
		{"macOS", `<OperatingSystemSection ovf:id="MacOS"><Info>x</Info></OperatingSystemSection>`, "macos"},
		{"darwin", `<OperatingSystemSection ovf:id="Darwin_64"><Info>x</Info></OperatingSystemSection>`, "macos"},
		{"ubuntu", `<OperatingSystemSection ovf:id="Ubuntu_64"><Info>x</Info></OperatingSystemSection>`, "linux"},
		{"debian", `<OperatingSystemSection ovf:id="Debian11_64"><Info>x</Info></OperatingSystemSection>`, "linux"},
		{"info fallback", `<OperatingSystemSection><Info>Microsoft Windows 11</Info></OperatingSystemSection>`, "windows"},
		{"empty tag defaults", `<OperatingSystemSection ovf:id="Other_64"><Info>x</Info></OperatingSystemSection>`, "linux"},
		{"no section", `<VirtualHardwareSection><Item>x</Item></VirtualHardwareSection>`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ovaGuessOS(tc.xml); got != tc.want {
				t.Fatalf("ovaGuessOS = %q, want %q", got, tc.want)
			}
		})
	}
}
