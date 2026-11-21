package main

// registry.go — per-network state under
// $XDG_DATA_HOME/quickemu/nets/<name>.json plus the live registry
// listing. Rows self-prune like vms.json: a record whose holder pid
// is dead is terminal garbage, dropped on the next read.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

type netState struct {
	Name    string `json:"name"`
	Pid     int    `json:"pid"`    // agent (netns holder) pid
	Subnet  string `json:"subnet"` // "10.99.0.0/24"
	Gateway string `json:"gateway"`
	Bridge  string `json:"bridge"` // qebr<hash>
	Created string `json:"createdAt"`
	DHCP    bool   `json:"dhcp"`
}

func netsDir() string {
	return filepath.Join(qelib.XDGData(), "quickemu", "nets")
}

func statePath(name string) string {
	return filepath.Join(netsDir(), name+".json")
}

func writeState(s *netState) error {
	// 0700: the dir holds the control socket, which accepts `exec`
	// (a shell as this uid) — it must not be reachable by other
	// local users regardless of umask. Chmod pins pre-existing dirs
	// created at the old 0755.
	if err := os.MkdirAll(netsDir(), 0o700); err != nil {
		return err
	}
	_ = os.Chmod(netsDir(), 0o700)
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := statePath(s.Name) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, statePath(s.Name))
}

// readState loads a net's record; a record whose agent is dead is
// stale — the netns died with it — so it is removed and reported as
// absent.
func readState(name string) (*netState, error) {
	b, err := os.ReadFile(statePath(name))
	if err != nil {
		return nil, err
	}
	var s netState
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	if !qelib.Alive(s.Pid) {
		os.Remove(statePath(name))
		return nil, fmt.Errorf("net %s holder %d is dead", name, s.Pid)
	}
	return &s, nil
}

func listNets() []*netState {
	ents, _ := filepath.Glob(filepath.Join(netsDir(), "*.json"))
	out := []*netState{}
	for _, e := range ents {
		var s netState
		if b, err := os.ReadFile(e); err == nil &&
			json.Unmarshal(b, &s) == nil {
			if !qelib.Alive(s.Pid) {
				os.Remove(e)
				continue
			}
			out = append(out, &s)
		}
	}
	return out
}

func newState(name, subnet, gw, bridge string, dhcp bool) *netState {
	return &netState{
		Name: name, Pid: 0, Subnet: subnet, Gateway: gw,
		Bridge: bridge, Created: time.Now().UTC().Format(time.RFC3339),
		DHCP: dhcp,
	}
}
