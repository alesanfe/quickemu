//go:build linux

package main

// quickemu-net — unprivileged managed networks for quickemu.
//
// A "qenet" is a private user+net namespace holding a bridge, taps
// handed to QEMU over SCM_RIGHTS (-netdev tap,fd=N), an optional
// dnsmasq DHCP service and a host forwarder pair. No root, no setuid
// helper, no host interfaces touched: everything lives and dies with
// the agent's netns.
//
// Verbs:
//   create NAME [--subnet CIDR] [--no-dhcp]
//   tap NAME              → returns a tap fd over SCM_RIGHTS (client API:
//                           qelib.NetTapFd)
//   exec NAME -- CMD      → run CMD inside the netns, print output
//   expose NAME --port P --to HOST:PORT → guest->host forwarder (gwIP:PORT → tcp TARGET)
//   edit NAME [--subnet CIDR] [--dhcp on|off] → recreate the agent with
//                           new parameters (taps die with the netns:
//                           running VMs on the net must be restarted)
//   doctor                → per-net health + orphan artifact sweep report
//   ls / status NAME / destroy NAME
//   agent / fwdserv       → internal re-exec entrypoints

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

func usage() int {
	fmt.Fprintln(os.Stderr, `quickemu-net — unprivileged managed networks (NET-02/NET-03)
usage: quickemu-net create NAME [--subnet CIDR] [--no-dhcp]
       quickemu-net tap|status|destroy NAME
       quickemu-net exec NAME -- CMD
       quickemu-net expose NAME --port P --to HOST:PORT
       quickemu-net edit NAME [--subnet CIDR] [--dhcp on|off]
       quickemu-net doctor
       quickemu-net ls
status and ls honor --format json (or OUTPUT_FORMAT=json) with the v1 envelope.`)
	return 64
}

func main() { os.Exit(run(os.Args)) }

func run(argv []string) int {
	if len(argv) < 2 {
		return usage()
	}
	// Every name-taking verb resolves the name into socket/state/fwd
	// paths under netsDir — reject anything that is not a single
	// QE-013..017: --format json (trailing flag) or OUTPUT_FORMAT env
	// (the family convention) switches query verbs to v1 envelopes.
	jsonOut := os.Getenv("OUTPUT_FORMAT") == "json"
	var rest []string
	for i := 0; i < len(argv); i++ {
		if argv[i] == "--format" && i+1 < len(argv) {
			if argv[i+1] == "json" {
				jsonOut = true
			}
			i++
			continue
		}
		rest = append(rest, argv[i])
	}
	argv = rest

	// safe path component before a handler can build one.
	switch argv[1] {
	case "agent", "create", "tap", "status", "destroy", "exec",
		"expose", "edit", "check":
		if len(argv) > 2 && !validNetName(argv[2]) {
			fmt.Fprintln(os.Stderr, "ERROR! invalid net name:", argv[2])
			return 64
		}
	}
	switch argv[1] {
	case "agent":
		if len(argv) < 5 {
			return 64
		}
		return serveAgent(argv[2], argv[3], argv[4], len(argv) < 6 || argv[5] != "--no-dhcp")
	case "fwdserv":
		if len(argv) != 4 {
			return 64
		}
		return fwdServ(argv[2], argv[3])
	case "create":
		return cmdCreate(argv[2:])
	case "tap":
		return cmdTap(argv[2:])
	case "status":
		if len(argv) != 3 {
			return usage()
		}
		s, err := readState(argv[2])
		if err != nil {
			fmt.Println("ERROR!", err)
			return 1
		}
		rep, _, err := ask(argv[2], "status")
		if err != nil {
			fmt.Println("ERROR!", err)
			return 1
		}
		agentOK := strings.HasPrefix(rep, "ok")
		if jsonOut {
			qelib.EmitOK("net.status", "quickemu-net", map[string]any{
				"name": s.Name, "subnet": s.Subnet, "gateway": s.Gateway,
				"bridge": s.Bridge, "dhcp": s.DHCP, "agentPid": s.Pid,
				"agentAlive": agentOK,
			})
			return 0
		}
		fmt.Printf("%s: %s bridge=%s dhcp=%v agent=%d\n",
			s.Name, s.Subnet, s.Bridge, s.DHCP, s.Pid)
		if !agentOK {
			fmt.Println("agent:", rep)
		}
		return 0
	case "ls":
		nets := listNets()
		if jsonOut {
			rows := make([]map[string]any, 0, len(nets))
			for _, s := range nets {
				rows = append(rows, map[string]any{
					"name": s.Name, "subnet": s.Subnet, "gateway": s.Gateway,
					"bridge": s.Bridge, "dhcp": s.DHCP, "agentPid": s.Pid,
				})
			}
			qelib.EmitOK("net.list", "quickemu-net", map[string]any{"networks": rows})
			return 0
		}
		for _, s := range nets {
			fmt.Printf("%s: %s bridge=%s dhcp=%v agent=%d\n",
				s.Name, s.Subnet, s.Bridge, s.DHCP, s.Pid)
		}
		return 0
	case "destroy":
		if len(argv) != 3 {
			return usage()
		}
		// State may be dead/corrupt — die is best-effort, the sweep is
		// unconditional: destroy must clean artifacts either way. Only
		// error when the net truly never existed (nothing to clean).
		exists := false
		for _, p := range []string{statePath(argv[2]), sockPath(argv[2])} {
			if _, err := os.Stat(p); err == nil {
				exists = true
			}
		}
		if !exists {
			fmt.Println("ERROR! net", argv[2], "does not exist")
			return 1
		}
		ask(argv[2], "die")
		os.Remove(statePath(argv[2]))
		// Sweep per-net artifacts: control socket, client socket
		// leftovers from killed callers, lease dir, fwd sockets, log.
		for _, pat := range []string{
			sockPath(argv[2]), sockPath(argv[2]) + ".cli.*",
			statePath(argv[2]) + ".fwd-*.sock",
			statePath(argv[2]) + ".log",
		} {
			if matches, err := filepath.Glob(pat); err == nil {
				for _, e := range matches {
					os.Remove(e)
				}
			}
		}
		os.RemoveAll(filepath.Join(netsDir(), argv[2]+".leases"))
		fmt.Println("destroyed", argv[2])
		return 0
	case "exec":
		if len(argv) < 4 || argv[2] == "" {
			return usage()
		}
		cmd := argv[3:]
		if len(cmd) > 0 && cmd[0] == "--" {
			cmd = cmd[1:]
		}
		rep, _, err := ask(argv[2], "exec "+strings.Join(cmd, " "))
		if err != nil {
			fmt.Println("ERROR!", err)
			return 1
		}
		fmt.Print(strings.TrimPrefix(rep, "ok "))
		return 0
	case "expose":
		return cmdExpose(argv[2:])
	case "edit":
		return cmdEdit(argv[2:])
	case "doctor":
		return cmdDoctor()
	case "check":
		return cmdCheck(argv[2:])
	}
	return usage()
}

