// quickemu-ports: ADR-0001 phase 4 — the port-reservation registry in
// Go. Same on-disk layout as lifecycle.sh: <runtimeDir>/ports/<port>
// marker files holding "pid <ts> <instance>", guarded by a mkdir lock.
package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

const version = "0.1.0"

func die(c, m string) int {
	return qelib.EmitErr(qelib.CmdName("ports"), "quickemu-ports/"+version, c, m)
}
func ok(data map[string]any) int {
	qelib.EmitOK(qelib.CmdName("ports"), "quickemu-ports/"+version, data)
	return 0
}

// procStartTime: /proc/<pid>/stat field 22 (jiffies since boot) — the
// fingerprint check a recycled pid always fails. "" when unreadable.
func procStartTime(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 || i+2 >= len(b) {
		return ""
	}
	f := strings.Fields(string(b[i+2:]))
	if len(f) <= 19 {
		return ""
	}
	return f[19]
}

func stale(meta string) bool { // "pid ts instance [lease [starttime]]" -> owner dead, lease out or pid recycled
	f := strings.Fields(meta)
	if len(f) == 0 {
		return true
	}
	if len(f) >= 4 { // lease expiry: field 4 = epoch deadline ("-" = none)
		if dl, err := strconv.ParseInt(f[3], 10, 64); err == nil &&
			time.Now().Unix() > dl {
			return true
		}
	}
	p, _ := strconv.Atoi(f[0])
	// EPERM = alive: a foreign owner's lease must never be reclaimed.
	// An unparseable/zero pid is a corrupt record — stale, not alive.
	if p <= 0 || !qelib.Alive(p) {
		return true
	}
	// Field 5 (optional) is the owner's recorded start-time: a live
	// pid whose start-time changed was recycled and cannot hold the
	// lease (QE fingerprint parity with the VM lock owner record).
	if len(f) >= 5 && f[4] != "" && f[4] != "-" {
		if st := procStartTime(p); st != "" && st != f[4] {
			return true
		}
	}
	return false
}

func lock(reg string) func() {
	lk := reg + ".lock"
	for i := 0; i < 50; i++ {
		if os.Mkdir(lk, 0o700) == nil {
			// A lock without its pid file looks ownerless to the next
			// contender — release and retry rather than hold a lock
			// that reads as stale.
			if err := os.WriteFile(filepath.Join(lk, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
				os.RemoveAll(lk)
				continue
			}
			return func() { os.RemoveAll(lk) }
		}
		if b, err := os.ReadFile(filepath.Join(lk, "pid")); err == nil && stale(string(b)) {
			os.RemoveAll(lk)
			continue
		}
		time.Sleep(100 * time.Millisecond)
	}
	die("LOCK_BUSY", "could not acquire port registry lock")
	return nil
}

func main() { os.Exit(run()) }

func run() int {
	os.Args = qelib.NormArgs(os.Args)
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: quickemu-ports <reserve|release|reserve-range|release-range|list|check|find> --registry <dir> [--port N] [--pid P] [--instance I] [--lo N --hi N] [--start-time S]")
		return 2
	}
	sub := os.Args[1]
	var reg, port, pidS, inst, proto, bind, lease, startTime, note string
	var lo, hi int
	strFlags := map[string]*string{
		"--registry": &reg, "--port": &port, "--pid": &pidS,
		"--instance": &inst, "--proto": &proto, "--bind": &bind,
		"--lease": &lease, "--start-time": &startTime, "--note": &note,
	}
	intFlags := map[string]*int{"--lo": &lo, "--hi": &hi}
	for i := 2; i+1 < len(os.Args); i += 2 {
		if p, ok := strFlags[os.Args[i]]; ok {
			*p = os.Args[i+1]
		} else if p, ok := intFlags[os.Args[i]]; ok {
			*p, _ = strconv.Atoi(os.Args[i+1])
		}
	}
	if reg == "" {
		return die("BAD_ARGS", "--registry required")
	}
	os.MkdirAll(reg, 0o700)
	unlock := lock(reg)
	defer unlock()

	// prune stale reservations first
	ents, _ := os.ReadDir(reg)
	pruneStale(reg, ents)

	// --port is joined into a registry path — only a real TCP/UDP port
	// number is a legal reservation key (no traversal, no junk names).
	if port != "" && !portOK(port) {
		return die("BAD_ARGS", "invalid port "+port)
	}

	switch sub {
	case "reserve":
		return opReserve(reg, port, pidS, inst, lease, startTime)
	case "reserve-range":
		return opReserveRange(reg, lo, hi, inst, note)
	case "release-range":
		return opReleaseRange(reg, lo, hi)
	case "release":
		return opRelease(reg, port)
	case "check":
		return opCheck(port, proto, bind)
	case "find":
		return opFind(reg, bind, proto, lo, hi)
	case "list":
		return opList(reg, ents)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", sub)
		return 2
	}
}

