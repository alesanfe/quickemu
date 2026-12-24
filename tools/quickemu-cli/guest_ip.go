package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/alesanfe/quickemu/tools/qelib"
	"github.com/alesanfe/quickemu/tools/quickemu-qga"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// guest_ip.go: `quickemu ip` — QGA iface enumeration, the
// unusable-name filter, the staleness cache and the status probe.

// ---------- quickemu ip ----------

// unusableGuestIface: the ip verb filters interfaces that can never
// carry a guest-reachable address — loopback, Linux bridge/switch
// plumbing and container veth pairs (a guest's own bridges report
// peers, never a usable host-facing address).
func unusableGuestIface(name string) bool {
	n := strings.ToLower(name)
	switch {
	case n == "lo", strings.HasPrefix(n, "lo:"):
		return true
	case strings.HasPrefix(n, "br"), strings.HasPrefix(n, "bridge"),
		strings.HasPrefix(n, "virbr"), strings.HasPrefix(n, "veth"),
		strings.HasPrefix(n, "docker"), strings.HasPrefix(n, "cni"),
		strings.HasPrefix(n, "flannel"), strings.HasPrefix(n, "vnet"):
		return true
	}
	return false
}

// guestIPs: query the agent and split usable addresses by family —
// link-local v6 and loopback addresses never surface.
func guestIPs(ctx context.Context, cl *qga.Client) (v4, v6 []string, err error) {
	ifs, err := cl.NetInterfaces(ctx)
	if err != nil {
		return nil, nil, err
	}
	want := cli.guest.ip.iface
	for _, inf := range ifs {
		if want != "" && inf.Name != want {
			continue
		}
		if unusableGuestIface(inf.Name) {
			continue
		}
		for _, a := range inf.IPAddresses {
			ip := net.ParseIP(a.Address)
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			if a.Type == "ipv4" || ip.To4() != nil {
				v4 = append(v4, a.Address)
			} else {
				v6 = append(v6, a.Address)
			}
		}
	}
	return v4, v6, nil
}

// ipCache: the short-lived answer cache — guest-network-get-
// interfaces is not free, so `quickemu ip` memoizes the reply keyed
// on the VM's identity. Any state transition (stop/start relaunch,
// pid reuse) rewrites the pidfile, which changes the key and drops
// the stale entry.
type ipCache struct {
	Key string   `json:"key"`
	At  int64    `json:"at"`
	V4  []string `json:"ipv4"`
	V6  []string `json:"ipv6"`
}

func ipCacheFile() string {
	return filepath.Join(vmdir(), ".ip-cache.json")
}

// ipCacheKey: pid + pidfile mtime — a relaunch rewrites the pidfile
// so the key rolls with every state transition.
func ipCacheKey() string {
	pid := readPID()
	mt := int64(0)
	if st, err := os.Stat(pidPath()); err == nil {
		mt = st.ModTime().UnixNano()
	}
	return fmt.Sprintf("%d:%d", pid, mt)
}

func ipCacheRead() *ipCache {
	b, err := os.ReadFile(ipCacheFile())
	if err != nil {
		return nil
	}
	var c ipCache
	if json.Unmarshal(b, &c) != nil {
		return nil
	}
	// Bounded freshness on top of the state key: addresses can change
	// inside a single boot too (DHCP renewals) — 10s is the staleness
	// window the runtime-state cache is allowed to carry.
	if c.Key != ipCacheKey() || time.Since(time.Unix(0, c.At)) > 10*time.Second {
		return nil
	}
	return &c
}

func ipCacheWrite(v4, v6 []string) {
	b, _ := json.Marshal(ipCache{Key: ipCacheKey(),
		At: time.Now().UnixNano(), V4: v4, V6: v6})
	tmp := ipCacheFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		os.Rename(tmp, ipCacheFile())
	}
}

func actGuestIP() int {
	if !vmRunning() {
		return guestEmitErr("vm.ip", "ip",
			fmt.Errorf("%w (VM is not running)", qga.ErrSocketMissing))
	}
	var v4, v6 []string
	if c := ipCacheRead(); c != nil && cli.guest.ip.iface == "" {
		v4, v6 = c.V4, c.V6
	} else {
		cl, err := guestDial(5 * time.Second)
		if err != nil {
			return guestEmitErr("vm.ip", "ip", err)
		}
		defer cl.Close()
		ctx, cancel := guestCtx(10 * time.Second)
		defer cancel()
		v4, v6, err = guestIPs(ctx, cl)
		if err != nil {
			return guestEmitErr("vm.ip", "ip", err)
		}
		if cli.guest.ip.iface == "" && !cli.dryRunFlag {
			ipCacheWrite(v4, v6)
		}
	}
	show4 := !cli.guest.ip.v6 || cli.guest.ip.v4
	show6 := cli.guest.ip.v6
	if cli.outFmt == "json" {
		emitOK("vm.ip", map[string]any{"vm": vmname(),
			"ipv4": v4, "ipv6": v6, "iface": cli.guest.ip.iface})
		return 0
	}
	printed := false
	if show4 {
		for _, a := range v4 {
			fmt.Println(a)
			printed = true
		}
	}
	if show6 {
		for _, a := range v6 {
			fmt.Println(a)
			printed = true
		}
	}
	if !printed {
		fmt.Printf(" - %s: no usable guest addresses reported.\n", vmname())
	}
	return 0
}

// guestStatusInfo: the status --json integration — embed the guest
// agent state and, when the agent answers quickly, the guest's
// addresses (QE-016). QE-361/362: the agentState closed vocabulary
// always rides along so consumers distinguish guest-off (nothing to
// fix) from agent-absent-in-running-guest (install qemu-guest-agent)
// without reverse-engineering missing keys. Best-effort: the probe
// only runs when the state is decidable, so a stopped or paused VM
// never stalls --status.
func guestStatusInfo() map[string]any {
	st, _ := state()
	sockPresent := false
	if fi, err := os.Stat(qgaSock()); err == nil && fi.Mode()&os.ModeSocket != 0 {
		sockPresent = true
	}
	out := map[string]any{
		"agentState": qelib.AgentStateForProbe(st, sockPresent, false),
		"agent":      false,
	}
	if !qelib.AgentProbeWorthwhile(st) || !sockPresent {
		return out
	}
	cl, err := qga.Dial(qgaSock(), 1500*time.Millisecond)
	if err != nil {
		return out
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	gi, gerr := cl.Info(ctx)
	v4, v6, nerr := guestIPs(ctx, cl)
	answered := gerr == nil || nerr == nil
	out["agentState"] = qelib.AgentStateForProbe(st, sockPresent, answered)
	if !answered {
		return out
	}
	out["agent"] = gerr == nil
	out["ipv4"] = v4
	out["ipv6"] = v6
	if gerr == nil {
		out["agentVersion"] = gi.Version
	}
	return out
}