// parseNetArgs reads [--subnet CIDR] [--no-dhcp|--dhcp on|off] out of
// a verb's flag tail.
func parseNetArgs(args []string, subnet *string, dhcp *bool) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--subnet":
			if i+1 < len(args) {
				*subnet = args[i+1]
				i++
			}
		case "--no-dhcp":
			*dhcp = false
		case "--dhcp":
			if i+1 < len(args) {
				*dhcp = args[i+1] != "off"
				i++
			}
		}
	}
}

// validNetName: the name becomes socket/state/fwd filenames under
// netsDir — it must stay a single safe path component. Stricter than
// quickemu-vm's validVMName: dots are excluded too, because doctor
// and the destroy sweep recover the owner by splitting on '.'.
func validNetName(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for _, c := range n {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// validSubnet resolves a CIDR into (gateway CIDR, canonical subnet).
// The gateway is the first usable host of the *masked* network with
// the real prefix — "10.0.0.0/16" yields "10.0.0.1/16", not a
// silently-wrong /24. Only IPv4 prefixes /8../24 are accepted: the
// dnsmasq pool (.100-.200 above the network base) must stay inside
// the subnet, which holds for any prefix ≤ /24.
func validSubnet(subnet string) (gw, canon string, err error) {
	_, ipnet, err := net.ParseCIDR(subnet)
	if err != nil {
		return "", "", err
	}
	n4 := ipnet.IP.To4()
	if n4 == nil {
		return "", "", fmt.Errorf("subnet must be IPv4 CIDR")
	}
	ones, bits := ipnet.Mask.Size()
	if bits != 32 || ones < 8 || ones > 24 {
		return "", "", fmt.Errorf("subnet %s: prefix /%d out of range (want /8../24)", subnet, ones)
	}
	gwIP := make(net.IP, net.IPv4len)
	copy(gwIP, n4)
	gwIP[3]++
	return (&net.IPNet{IP: gwIP, Mask: ipnet.Mask}).String(), ipnet.String(), nil
}

// spawnAgent launches the netns holder and waits for the control
// socket to answer.
func spawnAgent(name, subnet, gw string, dhcp bool) int {
	exe := agentExe()
	argv := []string{"-urn", exe, "agent", name, subnet, gw}
	if !dhcp {
		argv = append(argv, "--no-dhcp")
	}
	cmd := exec.Command("unshare", argv...)
	// Agent diagnostics go to a per-net log, never the caller's stderr —
	// an inherited fd is held open by every child the agent spawns
	// (dnsmasq, exec probes) and keeps the caller's pipe open forever.
	if logf, err := os.OpenFile(statePath(name)+".log",
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		defer logf.Close()
		cmd.Stdout, cmd.Stderr = logf, logf
	} else {
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	}
	if err := cmd.Start(); err != nil {
		fmt.Println("ERROR! unshare:", err)
		return 1
	}
	// Wait until the control socket answers. cmd.Wait runs in a
	// goroutine so an agent that dies during startup is detected
	// immediately instead of after the full poll budget — ProcessState
	// alone never reports Exited() without a prior Wait.
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for i := 0; i < 50; i++ {
		select {
		case err := <-done:
			fmt.Println("ERROR! agent exited during startup:", err)
			return 1
		default:
		}
		time.Sleep(100 * time.Millisecond)
		if rep, _, err := ask(name, "status"); err == nil && strings.HasPrefix(rep, "ok") {
			fmt.Printf("net %s up: %s gw=%s bridge=%s dhcp=%v agent=%d\n",
				name, subnet, gw, bridgeFor(name), dhcp, cmd.Process.Pid)
			return 0
		}
	}
	fmt.Println("ERROR! agent did not come up (unshare/dnsmasq/ip missing?)")
	cmd.Process.Kill()
	<-done
	return 1
}

// cmdEdit recreates the agent with new subnet/DHCP parameters. The
// netns dies with the agent — any tap held by a running QEMU loses
// connectivity — so this is an explicit recreate, not a live reconfig.
func cmdEdit(args []string) int {
	if len(args) == 0 || !validNetName(args[0]) {
		return usage()
	}
	name := args[0]
	s, err := readState(name)
	if err != nil {
		fmt.Println("ERROR! net", name, "does not exist")
		return 1
	}
	subnet, dhcp := s.Subnet, s.DHCP
	parseNetArgs(args[1:], &subnet, &dhcp)
	gw, canon, err := validSubnet(subnet)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid subnet:", err)
		return 64
	}
	subnet = canon
	if subnet == s.Subnet && dhcp == s.DHCP {
		fmt.Println("net", name, "unchanged")
		return 0
	}
	// Collision check, excluding the net being edited.
	for _, o := range listNets() {
		if o.Subnet == subnet && o.Name != name {
			fmt.Fprintf(os.Stderr,
				"ERROR! subnet %s already used by net %s (agent %d)\n",
				subnet, o.Name, o.Pid)
			return 64
		}
	}
	ask(name, "die")
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(sockPath(name)); err != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return spawnAgent(name, subnet, gw, dhcp)
}

// cmdDoctor reports per-net health and leftover artifacts whose net no
// longer exists. Exit 1 when anything is wrong — it is a gate, not
// just a report.
func cmdDoctor() int {
	bad := 0
	ents, _ := filepath.Glob(filepath.Join(netsDir(), "*.json"))
	live := map[string]bool{}
	for _, e := range ents {
		name := strings.TrimSuffix(filepath.Base(e), ".json")
		var s netState
		b, rerr := os.ReadFile(e)
		if rerr != nil || json.Unmarshal(b, &s) != nil {
			fmt.Printf("%s: BAD state file unreadable (%v)\n", name, rerr)
			bad++
			continue
		}
		if !qelib.Alive(s.Pid) {
			fmt.Printf("%s: STALE agent %d dead — run `quickemu-net destroy %s`\n",
				name, s.Pid, name)
			bad++
			continue
		}
		live[s.Name] = true
		rep, _, err := ask(s.Name, "status")
		if err != nil {
			fmt.Printf("%s: BAD control socket unresponsive (%v)\n", s.Name, err)
			bad++
			continue
		}
		if !strings.HasPrefix(rep, "ok") {
			fmt.Printf("%s: BAD agent reported %q\n", s.Name, rep)
			bad++
			continue
		}
		fmt.Printf("%s: ok %s bridge=%s dhcp=%v agent=%d\n",
			s.Name, s.Subnet, s.Bridge, s.DHCP, s.Pid)
	}
	// Artifacts whose net has no live state: sockets, lease dirs, fwd
	// sockets, client leftovers, logs.
	pats := []string{"*.sock", "*.cli.*", "*.fwd-*.sock", "*.leases", "*.log"}
	for _, pat := range pats {
		ms, _ := filepath.Glob(filepath.Join(netsDir(), pat))
		for _, m := range ms {
			base := filepath.Base(m)
			owner := strings.SplitN(base, ".", 2)[0]
			if !live[owner] {
				fmt.Printf("orphan: %s (net %s not live)\n", base, owner)
				bad++
			}
		}
	}
	if len(ents) == 0 && bad == 0 {
		fmt.Println("no managed nets")
	}
	if bad > 0 {
		fmt.Printf("%d issue(s)\n", bad)
		return 1
	}
	return 0
}

// agentExe resolves the binary re-exec'd inside the netns. Under
// `go test` os.Executable() points into /tmp/go-build — Ubuntu's
// AppArmor userns restriction denies re-exec from there — so tests
// point QENET_EXE at a real built binary instead.
func agentExe() string {
	if e := os.Getenv("QENET_EXE"); e != "" {
		return e
	}
	e, _ := os.Executable()
	return e
}

func cmdCreate(args []string) int {
	if len(args) == 0 || !validNetName(args[0]) {
		return usage()
	}
	name := args[0]
	if s, err := readState(name); err == nil && s != nil {
		fmt.Printf("net %s already exists (agent %d)\n", name, s.Pid)
		return 0
	}
	subnet, dhcp := "10.99.0.0/24", true
	parseNetArgs(args[1:], &subnet, &dhcp)
	gw, canon, err := validSubnet(subnet)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid subnet:", err)
		return 64
	}
	subnet = canon
	// Two managed nets on the same subnet produce identical gateways
	// and overlapping DHCP ranges — refuse the collision up front.
	for _, s := range listNets() {
		if s.Subnet == subnet {
			fmt.Fprintf(os.Stderr,
				"ERROR! subnet %s already used by net %s (agent %d)\n",
				subnet, s.Name, s.Pid)
			return 64
		}
	}
	return spawnAgent(name, subnet, gw, dhcp)
}

