// quickemu-proc: ADR-0001 phase 2. Verifies process identity against
// /proc (starttime, uid, exe basename) so a reused PID is never
// signalled by mistake. JSON envelope on stdout.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/prometheus/procfs"
	"github.com/shirou/gopsutil/v4/process"

	"github.com/alesanfe/quickemu/tools/qelib"
)

const version = "0.1.0"

func emit(ok bool, data any, err string) int {
	errs := []qelib.QEError{}
	if err != "" {
		errs = []qelib.QEError{{Code: "VERIFY_FAILED", Message: err,
			Severity: "error", Retryable: false}}
	}
	qelib.Emit("proc.verify", "quickemu-proc/"+version, ok, data, errs)
	if !ok {
		return 1
	}
	return 0
}

// verify --pid P [--start-time S] [--uid U] [--exe name]
//
//	[--exe-path abs] [--args-hash sha256:hex]
func main() { os.Exit(run()) }

func run() int {
	os.Args = qelib.NormArgs(os.Args)
	if len(os.Args) < 2 || os.Args[1] != "verify" {
		fmt.Fprintln(os.Stderr, "usage: quickemu-proc verify --pid P [--start-time S] [--uid U] [--exe name] [--exe-path abs] [--args-hash sha256:hex]")
		return 2
	}
	var pid, wantStart, wantUID int
	var wantExe, wantComm, wantExePath, wantArgsHash string
	strFlags := map[string]*string{
		"--comm": &wantComm, "--exe": &wantExe,
		"--exe-path": &wantExePath, "--args-hash": &wantArgsHash,
	}
	intFlags := map[string]*int{
		"--pid": &pid, "--start-time": &wantStart, "--uid": &wantUID,
	}
	for i := 2; i+1 < len(os.Args); i += 2 {
		if p, ok := strFlags[os.Args[i]]; ok {
			*p = os.Args[i+1]
		} else if p, ok := intFlags[os.Args[i]]; ok {
			*p, _ = strconv.Atoi(os.Args[i+1])
		}
	}
	if pid <= 0 {
		return emit(false, nil, "PID_INVALID")
	}
	data := map[string]any{"pid": pid}
	// 1) alive — EPERM-aware: a foreign-owned process is alive, not dead.
	if !qelib.Alive(pid) {
		return emit(false, data, "PROCESS_DEAD")
	}
	// 2) uid from /proc/<pid>/status
	if code := checkUID(pid, wantUID, data); code != "" {
		return emit(false, data, code)
	}
	// 3) starttime: procfs parses /proc/<pid>/stat correctly even when
	// comm contains ')' or spaces (the manual-offset path was fragile);
	// gopsutil gives a portable fallback for non-Linux.
	if code := checkStartTime(pid, wantStart, data); code != "" {
		return emit(false, data, code)
	}
	// 4) comm (process name as the kernel reports it — matches
	// runtime.json "comm" expectations, including qemu* prefixes)
	if code := checkComm(pid, wantComm, data); code != "" {
		return emit(false, data, code)
	}
	// 5) exe basename
	if code := checkExe(pid, wantExe, data); code != "" {
		return emit(false, data, code)
	}
	// 6) exe real path (QE fingerprint): the full readlink target must
	// equal the recorded path — a " (deleted)" link means the binary
	// was unlinked/replaced after exec and is an automatic mismatch.
	if code := checkExePath(pid, wantExePath, data); code != "" {
		return emit(false, data, code)
	}
	// 7) args hash (QE fingerprint): sha256 of the RAW cmdline bytes —
	// any argv drift flips it, so a recycled pid running different
	// args can never pass as the recorded process.
	if code := checkArgsHash(pid, wantArgsHash, data); code != "" {
		return emit(false, data, code)
	}
	return emit(true, data, "")
}

// checkUID compares the process UID against wantUID — procfs on
// Linux, gopsutil where procfs does not exist.
func checkUID(pid, wantUID int, data map[string]any) string {
	if wantUID <= 0 {
		return ""
	}
	uid, ok := procUID(pid)
	if !ok {
		return "PROC_UNREADABLE"
	}
	if uid != wantUID {
		data["uid"] = uid
		return "UID_MISMATCH"
	}
	return ""
}

