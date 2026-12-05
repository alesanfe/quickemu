package qespec

// e2e_provision_verified.go — the "automation already works" registry.
//
// A provision case that passes its FULL contract (provider, ordered
// steps, verify, run.completed, envChecks acceptance, sealed conf)
// is recorded here so a later campaign can skip it instead of
// re-proving a machine that is already known-good. This is campaign
// metadata, not catalog data: it lives outside the repo tree and is
// keyed by case name (os+release+edition+arch), never committed.
//
//	QESPEC_PROVISION_VERIFIED=<path>   override registry file
//	QESPEC_PROVISION_SKIP_VERIFIED=1   run only cases NOT yet verified
//
// Path resolution: explicit env wins, then $QESPEC_PROVISION_DIR
// (the shared campaign artifacts dir every real run sets), then the
// per-user cache dir so an ad-hoc run still persists without dirtying
// the repo. Marking is best-effort — a registry write failure must
// never fail an otherwise-green case.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// provisionVerifiedEntry is one proven case.
type provisionVerifiedEntry struct {
	OS         string `json:"os,omitempty"`
	VerifiedAt string `json:"verifiedAt"`
	Run        string `json:"run,omitempty"`
}

// provisionVerified is the on-disk registry: case name → entry.
type provisionVerified struct {
	Cases map[string]provisionVerifiedEntry `json:"cases"`
}

var verifiedMu sync.Mutex

// provisionVerifiedPath resolves where the registry lives. See the
// file header for the precedence chain.
func provisionVerifiedPath() string {
	if p := os.Getenv("QESPEC_PROVISION_VERIFIED"); p != "" {
		return p
	}
	if d := os.Getenv("QESPEC_PROVISION_DIR"); d != "" {
		return filepath.Join(d, "provision-verified.json")
	}
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "qespec", "provision-verified.json")
	}
	return filepath.Join(os.TempDir(), "qespec-provision-verified.json")
}

// loadProvisionVerified reads the registry, tolerating a missing or
// corrupt file as "nothing verified yet" — a bad registry must never
// block a campaign, it just means nothing is skipped.
func loadProvisionVerified() provisionVerified {
	v := provisionVerified{Cases: map[string]provisionVerifiedEntry{}}
	b, err := os.ReadFile(provisionVerifiedPath())
	if err != nil {
		return v
	}
	if json.Unmarshal(b, &v) != nil {
		return provisionVerified{Cases: map[string]provisionVerifiedEntry{}}
	}
	if v.Cases == nil {
		v.Cases = map[string]provisionVerifiedEntry{}
	}
	return v
}

// provisionVerifiedNames returns the set of case names already proven —
// consumed by QESPEC_PROVISION_SKIP_VERIFIED to keep only the tail that
// still needs a run.
func provisionVerifiedNames() map[string]bool {
	out := map[string]bool{}
	for n := range loadProvisionVerified().Cases {
		out[n] = true
	}
	return out
}

// markProvisionCaseVerified records a fully-passed case. The write is
// atomic (tmp + rename) so a concurrent campaign reader never observes
// a torn file, and every failure is swallowed — bookkeeping must not
// turn a green case red.
func markProvisionCaseVerified(name, osName string) {
	verifiedMu.Lock()
	defer verifiedMu.Unlock()
	v := loadProvisionVerified()
	v.Cases[name] = provisionVerifiedEntry{
		OS:         osName,
		VerifiedAt: time.Now().UTC().Format(time.RFC3339),
	}
	path := provisionVerifiedPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}
