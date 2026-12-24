package main

// ranges.go — QE-256: the reserve-range/release-range ops. The file
// format and parsing live in qelib (quickemu-launch reads the same
// file to skip reserved intervals); this file is only the verb
// orchestration over the registry lock main() already holds.

import (
	"fmt"
	"sort"

	"github.com/alesanfe/quickemu/tools/qelib"
)

type PortRange = qelib.PortRange

var (
	parseRangesLine   = qelib.ParsePortRangesLine
	renderRangesLine  = qelib.RenderPortRangesLine
	readRanges        = qelib.ReadPortRanges
	writeRanges       = qelib.WritePortRanges
	rangesOverlap     = qelib.PortRangesOverlap
	portInRanges      = qelib.PortInRanges
)

func opReserveRange(reg string, lo, hi int, owner, note string) int {
	if lo < 1 || hi > 65535 || lo > hi || lo == 0 || hi == 0 {
		return die("BAD_ARGS", "reserve-range needs --lo/--hi as a valid port range inside 1-65535")
	}
	if owner == "" {
		return die("BAD_ARGS", "reserve-range needs --instance <owner-name>")
	}
	nr := PortRange{Lo: lo, Hi: hi, Owner: owner, Note: note}
	rs := readRanges(reg)
	for _, ex := range rs {
		if rangesOverlap(ex, nr) {
			return die("RANGE_TAKEN", fmt.Sprintf("range %d-%d overlaps reserved %d-%d (%s)", lo, hi, ex.Lo, ex.Hi, ex.Owner))
		}
	}
	rs = append(rs, nr)
	sort.Slice(rs, func(i, j int) bool { return rs[i].Lo < rs[j].Lo })
	if err := writeRanges(reg, rs); err != nil {
		return die("WRITE_FAILED", err.Error())
	}
	return ok(map[string]any{"reserved": map[string]any{"lo": lo, "hi": hi, "owner": owner}})
}

func opReleaseRange(reg string, lo, hi int) int {
	if lo == 0 || hi == 0 {
		return die("BAD_ARGS", "release-range needs --lo/--hi of the exact reserved range")
	}
	rs := readRanges(reg)
	out := make([]PortRange, 0, len(rs))
	found := false
	for _, r := range rs {
		if r.Lo == lo && r.Hi == hi {
			found = true
			continue
		}
		out = append(out, r)
	}
	if !found {
		return die("RANGE_NOT_FOUND", fmt.Sprintf("no reserved range exactly %d-%d", lo, hi))
	}
	if err := writeRanges(reg, out); err != nil {
		return die("WRITE_FAILED", err.Error())
	}
	return ok(map[string]any{"released": map[string]any{"lo": lo, "hi": hi}})
}
