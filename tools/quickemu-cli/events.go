package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// actEvents: qe_events_read parity — JSONL events with seq > cursor.
// --format json emits the vm.events envelope; text mode keeps the
// historical raw-JSONL stream.
func actEvents() int {
	cur := 0
	fmt.Sscanf(cli.extra["events"], "%d", &cur)
	f := filepath.Join(vmdir(), vmname()+".events.jsonl")
	b, err := os.ReadFile(f)
	if err != nil {
		if cli.outFmt == "json" {
			emitOK("vm.events", map[string]any{"events": []any{}})
		}
		return 0
	}
	events := []any{}
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.Contains(l, `"seq":`) {
			continue
		}
		var e struct {
			Seq int `json:"seq"`
		}
		if json.Unmarshal([]byte(l), &e) == nil && e.Seq > cur {
			if cli.outFmt == "json" {
				var m map[string]any
				if json.Unmarshal([]byte(l), &m) == nil {
					events = append(events, m)
				}
			} else {
				fmt.Println(l)
			}
		}
	}
	if cli.outFmt == "json" {
		emitOK("vm.events", map[string]any{"events": events})
	}
	return 0
}

// qeEvent: append a JSONL event to <vmdir>/<vm>.events.jsonl
// (qe_event parity: seq, ts, event, vm, pid, data) — the shared
// qelib appender keeps quickemu-vm emitting the identical record.
func qeEvent(typ, data string) {
	// Dry-run plans leave no audit trail: nothing happened, so no
	// event did either. Ops still emit their dry plan envelope.
	if cli.dryRunFlag {
		return
	}
	qelib.AppendEvent(vmdir(), vmname(), readPID(), typ, data)
}
