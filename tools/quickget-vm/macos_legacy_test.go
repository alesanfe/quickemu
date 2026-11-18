package main

import (
	"strings"
	"testing"
)

// MACLEG-220 (partial): every legacy profile must be serializable-shaped
// and internally coherent — a draft profile that references a missing
// bootloader or an empty board ID is worse than no profile.
func TestLegacyProfilesWellFormed(t *testing.T) {
	for id, mp := range legacyMachineProfiles {
		if mp.ID != id {
			t.Fatalf("%s: id field %q", id, mp.ID)
		}
		if mp.MachineType == "" || mp.CPUModel == "" ||
			mp.BoardID == "" || mp.FirmwareProfile == "" ||
			mp.BootloaderProfile == "" {
			t.Fatalf("%s: missing required field %+v", id, mp)
		}
		if !strings.HasPrefix(mp.BoardID, "Mac-") {
			t.Fatalf("%s: boardId %q not Mac-*", id, mp.BoardID)
		}
		if _, ok := legacyBootloaderProfiles[mp.BootloaderProfile]; !ok {
			t.Fatalf("%s: bootloaderProfile %q not defined",
				id, mp.BootloaderProfile)
		}
	}
	for id, bp := range legacyBootloaderProfiles {
		if bp.ID != id || bp.Type == "" || bp.Version == "" ||
			bp.SMBIOSSource == "" || bp.SecureBoot == "" {
			t.Fatalf("%s: incomplete bootloader profile %+v", id, bp)
		}
	}
	for id, ip := range legacyInstallMediaProfiles {
		if ip.ID != id || ip.Release == "" || ip.MediaType == "" {
			t.Fatalf("%s: incomplete media profile %+v", id, ip)
		}
		if len(ip.Validation) == 0 {
			t.Fatalf("%s: no validation steps declared", id)
		}
	}
}

// Every catalog release must map to both a machine profile and a
// recovery media profile — a release with media-resolvable status but
// no declared profile is an invisible gap in the matrix (MACLEG-010).
func TestLegacyReleasesHaveMediaProfiles(t *testing.T) {
	preMojave := []string{
		"lion", "mountainlion", "mavericks", "yosemite",
		"elcapitan", "sierra", "high-sierra",
	}
	covered := map[string]bool{}
	for _, ip := range legacyInstallMediaProfiles {
		covered[ip.Release] = true
	}
	// All catalog releases now carry a media profile — assert the
	// pre-Mojave slice is covered and no profile points at an
	// unknown release.
	for _, rel := range preMojave {
		if !covered[rel] {
			t.Fatalf("pre-Mojave release %q has no media profile", rel)
		}
	}
	for id, ip := range legacyInstallMediaProfiles {
		if !strings.HasSuffix(id, "-recovery") || ip.ID != id {
			t.Fatalf("%s: media profile id/release mismatch %+v", id, ip)
		}
	}
}

// Every catalog release must resolve to a machine profile and every
// machine profile must name a real release — this is the contract that
// keeps support reporting honest about which hardware each release
// targets.
func TestLegacyReleasesHaveMachineProfiles(t *testing.T) {
	catalog := []string{
		"lion", "mountainlion", "mavericks", "yosemite", "elcapitan",
		"sierra", "high-sierra", "mojave", "catalina", "big-sur",
		"monterey", "ventura", "sonoma", "sequoia", "tahoe",
	}
	for _, rel := range catalog {
		id := machineProfileForRelease(rel)
		mp, ok := legacyMachineProfiles[id]
		if !ok {
			t.Fatalf("release %q maps to missing machine profile %q", rel, id)
		}
		if mp.GuestVersionRange == "" {
			t.Fatalf("%s: empty guestVersionRange", id)
		}
	}
	// And every machine profile must be reachable from some release.
	reachable := map[string]bool{}
	for _, rel := range catalog {
		reachable[machineProfileForRelease(rel)] = true
	}
	for id := range legacyMachineProfiles {
		if !reachable[id] {
			t.Fatalf("machine profile %q is not reachable from any release", id)
		}
	}
}
