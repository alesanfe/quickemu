package main

import (
	"encoding/binary"
	"testing"
)

// mbrHead builds a 1MiB image head holding the given MBR rows.
func mbrHead(rows [][3]uint32) []byte {
	h := make([]byte, 1<<20)
	for i, r := range rows {
		e := h[0x1BE+i*16:]
		e[4] = byte(r[0])
		binary.LittleEndian.PutUint32(e[8:12], r[1])
		binary.LittleEndian.PutUint32(e[12:16], r[2])
	}
	h[510], h[511] = 0x55, 0xAA
	return h
}

func TestParsePartsMBR(t *testing.T) {
	// Alpine-on-aarch64's real layout: ext4 /boot, swap, root — no ESP.
	parts := parseParts(mbrHead([][3]uint32{
		{0x83, 2048, 614400},
		{0x82, 616448, 1048576},
		{0x83, 1665024, 15050752},
	}))
	if len(parts) != 3 {
		t.Fatalf("want 3 parts, got %d", len(parts))
	}
	if parts[0].lba != 2048 || parts[0].sectors != 614400 {
		t.Fatalf("part0 lba/sectors = %d/%d", parts[0].lba, parts[0].sectors)
	}
	for i, p := range parts {
		if p.esp {
			t.Fatalf("part %d wrongly flagged ESP", i)
		}
	}
}

func TestParsePartsMBRESP(t *testing.T) {
	parts := parseParts(mbrHead([][3]uint32{
		{0xEF, 2048, 1048576}, // EFI system partition
		{0x83, 1050624, 15728640},
	}))
	if len(parts) != 2 || !parts[0].esp {
		t.Fatalf("ESP not detected: %+v", parts)
	}
}

func TestParsePartsGPT(t *testing.T) {
	h := make([]byte, 1<<20)
	// protective MBR
	h[0x1BE+4] = 0xEE
	binary.LittleEndian.PutUint32(h[0x1BE+8:0x1BE+12], 1)
	binary.LittleEndian.PutUint32(h[0x1BE+12:0x1BE+16], 131071)
	h[510], h[511] = 0x55, 0xAA
	// GPT header at LBA1
	copy(h[512:], "EFI PART")
	binary.LittleEndian.PutUint64(h[512+72:], 2) // entries at LBA2
	binary.LittleEndian.PutUint32(h[512+80:], 2) // 2 entries
	binary.LittleEndian.PutUint32(h[512+84:], 128)
	// entry 0: ESP
	e := h[1024:]
	copy(e, gptESP[:])
	binary.LittleEndian.PutUint64(e[32:], 2048)
	binary.LittleEndian.PutUint64(e[40:], 206847)
	// entry 1: linux root
	e = h[1024+128:]
	copy(e, []byte{0xaf, 0x3d, 0xc6, 0x0f, 0x83, 0x84, 0x72, 0x47,
		0x8e, 0x79, 0x3d, 0x69, 0xd8, 0x47, 0x7d, 0xe4})
	binary.LittleEndian.PutUint64(e[32:], 206848)
	binary.LittleEndian.PutUint64(e[40:], 1310719)

	parts := parseParts(h)
	if len(parts) != 2 {
		t.Fatalf("want 2 GPT parts, got %d", len(parts))
	}
	if !parts[0].esp || parts[1].esp {
		t.Fatalf("ESP flag wrong: %+v", parts)
	}
	if parts[1].sectors != 1310719-206848+1 {
		t.Fatalf("part1 sectors = %d", parts[1].sectors)
	}
}

func TestParsePartsGarbage(t *testing.T) {
	if p := parseParts(make([]byte, 1<<20)); p != nil {
		t.Fatalf("zero head parsed as %d parts", len(p))
	}
	if p := parseParts([]byte{0x55}); p != nil {
		t.Fatalf("short head parsed")
	}
}

func TestLoaderArgs(t *testing.T) {
	ext := "menu title Alpine\nlabel virt\n  kernel /vmlinuz-virt\n" +
		"  append root=UUID=abc modules=sd-mod,ext4 quiet rootfstype=ext4\n"
	if got := loaderArgs(ext); got != "root=UUID=abc modules=sd-mod,ext4 quiet rootfstype=ext4" {
		t.Fatalf("extlinux args = %q", got)
	}
	grub := "menuentry 'Debian' {\n" +
		"  linux /vmlinuz root=/dev/vda2 ro quiet\n" +
		"  initrd /initrd.img\n}\n"
	if got := loaderArgs(grub); got != "root=/dev/vda2 ro quiet" {
		t.Fatalf("grub args = %q", got)
	}
	if got := loaderArgs("nothing here"); got != "" {
		t.Fatalf("junk cfg gave args %q", got)
	}
}

func TestInstalledBootArgs(t *testing.T) {
	got := installedBootArgs(
		"root=UUID=x modules=ext4 quiet splash rootfstype=ext4", "ttyAMA0")
	if got != "root=UUID=x modules=ext4 rootfstype=ext4 console=ttyAMA0" {
		t.Fatalf("args = %q", got)
	}
	// existing console survives
	got = installedBootArgs("root=/dev/vda1 console=tty0", "ttyAMA0")
	if got != "root=/dev/vda1 console=tty0" {
		t.Fatalf("args = %q", got)
	}
	// injection chars dropped via sanitizeBootArgs
	got = installedBootArgs(`root=/dev/vda1 evil"quoted $(x)`, "ttyAMA0")
	if got != "root=/dev/vda1 console=ttyAMA0" {
		t.Fatalf("hostile args = %q", got)
	}
}

func TestConsoleDevFor(t *testing.T) {
	if got := consoleDevFor("aarch64"); got != "ttyAMA0" {
		t.Fatalf("aarch64 console = %q", got)
	}
	if got := consoleDevFor("amd64"); got != "ttyS0" {
		t.Fatalf("amd64 console = %q", got)
	}
}
