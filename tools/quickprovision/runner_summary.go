package main

// runner_summary.go — N-001: every run ends with run-summary.json in
// its artifact dir, on PASS and FAIL paths alike. The summary is the
// machine-readable unit campaigns aggregate: identity, resolution,
// result classification, level reached, timings and evidence — never
// an ambiguous "running" left for a reconciler to guess.

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// stepLevel maps the deepest completed step to its L0-L10 level —
// level is earned by evidence produced, not by steps scheduled.
var stepLevel = map[string]qelib.ValidationLevel{
	"resolve":          qelib.LevelResolved,
	"acquire-image":    qelib.LevelAcquirable,
	"prepare":          qelib.LevelPlannable,
	"launch":           qelib.LevelLaunchable,
	"launch-install":   qelib.LevelLaunchable,
	"await-install":    qelib.LevelInstallCompleted,
	"reconfigure":      qelib.LevelInstallCompleted,
	"launch-installed": qelib.LevelCleanReboot,
	"wait-ssh":         qelib.LevelGuestOperational,
	"provision":        qelib.LevelGuestOperational,
	"verify":           qelib.LevelGuestOperational,
	"guest-reboot":     qelib.LevelCleanReboot,
	"await-reboot":     qelib.LevelCleanReboot,
	"verify-post":      qelib.LevelGuestOperational,
	"shutdown":         qelib.LevelGuestOperational,
	"seal":             qelib.LevelGuestOperational,
}

// writeRunSummary writes run-summary.json — the terminal record of
// what this run proved. status is a qelib.TerminalStatus value.
func (r *runCtx) writeRunSummary(status qelib.TerminalStatus, steps []string, completed int) {
	if r.artDir == "" {
		return
	}
	level := qelib.LevelDeclared
	for i := 0; i < completed && i < len(steps); i++ {
		if l, ok := stepLevel[steps[i]]; ok && l > level {
			level = l
		}
	}
	catSHA := ""
	if b, err := os.ReadFile(filepath.Join(
		filepath.Dir(r.confPath), "..", "..", "catalog", "data", "catalog.json")); err == nil {
		catSHA = fmt.Sprintf("%x", sha256.Sum256(b))[:16]
	}
	sum := map[string]any{
		"schema":           "run-summary/v1",
		"runId":            r.runID,
		"vm":               r.vmName,
		"vmDir":            r.vmDir,
		"os":               r.p.System.OS,
		"provider":         r.prov.id(),
		"requestedRelease": r.p.System.Release,
		"requestedEdition": r.p.System.Edition,
		"resolvedRelease":  r.resolvedRelease,
		"resolvedEdition":  r.resolvedEdition,
		"resolvedArch":     r.resolvedArch,
		"status":           string(status),
		"failureClass":     string(status.Class()),
		"level":            level.String(),
		"levelRank":        int(level),
		"stepsCompleted":   completed,
		"stepsTotal":       len(steps),
		"failedStep":       r.curStep,
		"lastError":        r.lastErr,
		"profileHash":      r.profileHash,
		"origin":           r.origin,
		"catalogSHA256":    catSHA,
		"host": map[string]any{
			"os": runtime.GOOS, "arch": runtime.GOARCH,
		},
		"timestamps": map[string]any{
			"createdAt":   r.createdAt.Format(time.RFC3339),
			"finishedAt":  time.Now().Format(time.RFC3339),
			"durationSec": int(time.Since(r.createdAt).Seconds()),
		},
		"artifactsDir": r.artDir,
	}
	// Screen evidence: boot-evidence.json / desktop-evidence.json may
	// already hold framebuffer stats — surface drawn flags so a
	// campaign sees "reached a drawn UI" without opening PPMs.
	for _, pair := range [][2]string{
		{"boot-evidence.json", "bootScreenDrawn"},
		{"final-evidence.json", "finalScreenDrawn"},
	} {
		if b, err := os.ReadFile(filepath.Join(r.artDir, pair[0])); err == nil {
			var doc struct {
				Screen struct {
					Drawn bool `json:"drawn"`
				} `json:"screen"`
			}
			if json.Unmarshal(b, &doc) == nil {
				sum[pair[1]] = doc.Screen.Drawn
			}
		}
	}
	// Guest-stack evidence: QGA ping + virtio census — "the VM's
	// acceleration providers loaded" in machine-readable form.
	if b, err := os.ReadFile(filepath.Join(r.artDir,
		"guest-evidence.json")); err == nil {
		var ge map[string]any
		if json.Unmarshal(b, &ge) == nil {
			sum["guestAgent"] = ge["guestAgent"]
			sum["virtioPci"] = ge["virtioPci"]
			sum["virtioSysfs"] = ge["virtioSysfs"]
			sum["osExpected"] = ge["osExpected"]
			sum["osObserved"] = ge["osObserved"]
			sum["osMatch"] = ge["osMatch"]
			sum["guestAddrs"] = ge["guestAddrs"]
			sum["clockSkewSec"] = ge["clockSkewSec"]
			if ec, ok := ge["envChecks"].(map[string]any); ok {
				sum["envChecks"] = map[string]any{
					"channel": ec["channel"], "family": ec["family"],
					"total": ec["total"], "pass": ec["pass"],
					"fail": ec["fail"], "skip": ec["skip"],
					"planned": ec["planned"], "complete": ec["complete"],
					"status": ec["status"], "notExecuted": ec["notExecuted"],
					"duplicates": ec["duplicates"], "unexpected": ec["unexpected"],
					"errors": ec["errors"],
				}
				sum["envCheckFailures"] = ec["failures"]
			}
			for k, v := range ge {
				if strings.HasPrefix(k, "health_") {
					sum[k] = v
				}
			}
		}
	}
	b, err := json.MarshalIndent(sum, "", "  ")
	if err == nil {
		_ = os.WriteFile(filepath.Join(r.artDir, "run-summary.json"),
			b, 0o644)
	}
}

// failStatus maps (phase, fail-code) to the terminal classification a
// campaign aggregates — the phase tells WHERE it died, the code tells
// WHY; together they pick one member of the closed TerminalStatus set.
func failStatus(phase, code string) qelib.TerminalStatus {
	if code == "CANCELLED" {
		return qelib.StatusCancelled
	}
	switch phase {
	case "resolve":
		return qelib.StatusFailCatalog
	case "acquire-image":
		return qelib.StatusFailDownload
	case "prepare":
		return qelib.StatusFailProvider
	case "launch", "launch-install", "launch-installed":
		return qelib.StatusFailHost
	case "await-install", "reconfigure", "guest-reboot",
		"await-reboot", "wait-ssh", "provision", "verify",
		"verify-post":
		return qelib.StatusFailGuest
	default:
		return qelib.StatusFailProvider
	}
}
