package main

// usb_test.go: QE-13/14/15 enumeration — sysfs parsing, sort order,
// interface-node exclusion, unavailable-host failure.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeUSBTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mk := func(node, bus, dev, vid, pid, product, mfr string) {
		d := filepath.Join(root, node)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		for kv, v := range map[string]string{
			"busnum": bus, "devnum": dev, "idVendor": vid, "idProduct": pid,
			"product": product, "manufacturer": mfr,
		} {
			if v == "" {
				continue
			}
			if err := os.WriteFile(filepath.Join(d, kv), []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Two devices out of order — the sort must fix it — plus an
	// interface node (no idVendor) that must not appear.
	mk("2-1", "2", "4", "046d", "082d", "HD Pro Webcam C920", "Logitech")
	mk("1-2", "1", "3", "0781", "5567", "Cruzer Blade", "SanDisk")
	if err := os.MkdirAll(filepath.Join(root, "1-2:1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := usbSysfsRoot
	usbSysfsRoot = root
	t.Cleanup(func() { usbSysfsRoot = old })
	return root
}

func TestUSBDevicesParsesSysfs(t *testing.T) {
	fakeUSBTree(t)
	devs, err := usbDevices()
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 2 {
		t.Fatalf("devices = %d, want 2 (interface nodes must be excluded)", len(devs))
	}
	if devs[0].ID != "0781:5567" || devs[1].ID != "046d:082d" {
		t.Fatalf("sort order wrong: %v, %v", devs[0].ID, devs[1].ID)
	}
	d := devs[0]
	if d.Product != "Cruzer Blade" || d.Manufacturer != "SanDisk" || d.Bus != "1" || d.Dev != "3" {
		t.Fatalf("row = %+v", d)
	}
}

func TestUSBDevicesEmptyRootFails(t *testing.T) {
	old := usbSysfsRoot
	usbSysfsRoot = t.TempDir()
	t.Cleanup(func() { usbSysfsRoot = old })
	if _, err := usbDevices(); err == nil {
		t.Fatal("empty sysfs root must error — the host is not Linux or USB is inaccessible")
	}
}

func captureOut(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	rc := fn()
	w.Close()
	os.Stdout = old
	return <-done, rc
}

func TestUSBListHumanOutput(t *testing.T) {
	fakeUSBTree(t)
	oldJSON := outputJSON
	outputJSON = false
	t.Cleanup(func() { outputJSON = oldJSON })
	out, rc := captureOut(t, usbList)
	if rc != 0 {
		t.Fatalf("rc = %d", rc)
	}
	if !strings.Contains(out, "0781:5567") || !strings.Contains(out, "SanDisk Cruzer Blade") {
		t.Fatalf("human output missing rows: %q", out)
	}
	if !strings.Contains(out, "usb_devices=(...)") {
		t.Fatalf("human output must teach the conf spelling: %q", out)
	}
}

func TestUSBListJSONEnvelope(t *testing.T) {
	fakeUSBTree(t)
	oldJSON, oldCmd := outputJSON, opCmd
	outputJSON, opCmd = true, "vm.usb.list"
	t.Cleanup(func() { outputJSON, opCmd = oldJSON, oldCmd })
	out, rc := captureOut(t, usbList)
	if rc != 0 {
		t.Fatalf("rc = %d", rc)
	}
	var env struct {
		Command string `json:"command"`
		Success bool   `json:"success"`
		Data    struct {
			Count   int `json:"count"`
			Devices []struct {
				ID      string `json:"id"`
				Product string `json:"product"`
			} `json:"devices"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
		t.Fatalf("not an envelope: %v\n%s", err, out)
	}
	if env.Command != "vm.usb.list" || !env.Success || env.Data.Count != 2 ||
		env.Data.Devices[0].ID != "0781:5567" {
		t.Fatalf("envelope = %+v", env)
	}
}

func TestUSBListUnavailableEmitsStableCode(t *testing.T) {
	old := usbSysfsRoot
	usbSysfsRoot = t.TempDir()
	t.Cleanup(func() { usbSysfsRoot = old })
	oldJSON, oldCmd := outputJSON, opCmd
	outputJSON, opCmd = true, "vm.usb.list"
	t.Cleanup(func() { outputJSON, opCmd = oldJSON, oldCmd })
	out, rc := captureOut(t, usbList)
	if rc != 1 {
		t.Fatalf("rc = %d, want 1", rc)
	}
	if !strings.Contains(out, "USB_ENUM_UNAVAILABLE") {
		t.Fatalf("stable error code missing: %q", out)
	}
}
