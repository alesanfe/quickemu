package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/jaypipes/pcidb"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// pciGPUDevice is one passthrough-eligible PCI device for the
// inventory (lspci -Dnn parity via sysfs + pci.ids).
type pciGPUDevice struct {
	PCI, Name, Driver, Class string
	// NET-11: SR-IOV + IOMMU context. Physfn is the parent PF address
	// for a VF; Totalvfs>0 marks a PF. Group is the passthrough unit —
	// every peer in it crosses the boundary together.
	Physfn           string
	Totalvfs         int
	IommuGroup       int
	GroupPeers       []string
	GroupNonVfioPeer bool
}

// pciGPUDevices replaces `lspci -Dnn | grep vga|3d|display` with a
// sysfs walk + pcidb name resolution. NET-11: network-class devices
// (0x02) are included alongside display (0x03) — a NIC bound to
// vfio-pci passes through through the same gpu_passthrough key.
func pciGPUDevices() []pciGPUDevice {
	ents, err := os.ReadDir("/sys/bus/pci/devices")
	if err != nil {
		return nil
	}
	db, derr := pcidb.New()
	var out []pciGPUDevice
	for _, e := range ents {
		cls := pciAttr(e.Name(), "class")
		if len(cls) < 4 || (cls[:4] != "0x03" && cls[:4] != "0x02") {
			continue // display + network families only
		}
		vhex, dhex := pciHex(e.Name(), "vendor"), pciHex(e.Name(), "device")
		vendor, product := vhex, dhex
		className := "Display controller"
		if derr == nil {
			if v := db.Vendors[vhex]; v != nil {
				vendor = v.Name
			}
			if p := db.Products[vhex+dhex]; p != nil {
				product = p.Name
			}
			if c := db.Classes[cls[2:4]]; c != nil {
				for _, sc := range c.Subclasses {
					if sc.ID == cls[4:6] {
						className = sc.Name
						break
					}
				}
			}
		}
		drv := ""
		if t, err := os.Readlink(filepath.Join("/sys/bus/pci/devices", e.Name(), "driver")); err == nil {
			drv = filepath.Base(t)
		}
		name := fmt.Sprintf("%s [%s]: %s %s [%s:%s]",
			className, cls[2:6], vendor, product, vhex, dhex)
		d := pciGPUDevice{PCI: e.Name(), Name: name, Driver: drv, Class: cls[:4]}
		devDir := filepath.Join("/sys/bus/pci/devices", e.Name())
		if t, err := os.Readlink(filepath.Join(devDir, "physfn")); err == nil {
			d.Physfn = filepath.Base(t)
		}
		if v := pciAttr(e.Name(), "sriov_totalvfs"); v != "" {
			fmt.Sscanf(v, "%d", &d.Totalvfs)
		}
		if t, err := os.Readlink(filepath.Join(devDir, "iommu_group")); err == nil {
			fmt.Sscanf(filepath.Base(t), "%d", &d.IommuGroup)
		}
		out = append(out, d)
	}
	// Second pass: IOMMU group peers — passing a device drags its
	// whole group across the boundary, so peers bound to host drivers
	// are a real hazard to surface, not a cosmetic detail.
	for i, d := range out {
		if d.IommuGroup == 0 {
			continue
		}
		peers, err := os.ReadDir(fmt.Sprintf(
			"/sys/kernel/iommu_groups/%d/devices", d.IommuGroup))
		if err != nil {
			continue
		}
		for _, pe := range peers {
			if pe.Name() == d.PCI {
				continue
			}
			out[i].GroupPeers = append(out[i].GroupPeers, pe.Name())
			if t, err := os.Readlink(filepath.Join(
				"/sys/bus/pci/devices", pe.Name(), "driver")); err == nil &&
				filepath.Base(t) != "vfio-pci" {
				out[i].GroupNonVfioPeer = true
			}
		}
	}
	slices.SortFunc(out, func(a, b pciGPUDevice) int { return cmp.Compare(a.PCI, b.PCI) })
	return out
}

func pciAttr(dev, attr string) string { return qelib.PciAttr(dev, attr) }

func pciHex(dev, attr string) string { return qelib.PciHex(dev, attr) }
