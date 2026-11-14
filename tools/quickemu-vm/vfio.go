package main

import (
	"fmt"
	"path/filepath"
)

// vfioScan: read-only IOMMU/GPU/NIC inventory (vfio_scan). NET-11:
// reports SR-IOV topology (VF↔PF), the IOMMU group each device drags
// along, and whether the host still holds it — the three checks the
// acceptance criteria demands before a NIC/VF is handed to a guest.
func vfioScan(gpuPassthrough string) int {
	iommu := "absent"
	groups := 0
	if g, err := filepath.Glob("/sys/kernel/iommu_groups/*/devices"); err == nil && len(g) > 0 {
		groups = len(g)
		iommu = "present"
	}
	devs := pciGPUDevices()
	if outputJSON {
		var dj []map[string]any
		for _, d := range devs {
			entry := map[string]any{"pci": d.PCI, "name": d.Name,
				"driver": d.Driver, "vfioReady": d.Driver == "vfio-pci",
				"class": d.Class, "inUseByHost": d.Driver != "" && d.Driver != "vfio-pci",
				"iommuGroup": d.IommuGroup, "groupPeers": d.GroupPeers,
				"groupNonVfioPeer": d.GroupNonVfioPeer}
			if d.Physfn != "" {
				entry["physfn"] = d.Physfn
			}
			if d.Totalvfs > 0 {
				entry["sriovTotalvfs"] = d.Totalvfs
				entry["sriovNumvfs"] = sriovNumvfs(d.PCI)
			}
			dj = append(dj, entry)
		}
		okMap(map[string]any{"iommu": iommu, "iommuGroups": groups,
			"configuredPassthrough": gpuPassthrough, "devices": dj})
		return 0
	}
	info("VFIO/IOMMU inventory:")
	infof(" - IOMMU groups: %d (%s)\n", groups, iommu)
	if iommu == "absent" {
		info("   -> Enable intel_iommu=on or amd_iommu=on in the kernel command line.")
	}
	for _, d := range devs {
		tag := ""
		if d.Class == "0x02" {
			tag = " [NIC]"
		}
		if d.Physfn != "" {
			tag += fmt.Sprintf(" [VF of %s]", d.Physfn)
		} else if d.Totalvfs > 0 {
			tag += fmt.Sprintf(" [PF: %d/%d VFs]", sriovNumvfs(d.PCI), d.Totalvfs)
		}
		suffix := ""
		if d.Driver != "" {
			suffix = " [driver: " + d.Driver + "]"
		}
		infof(" - %s %s%s%s\n", d.PCI, d.Name, tag, suffix)
		if d.Driver == "vfio-pci" {
			info("     -> bound to vfio-pci; passable via gpu_passthrough=\"" + d.PCI + "\"")
		} else if d.Driver != "" && d.Class == "0x02" {
			info("     -> WARNING: host is using this NIC (driver " + d.Driver + ") — passing it drops host connectivity")
		}
		if d.GroupNonVfioPeer {
			infof("     -> WARNING: IOMMU group %d also holds %v bound to host drivers — they cross the boundary together\n", d.IommuGroup, d.GroupPeers)
		}
	}
	if gpuPassthrough != "" {
		info(" - Configured gpu_passthrough: " + gpuPassthrough)
	}
	return 0
}

// sriovNumvfs: VFs currently enabled under a PF; -1 when unreadable.
func sriovNumvfs(pci string) int {
	v := pciAttr(pci, "sriov_numvfs")
	n := -1
	fmt.Sscanf(v, "%d", &n)
	return n
}
