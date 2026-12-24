// usb.go — QE-13/14/15: host USB enumeration for passthrough planning.
// Reads sysfs directly (/sys/bus/usb/devices) instead of exec'ing
// lsusb: same kernel truth, zero dependency, trivially seam-able for
// tests. lsusb stays the launch-time probe for declared vid:pids;
// this verb answers the question that comes before — which ids exist.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// usbSysfsRoot is a var for tests — the real host always uses /sys.
var usbSysfsRoot = "/sys/bus/usb/devices"

type usbDevice struct {
	Bus          string
	Dev          string
	ID           string // vid:pid, the usb_devices conf spelling
	Vendor       string
	Product      string
	Manufacturer string
}

func readTrimmed(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// usbDevices enumerates host USB devices from sysfs. Interface nodes
// (bus-port:config.interface) carry no idVendor of their own — only
// device entries do — so the glob is on the file itself, which also
// pins ordering stable for tests and consumers.
func usbDevices() ([]usbDevice, error) {
	vendFiles, err := filepath.Glob(filepath.Join(usbSysfsRoot, "*", "idVendor"))
	if err != nil || len(vendFiles) == 0 {
		return nil, fmt.Errorf("no USB devices visible under %s", usbSysfsRoot)
	}
	var out []usbDevice
	for _, vf := range vendFiles {
		dir := filepath.Dir(vf)
		vid := readTrimmed(vf)
		pid := readTrimmed(filepath.Join(dir, "idProduct"))
		if vid == "" || pid == "" {
			continue
		}
		out = append(out, usbDevice{
			Bus:          readTrimmed(filepath.Join(dir, "busnum")),
			Dev:          readTrimmed(filepath.Join(dir, "devnum")),
			ID:           vid + ":" + pid,
			Product:      readTrimmed(filepath.Join(dir, "product")),
			Manufacturer: readTrimmed(filepath.Join(dir, "manufacturer")),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bus != out[j].Bus {
			return out[i].Bus < out[j].Bus
		}
		return out[i].Dev < out[j].Dev
	})
	return out, nil
}

// usbList: the --usb-list op. JSON carries the machine rows; human
// output prints the usb_devices-ready vid:pid first — that spelling is
// what the user copies into the conf.
func usbList() int {
	devs, err := usbDevices()
	if err != nil {
		return rcFail("USB_ENUM_UNAVAILABLE", err.Error()+
			" — usb enumeration needs Linux sysfs; on other hosts use the OS device listing")
	}
	if outputJSON {
		rows := make([]map[string]any, 0, len(devs))
		for _, d := range devs {
			rows = append(rows, map[string]any{
				"id": d.ID, "vidPid": d.ID,
				"bus": d.Bus, "device": d.Dev,
				"product": d.Product, "manufacturer": d.Manufacturer,
			})
		}
		okMap(map[string]any{"count": len(rows), "devices": rows})
		return 0
	}
	fmt.Printf("USB devices (%d) — use the vid:pid in usb_devices=(...):\n", len(devs))
	for _, d := range devs {
		desc := strings.TrimSpace(d.Manufacturer + " " + d.Product)
		if desc == "" {
			desc = "(unnamed device)"
		}
		fmt.Printf(" - %s  %s  [bus %s dev %s]\n", d.ID, desc, d.Bus, d.Dev)
	}
	return 0
}