func opReserve(reg, port, pidS, inst, lease, startTime string) int {
	if port == "" || pidS == "" {
		return die("BAD_ARGS", "reserve needs --port and --pid")
	}
	f := filepath.Join(reg, port)
	rec := pidS + " " + strconv.FormatInt(time.Now().Unix(), 10) + " " + inst
	if lease != "" {
		if ls, err := strconv.ParseInt(lease, 10, 64); err == nil && ls > 0 {
			rec += " " + strconv.FormatInt(time.Now().Unix()+ls, 10)
		}
	}
	if startTime != "" {
		// Field 5 needs the lease slot filled — "-" keeps the
		// positional layout when no expiry was requested.
		if len(strings.Fields(rec)) < 4 {
			rec += " -"
		}
		rec += " " + startTime
	}
	// O_EXCL makes the reservation atomic: Stat+WriteFile was a
	// check-then-act race — concurrent reserves all saw "absent" and
	// all wrote (and WriteFile's O_TRUNC would even clobber the
	// winner's record). First creator wins; the rest get EEXIST.
	fh, err := os.OpenFile(f, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return die("PORT_TAKEN", "port "+port+" reserved")
		}
		return die("PORT_PERSIST", err.Error())
	}
	if _, err := fh.WriteString(rec); err != nil {
		fh.Close()
		os.Remove(f)
		return die("PORT_PERSIST", err.Error())
	}
	if err := fh.Close(); err != nil {
		os.Remove(f)
		return die("PORT_PERSIST", err.Error())
	}
	return ok(map[string]any{"port": port})
}

func opRelease(reg, port string) int {
	os.Remove(filepath.Join(reg, port))
	return ok(map[string]any{"port": port})
}

func opCheck(port, proto, bind string) int {
	if port == "" {
		return die("BAD_ARGS", "check needs --port")
	}
	if proto == "" {
		proto = "tcp"
	}
	if bind == "" {
		bind = ":"
	}
	addr := bind + port
	var err error
	if proto == "udp" {
		var pc net.PacketConn
		pc, err = net.ListenPacket("udp", addr)
		if err == nil {
			pc.Close()
		}
	} else {
		var ln net.Listener
		ln, err = net.Listen("tcp", addr)
		if err == nil {
			ln.Close()
		}
	}
	if err != nil {
		return die("PORT_BOUND", err.Error())
	}
	return ok(map[string]any{"port": port, "proto": proto, "bind": bind, "free": true})
}

func opFind(reg, bind, proto string, lo, hi int) int {
	if lo < 1 || hi > 65535 || lo > hi {
		return die("BAD_ARGS", "find needs --lo/--hi as a valid port range")
	}
	rs := readRanges(reg)
	for p := lo; p <= hi; p++ {
		if portInRanges(rs, p) {
			continue
		}
		f := filepath.Join(reg, strconv.Itoa(p))
		if _, err := os.Stat(f); err == nil {
			continue
		}
		if proto == "" {
			proto = "tcp"
		}
		b := bind
		if b == "" {
			b = ":"
		}
		free := false
		if proto == "udp" {
			pc, err := net.ListenPacket("udp", b+strconv.Itoa(p))
			if err == nil {
				pc.Close()
				free = true
			}
		} else {
			ln, err := net.Listen("tcp", b+strconv.Itoa(p))
			if err == nil {
				ln.Close()
				free = true
			}
		}
		if !free {
			continue
		}
		fmt.Println(p)
		return 0
	}
	return die("PORT_RANGE_EXHAUSTED", "no free port")
}

func opList(reg string, ents []os.DirEntry) int {
	parts := []map[string]any{}
	for _, e := range ents {
		if b, err := os.ReadFile(filepath.Join(reg, e.Name())); err == nil && isNum(e.Name()) {
			parts = append(parts, map[string]any{
				"port": e.Name(), "owner": strings.TrimSpace(string(b))})
		}
	}
	ranges := []map[string]any{}
	for _, r := range readRanges(reg) {
		row := map[string]any{"lo": r.Lo, "hi": r.Hi, "owner": r.Owner}
		if r.Note != "" {
			row["note"] = r.Note
		}
		ranges = append(ranges, row)
	}
	return ok(map[string]any{"reservations": parts, "ranges": ranges})
}

func isNum(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil
}

func portOK(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

// pruneStale removes reservation files whose owner fingerprint is
// stale — lock/num-vs-.port filtering mirrors the original sweep.
func pruneStale(reg string, ents []os.DirEntry) {
	for _, e := range ents {
		if e.IsDir() || e.Name() == "lock" || !strings.HasSuffix(e.Name(), ".port") && !isNum(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(reg, e.Name()))
		if err == nil && stale(string(b)) {
			os.Remove(filepath.Join(reg, e.Name()))
		}
	}
}