// cmdTap returns the tap fd to a Go caller by re-serving it — the
// CLI form is a debug helper; the launcher uses qelib.NetTapFd.
func cmdTap(args []string) int {
	if len(args) != 1 {
		return usage()
	}
	rep, fd, err := ask(args[0], "tap")
	if err != nil || fd < 0 {
		fmt.Println("ERROR!", rep, err)
		return 1
	}
	fmt.Println("fd", fd)
	return 0
}

func cmdExpose(args []string) int {
	if len(args) != 5 || args[1] != "--port" || args[3] != "--to" {
		return usage()
	}
	name, port, target := args[0], args[2], args[4]
	if !validNetName(name) {
		fmt.Fprintln(os.Stderr, "ERROR! invalid net name:", name)
		return 64
	}
	// The port lands in the fwd request fields and the relay socket
	// filename — digits only, canonical form (no "+80", "080", "1x").
	portNum, perr := strconv.Atoi(port)
	if perr != nil || portNum < 1 || portNum > 65535 || strconv.Itoa(portNum) != port {
		fmt.Fprintln(os.Stderr, "ERROR! invalid port:", port)
		return 64
	}
	// Target is dialed verbatim as tcp HOST:PORT by fwdserv — reject
	// malformed values here instead of failing per-connection later.
	_, tPort, terr := net.SplitHostPort(target)
	tNum, nerr := strconv.Atoi(tPort)
	if terr != nil || nerr != nil || tNum < 1 || tNum > 65535 {
		fmt.Fprintln(os.Stderr, "ERROR! invalid target (want HOST:PORT):", target)
		return 64
	}
	s, err := readState(name)
	if err != nil {
		fmt.Println("ERROR!", err)
		return 1
	}
	usock := filepath.Join(netsDir(), name+".fwd-"+port+".sock")
	srv := exec.Command(agentExe(), "fwdserv", usock, target)
	srv.Stdout, srv.Stderr = os.Stderr, os.Stderr
	if err := srv.Start(); err != nil {
		fmt.Println("ERROR!", err)
		return 1
	}
	// fwdserv binds its unix socket immediately — give it a beat,
	// then verify the bind before registering the forwarder, so a
	// dead relay is not reported as exposed.
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(usock); err != nil {
		srv.Process.Kill()
		fmt.Println("ERROR! fwdserv did not bind", usock)
		return 1
	}
	gw := strings.SplitN(s.Gateway, "/", 2)[0]
	if rep, _, err := ask(name, "fwd "+port+" "+usock); err != nil || !strings.HasPrefix(rep, "ok") {
		srv.Process.Kill()
		fmt.Println("ERROR!", rep, err)
		return 1
	}
	fmt.Printf("exposed %s -> %s on %s:%s (fwdserv %d)\n",
		name, target, gw, port, srv.Process.Pid)
	// Detach the relay — it lives until destroyed or killed.
	srv.Process.Release()
	return 0
}

// cmdCheck: smoke — asks the agent to exec a probe inside the netns.
func cmdCheck(args []string) int {
	if len(args) != 1 {
		return usage()
	}
	rep, _, err := ask(args[0], "exec ip -o link show")
	if err != nil {
		fmt.Println("ERROR!", err)
		return 1
	}
	fmt.Print(strings.TrimPrefix(rep, "ok "))
	b, _ := json.Marshal(listNets())
	fmt.Println(string(b))
	return 0
}
