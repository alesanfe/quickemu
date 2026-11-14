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
//   expose NAME PORT TARGET → guest->host forwarder (gwIP:PORT → tcp TARGET)
//   ls / status NAME / destroy NAME
//   agent / fwdserv       → internal re-exec entrypoints

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func usage() int {
	fmt.Fprintln(os.Stderr, `quickemu-net — unprivileged managed networks (NET-02/NET-03)
usage: quickemu-net create NAME [--subnet CIDR] [--no-dhcp]
       quickemu-net tap|status|destroy NAME
       quickemu-net exec NAME -- CMD
       quickemu-net expose NAME --port P --to HOST:PORT
       quickemu-net ls`)
	return 64
}

func main() { os.Exit(run(os.Args)) }

func run(argv []string) int {
	if len(argv) < 2 {
		return usage()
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
		fmt.Printf("%s: %s bridge=%s dhcp=%v agent=%d\n",
			s.Name, s.Subnet, s.Bridge, s.DHCP, s.Pid)
		if !strings.HasPrefix(rep, "ok") {
			fmt.Println("agent:", rep)
		}
		return 0
	case "ls":
		for _, s := range listNets() {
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
	case "check":
		return cmdCheck(argv[2:])
	}
	return usage()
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
	if len(args) == 0 {
		return usage()
	}
	name := args[0]
	if s, err := readState(name); err == nil && s != nil {
		fmt.Printf("net %s already exists (agent %d)\n", name, s.Pid)
		return 0
	}
	subnet, dhcp := "10.99.0.0/24", true
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--subnet":
			if i+1 < len(args) {
				subnet = args[i+1]
				i++
			}
		case "--no-dhcp":
			dhcp = false
		}
	}
	gw := strings.SplitN(subnet, "/", 2)[0]
	parts := strings.Split(gw, ".")
	if len(parts) != 4 {
		fmt.Fprintln(os.Stderr, "subnet must be a.b.c.d/nn")
		return 64
	}
	if _, _, err := net.ParseCIDR(subnet); err != nil {
		fmt.Fprintln(os.Stderr, "invalid subnet:", err)
		return 64
	}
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
	gw = parts[0] + "." + parts[1] + "." + parts[2] + ".1/24"
	// Spawn ourselves inside the private userns+netns.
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
	// Wait until the control socket answers.
	for i := 0; i < 50; i++ {
		time.Sleep(100 * time.Millisecond)
		if rep, _, err := ask(name, "status"); err == nil && strings.HasPrefix(rep, "ok") {
			fmt.Printf("net %s up: %s gw=%s bridge=%s dhcp=%v agent=%d\n",
				name, subnet, gw, bridgeFor(name), dhcp, cmd.Process.Pid)
			return 0
		}
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			break
		}
	}
	fmt.Println("ERROR! agent did not come up (unshare/dnsmasq/ip missing?)")
	cmd.Process.Kill()
	return 1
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
	if len(args) < 4 || args[1] != "--port" || args[2] == "" || args[3] != "--to" {
		return usage()
	}
	name, port, target := args[0], args[2], args[4]
	if _, err := readState(name); err != nil {
		fmt.Println("ERROR!", err)
		return 1
	}
	usock := filepathJoin(netsDir(), name+".fwd-"+port+".sock")
	srv := exec.Command(agentExe(), "fwdserv", usock, target)
	srv.Stdout, srv.Stderr = os.Stderr, os.Stderr
	if err := srv.Start(); err != nil {
		fmt.Println("ERROR!", err)
		return 1
	}
	time.Sleep(150 * time.Millisecond)
	s, _ := readState(name)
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

func filepathJoin(elem ...string) string {
	return strings.Join(elem, string(os.PathSeparator))
}

var _ = syscall.SIGKILL
var _ net.Conn