func procUID(pid int) (int, bool) {
	if st, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		uid := -1
		for _, l := range strings.Split(string(st), "\n") {
			if f := strings.Fields(l); len(f) > 1 && f[0] == "Uid:" {
				fmt.Sscanf(f[1], "%d", &uid)
			}
		}
		if uid >= 0 {
			return uid, true
		}
	}
	if pr, err := process.NewProcess(int32(pid)); err == nil {
		if uids, err := pr.Uids(); err == nil && len(uids) > 0 {
			return int(uids[0]), true
		}
	}
	return -1, false
}

// checkStartTime compares procfs (or gopsutil-fallback) starttime.
func checkStartTime(pid, wantStart int, data map[string]any) string {
	if wantStart <= 0 {
		return ""
	}
	var st int64
	if p, err := procfs.NewProc(pid); err == nil {
		if stat, err := p.Stat(); err == nil {
			st = int64(stat.Starttime)
		}
	}
	if st == 0 {
		if pr, err := process.NewProcess(int32(pid)); err == nil {
			if ms, err := pr.CreateTime(); err == nil {
				st = ms / 1000 // portable path: seconds-resolution epoch
				data["startTimeSource"] = "gopsutil"
			}
		}
	}
	data["startTime"] = st
	if st != 0 && st != int64(wantStart) {
		return "STARTTIME_MISMATCH"
	}
	return ""
}

// checkComm compares the kernel-reported process name.
func checkComm(pid int, wantComm string, data map[string]any) string {
	if wantComm == "" {
		return ""
	}
	comm := ""
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); err == nil {
		comm = strings.TrimSpace(string(b))
	} else if pr, err := process.NewProcess(int32(pid)); err == nil {
		if name, err := pr.Name(); err == nil {
			comm = name
		}
	}
	data["comm"] = comm
	if comm != wantComm && !strings.HasPrefix(comm, wantComm[:min(len(wantComm), 15)]) &&
		!strings.HasPrefix(comm, "qemu") {
		return "COMM_MISMATCH"
	}
	return ""
}

// checkExe compares the exe link's basename.
func checkExe(pid int, wantExe string, data map[string]any) string {
	if wantExe == "" {
		return ""
	}
	ex, ok := procExePath(pid)
	if !ok {
		return "EXE_UNREADABLE"
	}
	base := ex[strings.LastIndex(ex, "/")+1:]
	data["exe"] = base
	if !strings.Contains(base, wantExe) {
		return "EXE_MISMATCH"
	}
	return ""
}

// checkExePath compares the full exe readlink target (QE fingerprint).
func checkExePath(pid int, wantExePath string, data map[string]any) string {
	if wantExePath == "" {
		return ""
	}
	ex, ok := procExePath(pid)
	if !ok {
		return "EXE_UNREADABLE"
	}
	if strings.HasSuffix(ex, " (deleted)") {
		data["exe"] = strings.TrimSuffix(ex, " (deleted)")
		return "EXE_DELETED"
	}
	data["exe"] = ex
	if ex != wantExePath {
		return "EXE_MISMATCH"
	}
	return ""
}

func procExePath(pid int) (string, bool) {
	if ex, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
		return ex, true
	}
	if pr, err := process.NewProcess(int32(pid)); err == nil {
		if ex, err := pr.Exe(); err == nil && ex != "" {
			return ex, true
		}
	}
	return "", false
}

// checkArgsHash compares sha256 of the RAW cmdline (QE fingerprint).
func checkArgsHash(pid int, wantArgsHash string, data map[string]any) string {
	if wantArgsHash == "" {
		return ""
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || len(raw) == 0 {
		return "ARGS_UNREADABLE"
	}
	sum := sha256.Sum256(raw)
	got := "sha256:" + hex.EncodeToString(sum[:])
	data["argsHash"] = got
	if got != wantArgsHash {
		return "ARGS_MISMATCH"
	}
	return ""
}
