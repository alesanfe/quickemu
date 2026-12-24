package main

import (
	"fmt"
	"net"
	"strings"
)

// NET-10: Wake-on-LAN — sends a magic packet (6×0xFF + 16×MAC) to the
// broadcast address on the VM's bridge. It only ever works when the VM
// uses bridged networking (broadcast reaches the guest MAC) AND the
// guest suspended itself with WoL enabled (S3); user-mode networking
// cannot deliver the packet to the guest at all, so we refuse it
// rather than pretend the packet went somewhere.
func opWol(dir string, _ []string) int {
	netMode := strings.ToLower(confGet(dir, "network"))
	if netMode != "bridge" {
		mode := netMode
		if mode == "" {
			mode = "user-mode"
		}
		fmt.Printf(" - Wake-on-LAN needs network=\"bridge\"; %q cannot deliver a magic packet to the guest MAC.\n", mode)
		return 1
	}
	mac := confGet(dir, "macaddr")
	if mac == "" {
		mac = confGet(dir, "mac_addr")
	}
	if mac == "" {
		fmt.Println(" - Wake-on-LAN needs an explicit macaddr= in the .conf; QEMU-assigned MACs are not discoverable while the VM is off.")
		return 1
	}
	hw, err := net.ParseMAC(mac)
	if err != nil {
		fmt.Printf(" - Wake-on-LAN: invalid macaddr %q: %v\n", mac, err)
		return 1
	}
	packet := make([]byte, 6+16*6)
	for i := range 6 {
		packet[i] = 0xFF
	}
	for i := range 16 {
		copy(packet[6+i*6:], hw)
	}
	iface := confGet(dir, "bridge")
	bcast := "255.255.255.255"
	if iface != "" {
		if i, err := net.InterfaceByName(iface); err == nil {
			if addrs, err := i.Addrs(); err == nil {
				for _, a := range addrs {
					if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
						ip := ipn.IP.To4()
						mask := ipn.Mask
						for j := range ip {
							ip[j] |= ^mask[j]
						}
						bcast = ip.String()
						break
					}
				}
			}
		}
	}
	if dryRun {
		data := map[string]any{
			"mac": mac, "broadcast": bcast, "iface": iface,
		}
		lines := []string{
			" - Would send a Wake-on-LAN magic packet for " + mac + " to " + bcast + " (UDP port 9)",
			" - the guest wakes only if it suspended with WoL enabled — the VM does not start from poweroff",
			" - no packet was sent",
		}
		return dryOK(data, lines...)
	}
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(bcast), Port: 9})
	if err != nil {
		fmt.Printf(" - Wake-on-LAN: cannot open UDP to %s: %v\n", bcast, err)
		return 1
	}
	defer conn.Close()
	if _, err := conn.Write(packet); err != nil {
		fmt.Printf(" - Wake-on-LAN: send failed: %v\n", err)
		return 1
	}
	fmt.Printf(" - Magic packet sent to %s via %s broadcast (%s). The guest wakes only if it suspended with WoL enabled — the VM does not start from poweroff.\n", mac, iface, bcast)
	return 0
}
