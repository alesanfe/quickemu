package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ops_guard.go: admission control + retention — exclusive-type
// conflicts, active scan, ageing and the prune sweep.

func globVM(dir, pat string) []string {
	ents, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), pat))
	return ents
}

// isWorker: pid ownership proof for cancel — the process must carry
// the ops tree (a --vmdir/vm path argument) or run a quickemu*/
// quickget* binary. Unreadable cmdline (foreign user, kernel thread,
// non-linux) proves nothing, so the pid is not a worker.
func isWorker(pid int, dir string) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || len(b) == 0 {
		return false
	}
	argv := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	if len(argv) == 0 {
		return false
	}
	if base := filepath.Base(argv[0]); strings.HasPrefix(base, "quickemu") || strings.HasPrefix(base, "quickget") {
		return true
	}
	// Abs first: a relative dir degenerates the contains check
	// (vmdir "." would match nearly any argument).
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	vmdir := filepath.Dir(abs)
	// Path-boundary match: vmdir "/vms/myvm" must not match a sibling
	// worker's "/vms/myvm2/disk.qcow2" argument.
	mentions := func(a, d string) bool {
		return a == d || strings.HasPrefix(a, d+"/") ||
			strings.HasSuffix(a, "="+d) || strings.Contains(a, "="+d+"/")
	}
	for _, a := range argv[1:] {
		if mentions(a, vmdir) || mentions(a, abs) {
			return true
		}
	}
	return false
}

func flag(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

// envOr: flag value wins over env, env over "" — the layered config
// QE_OPS_* knobs use.
func envOr(env, v string) string {
	if v != "" {
		return v
	}
	return os.Getenv(env)
}

// exclusiveOpType: op types that must serialize against EVERY other
// active op on the same VM — a delete racing an export corrupts both
// sides. Non-exclusive types only conflict with exclusive ones.
func exclusiveOpType(t string) bool {
	switch t {
	case "delete", "import", "export", "clone", "linked-clone",
		"rename", "move", "start", "stop", "kill",
		"snapshot-apply", "snapshot-create", "snapshot-delete",
		"backup", "backup-restore", "compact", "resize":
		return true
	}
	return false
}

// activeOps lists the non-terminal ops of a VM (empty vm matches all).
// Unparseable files are skipped, never trusted.
func activeOps(dir, vm string) []*Op {
	out := []*Op{}
	ents, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, e := range ents {
		b, err := os.ReadFile(e)
		if err != nil {
			continue
		}
		var o Op
		if json.Unmarshal(b, &o) != nil {
			continue
		}
		if vm != "" && o.VM != vm {
			continue
		}
		switch o.State {
		case "queued", "running", "cancelRequested":
			out = append(out, &o)
		}
	}
	return out
}

// admitNewOp: QE-004 admission control — a per-VM concurrency cap
// (flag --max, else QE_OPS_MAX_CONCURRENT) plus incompatible-type
// serialization: an exclusive-type op coexists with nothing, a
// non-exclusive op only refuses exclusive holders.
func admitNewOp(dir, vm, typ string, maxOps int) {
	act := activeOps(dir, vm)
	if maxOps <= 0 {
		fmt.Sscanf(os.Getenv("QE_OPS_MAX_CONCURRENT"), "%d", &maxOps)
	}
	if maxOps > 0 && len(act) >= maxOps {
		die("OPS_LIMIT", fmt.Sprintf(
			"too many concurrent operations on %s (%d/%d)", vm, len(act), maxOps))
	}
	for _, o := range act {
		if exclusiveOpType(o.Type) || exclusiveOpType(typ) {
			die("OP_CONFLICT", fmt.Sprintf(
				"operation %s (%s) already active on %s", o.OperationID, o.Type, vm))
		}
	}
}

// opAge: when an op file claims it started — StartedAt first, file
// mtime as fallback (hand-planted journals often lack the field).
func opAge(e string) time.Time {
	var o Op
	if b, err := os.ReadFile(e); err == nil && json.Unmarshal(b, &o) == nil {
		if t, perr := time.Parse(time.RFC3339, o.StartedAt); perr == nil {
			return t
		}
	}
	if st, err := os.Stat(e); err == nil {
		return st.ModTime()
	}
	return time.Now()
}

// pruneOps enforces the retention policy: entries older than `days`
// go first, then the journal is bounded to the newest `keep` files
// (keep<0 disables the count bound). Returns the removed count.
func pruneOps(dir string, keep, days int) int {
	ents, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	pruned := 0
	var rest []string
	if days > 0 {
		cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
		for _, e := range ents {
			if opAge(e).Before(cutoff) {
				if os.Remove(e) == nil {
					pruned++
				}
			} else {
				rest = append(rest, e)
			}
		}
	} else {
		rest = ents
	}
	slices.Sort(rest)
	for i := 0; keep >= 0 && i < len(rest)-keep; i++ {
		if os.Remove(rest[i]) == nil {
			pruned++
		}
	}
	return pruned
}

// retentionSweep: env-driven auto-retention after `new` — QE_OPS_KEEP
// bounds the journal length, QE_OPS_DAYS bounds entry age. Silent:
// retention never breaks the caller's op.
func retentionSweep(dir string) {
	kd, dd := os.Getenv("QE_OPS_KEEP"), os.Getenv("QE_OPS_DAYS")
	if kd == "" && dd == "" {
		return
	}
	keep := -1
	fmt.Sscanf(kd, "%d", &keep)
	days := 0
	fmt.Sscanf(dd, "%d", &days)
	pruneOps(dir, keep, days)
}
