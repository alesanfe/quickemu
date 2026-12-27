package main

// Janitor — a detached watchdog spawned at run start. A runner that
// dies abruptly (SIGKILL, OOM, panic past the recover net) used to
// leave its QEMU alive and state.json frozen at "running": the guest
// kept installing, the pidfile stayed valid and the next resume saw a
// phantom run. The janitor outlives the runner in its own session,
// polls the worker pid and, when it disappears with the run still
// open, kills the run's VMs and closes state.json honestly.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// spawnJanitor launches `quickprovision janitor` in a new session so
// group kills aimed at the runner's tools never reach it, then drops
// the handle — the janitor reaps itself once the worker exits.
func spawnJanitor(artDir, workdir string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "janitor",
		"--rundir", artDir,
		"--workdir", workdir,
		"--watch", strconv.Itoa(os.Getpid()))
	janitorDetach(cmd)
	if f, err := os.OpenFile(filepath.Join(artDir, "janitor.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		cmd.Stdout, cmd.Stderr = f, f
		defer f.Close()
	}
	if err := cmd.Start(); err == nil {
		_ = cmd.Process.Release()
	}
}

// janitorMain is the detached watchdog loop: poll the worker pid, and
// on its death condemn any run still marked "running".
func janitorMain(args []string) int {
	runDir := flag(args, "--rundir", "")
	work := flag(args, "--workdir", "")
	wp, _ := strconv.Atoi(flag(args, "--watch", "0"))
	if runDir == "" || work == "" || wp <= 0 {
		return 2
	}
	for {
		time.Sleep(4 * time.Second)
		if quickprovisionPidAlive(wp) {
			continue
		}
		// Grace window — a healthy runner's exit lands state.json a
		// hair after the pid dies; re-read before condemning it.
		time.Sleep(3 * time.Second)
		var st struct {
			Status    string `json:"status"`
			WorkerPID int    `json:"workerPid"`
			ConfPath  string `json:"confPath"`
			OwnsVM    bool   `json:"ownsVM"`
			DeleteVM  bool   `json:"deleteVM"`
			VMPID     int    `json:"vmPid"`
			VMStart   uint64 `json:"vmStart"`
		}
		b, err := os.ReadFile(filepath.Join(runDir, "state.json"))
		if err != nil || json.Unmarshal(b, &st) != nil || st.Status != "running" {
			return 0
		}
		// Re-ownership guard — a failed run retried within this
		// janitor's poll+grace window rewrites state.json back to
		// "running" under the NEW worker's pid before its install
		// QEMU launches. Without the pid comparison this watchdog
		// reads that fresh state as its own dead worker's and reaps
		// the retry's VM seconds into the install — every rapid
		// retry dies at the dwell floor or with a signal-15 exit.
		// A run naming any other worker belongs to that worker's
		// own janitor; legacy state files without workerPid are
		// also left alone (a leaked QEMU is recoverable, a killed
		// multi-hour install is not).
		if st.WorkerPID != wp {
			return 0
		}
		killed := reapRunVMs(work, st.VMPID, st.VMStart)
		janitorMarkFailed(runDir, fmt.Sprintf(
			"runner pid %d died with run still running — janitor reaped %d VM process(es)",
			wp, killed))
		// A --delete-vm run the runner owned is disposable — finish
		// the teardown the dead runner never reached so the disk
		// doesn't keep a phantom guest. vmDir comes from the run dir
		// itself (<vmDir>/.quickprovision/<runID>): that path shape is
		// proof the dir belongs to this run — parsing the conf for a
		// delete target could name a directory the run never owned.
		if st.DeleteVM && st.OwnsVM {
			art := filepath.Dir(runDir)
			vmDir := filepath.Dir(art)
			if filepath.Base(art) == ".quickprovision" {
				os.RemoveAll(vmDir)
				if st.ConfPath != "" &&
					!strings.HasPrefix(st.ConfPath,
						vmDir+string(os.PathSeparator)) {
					os.Remove(st.ConfPath)
				}
			}
		}
		return 0
	}
}

// reapRunVMs kills every qemu process named by a *.pid file under the
// run workdir. Pid reuse is defended by checking /proc cmdline first —
// an innocent process that recycled the pid is left alone. vmPid and
// vmStart pin the qemu generation the dead run recorded: a pidfile
// naming anything else belongs to a newer overlapping run sharing the
// vmDir — signalling it would kill the retry's install, so the reap
// skips it (a leaked QEMU is recoverable, a killed install is not).
// Runs that never recorded a generation reap nothing: they either
// died before launching or before the first post-launch state save,
// and the wrong-kill risk outweighs the leak.
func reapRunVMs(workdir string, vmPid int, vmStart uint64) int {
	if vmPid <= 0 || vmStart == 0 {
		return 0
	}
	killed := 0
	_ = filepath.Walk(workdir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(info.Name(), ".pid") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 1 {
			return nil
		}
		if pid != vmPid || qemuStartTime(pid) != vmStart {
			return nil
		}
		cl, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if !strings.Contains(string(cl), "qemu") {
			return nil
		}
		p, err := os.FindProcess(pid)
		if err != nil {
			return nil
		}
		_ = p.Signal(syscall.SIGTERM)
		time.Sleep(2 * time.Second)
		if _, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
			_ = p.Signal(syscall.SIGKILL)
		}
		killed++
		return nil
	})
	return killed
}

// janitorMarkFailed closes state.json as failed and appends a
// run.failed event so `status`/`list` and the e2e step contract see
// the real end instead of an eternally-running phantom.
func janitorMarkFailed(runDir, why string) {
	sf := filepath.Join(runDir, "state.json")
	if b, err := os.ReadFile(sf); err == nil {
		var st map[string]any
		if json.Unmarshal(b, &st) == nil && st["status"] == "running" {
			st["status"] = "failed"
			st["lastError"] = why
			if nb, err := json.MarshalIndent(st, "", "  "); err == nil {
				_ = os.WriteFile(sf, nb, 0o600)
			}
		}
	}
	ev := map[string]any{
		"ts":    time.Now().UTC().Format(time.RFC3339),
		"event": "run.failed",
		"level": "error",
		"data": map[string]any{
			"step":   "janitor",
			"code":   "RUNNER_DIED",
			"error":  why,
			"source": "janitor",
		},
	}
	if b, err := json.Marshal(ev); err == nil {
		if f, err := os.OpenFile(filepath.Join(runDir, "events.jsonl"),
			os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}
	}
}
