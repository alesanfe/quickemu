// endpoints.go: the QE-080–083 surface — host/vm stats, the ops
// journal view, per-VM events and the capabilities record. Everything
// here is read-only except DELETE /v1/ops/<id> — operation control,
// not a VM mutation: it proxies the same cancel verb the CLI exposes
// and needs neither locks nor the state machine. VM mutations stay
// behind /v1/vm-cmd (the CLI boundary enforces both).
package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// handleStats: GET /v1/stats — host-side structured stats (QE-083).
func handleStats(w http.ResponseWriter, _ *http.Request) {
	write(w, 200, map[string]any{"data": hostStats()})
}

// handleCapabilities: GET /v1/capabilities — QE-082. Consumers
// negotiate on this, never on version-string comparisons.
func handleCapabilities(w http.ResponseWriter, _ *http.Request) {
	write(w, 200, map[string]any{"data": map[string]any{
		"api":     "v1",
		"backend": "quickemu-api/" + qelib.QEVersion,
		// QE-023/024: client-compat negotiation data. schemaVersion is the
		// envelope contract (schemas/v1/response.schema.json const) — a
		// client compares equality, never inequality semantics; the backend
		// version carries semver for feature-era comparisons only as a
		// last resort (the endpoints/commands lists are the real surface).
		"schemaVersion": 1,
		"commands": []string{
			"start", "stop", "shutdown", "pause", "resume", "kill", "reset",
		},
		"endpoints": []string{
			"/v1/vms", "/v1/vm/{name}/state", "/v1/vm/{name}/ops",
			"/v1/vm/{name}/stats", "/v1/vm/{name}/events",
			"/v1/vm-cmd/{name}", "/v1/batch", "/v1/stats", "/v1/ops", "/v1/ops/{id}",
			"/v1/capabilities", "/v1/health", "/v1/openapi.json",
		},
		"experimental": []string{"stats", "events"},
		"queries": map[string]any{
			"pagination": []string{"limit", "offset"},
			"vmFilters":  []string{"state", "os", "guest_os", "location"},
		},
	}})
}

// handleOps: GET /v1/ops — the cross-VM operation journal (QE-080).
func handleOps(w http.ResponseWriter, r *http.Request) {
	ops := allOps()
	out := make([]*opRec, 0, len(ops))
	out = append(out, ops...)
	data := map[string]any{"operations": out}
	q := r.URL.Query()
	if queryActive(q, "limit", "offset") {
		page, err := parsePageParams(q)
		if err != nil {
			writeInvalidArgument(w, err.Error())
			return
		}
		out, pagination := paginateSlice(out, page)
		data["operations"] = out
		data["pagination"] = pagination
	}
	write(w, 200, map[string]any{"data": data})
}

// handleOpByID: GET /v1/ops/<id> — one operation's record.
// DELETE /v1/ops/<id> — cancel it: same uniform cancellation the CLI
// exposes, proxied to the quickemu-ops binary (the ownership proof and
// the SIGTERM to the registered worker pid live there — reimplementing
// either here would drift). Operation control is not a VM mutation, so
// it does not go through /v1/vm-cmd: no lock or state machine applies.
func handleOpByID(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/ops/")
	if badOpID(id) {
		write(w, 400, map[string]any{"errors": []any{map[string]any{"code": "INVALID_ARGUMENT"}}})
		return
	}
	o := findOp(id)
	if o == nil {
		write(w, 404, map[string]any{"errors": []any{map[string]any{"code": "NOT_FOUND"}}})
		return
	}
	switch r.Method {
	case "GET", "":
		write(w, 200, map[string]any{"data": o})
	case "DELETE":
		handleOpCancel(w, o)
	default:
		write(w, 405, map[string]any{"errors": []any{map[string]any{"code": "METHOD_NOT_ALLOWED"}}})
	}
}

// handleOpCancel runs the cancel verb against the operation's own
// journal dir. A terminal op is a conflict, not an error — the user
// asked for a state the operation is already past.
func handleOpCancel(w http.ResponseWriter, o *opRec) {
	if !opActive(o.State) {
		write(w, 409, map[string]any{"errors": []any{map[string]any{
			"code": "OP_FINISHED", "message": "operation already finished (" + o.State + ")"}}})
		return
	}
	// <vmdir>/ops/<id>.json — the journal dir is the vmdir two levels up.
	vmdir := filepath.Dir(filepath.Dir(o.File))
	out, err := runCmd("quickemu-ops", "cancel", "--vmdir", vmdir, "--id", o.OperationID)
	if err != nil {
		write(w, 500, map[string]any{"errors": []any{map[string]any{
			"code": "OP_CANCEL", "message": strings.TrimSpace(out)}}})
		return
	}
	if updated := findOp(o.OperationID); updated != nil {
		write(w, 200, map[string]any{"data": updated})
		return
	}
	write(w, 200, map[string]any{"data": o})
}

// vmStatsHandler: /v1/vm/<n>/stats — the per-VM QE-083 shape. The
// sampler keeps no state across requests: a single sample reports
// rates as deltas-from-zero (consumers wanting rates poll and diff —
// the interval is theirs, not ours).
func vmStatsHandler(w http.ResponseWriter, vm string) {
	dir := vmDirFor(vm)
	ev := probeVM(dir, vm, "")
	write(w, 200, map[string]any{"data": vmStats(dir, vm, ev, nil, time.Now())})
}

// vmEventsHandler: /v1/vm/<n>/events?since=N — the JSONL event log
// with seq > cursor (QE-081's resume contract; polling, not
// streaming — the unix-socket stream is a later transport).
func vmEventsHandler(w http.ResponseWriter, r *http.Request, vm string) {
	since := int64(0)
	if s := r.URL.Query().Get("since"); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			since = n
		}
	}
	dir := vmDirFor(vm)
	b, err := os.ReadFile(filepath.Join(dir, vm+".events.jsonl"))
	if err != nil {
		write(w, 200, map[string]any{"data": map[string]any{"events": []any{}, "latest": since}})
		return
	}
	evs := []any{}
	latest := since
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var v struct {
			Seq int64 `json:"seq"`
		}
		if json.Unmarshal([]byte(l), &v) != nil || v.Seq <= since {
			continue
		}
		var ev any
		if json.Unmarshal([]byte(l), &ev) == nil {
			evs = append(evs, ev)
			if v.Seq > latest {
				latest = v.Seq
			}
		}
	}
	write(w, 200, map[string]any{"data": map[string]any{"events": evs, "latest": latest}})
}

// handleBatch: POST /v1/batch — QE-020 batch lifecycle operations.
// The API-side orchestrator iterates the same whitelisted per-VM
// engine /v1/vm-cmd proxies to, so every lock, state transition and
// journal entry is exactly the single-VM behavior. Always
// continue-on-error with per-VM results: a batch means "apply to all".
func handleBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		write(w, 405, map[string]any{"errors": []any{map[string]any{"code": "METHOD"}}})
		return
	}
	var req struct {
		Operation string   `json:"operation"`
		VMs       []string `json:"vms"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil ||
		!safeCmds[req.Operation] || len(req.VMs) == 0 || len(req.VMs) > 100 {
		write(w, 400, map[string]any{"errors": []any{map[string]any{"code": "INVALID_ARGUMENT"}}})
		return
	}
	for _, vm := range req.VMs {
		if strings.Contains(vm, "..") || strings.ContainsAny(vm, "/\\") || vm == "" {
			write(w, 400, map[string]any{"errors": []any{map[string]any{"code": "INVALID_ARGUMENT"}}})
			return
		}
	}
	if len(tokens) == 0 { // write endpoints require the token to be configured
		write(w, 403, map[string]any{"errors": []any{map[string]any{"code": "WRITE_DISABLED"}}})
		return
	}
	type row struct {
		VM     string `json:"vm"`
		Output string `json:"output,omitempty"`
		Error  string `json:"error,omitempty"`
	}
	rows := make([]row, 0, len(req.VMs))
	succeeded := 0
	for _, vm := range req.VMs {
		out, err := vmCmd(vm, req.Operation)
		r := row{VM: vm, Output: out}
		if err != nil {
			r.Error = err.Error()
		} else {
			succeeded++
		}
		rows = append(rows, r)
	}
	write(w, 200, map[string]any{"data": map[string]any{
		"operation": req.Operation, "total": len(rows),
		"succeeded": succeeded, "failed": len(rows) - succeeded,
		"results": rows,
	}})
}
