package qelib

// portranges.go — QE-256: the persistent port-range reservation file
// format (<registry>/ranges). Per-port reservations are process-bound
// by design; range reservations are named, pidless, persistent
// intervals allocation must never hand out. The format lives here
// because two modules consume it — quickemu-ports writes it,
// quickemu-launch reads it to skip reserved ports — and the module
// rules make qelib the only sanctioned shared dependency.
//
// Line format: "<lo> <hi> <owner> [note...]" — owner is one field,
// the note keeps the remainder verbatim.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// PortRange is one reserved interval.
type PortRange struct {
	Lo, Hi int
	Owner  string
	Note   string
}

// PortRangesFile locates the ranges file inside a registry dir.
func PortRangesFile(reg string) string { return filepath.Join(reg, "ranges") }

// ParsePortRangesLine parses one ranges-file line.
func ParsePortRangesLine(l string) (PortRange, error) {
	var r PortRange
	f := strings.Fields(l)
	if len(f) < 3 {
		return r, fmt.Errorf("bad ranges line %q", l)
	}
	var err error
	if r.Lo, err = strconv.Atoi(f[0]); err != nil {
		return r, fmt.Errorf("bad ranges line %q", l)
	}
	if r.Hi, err = strconv.Atoi(f[1]); err != nil {
		return r, fmt.Errorf("bad ranges line %q", l)
	}
	if r.Lo < 1 || r.Hi > 65535 || r.Lo > r.Hi {
		return r, fmt.Errorf("range %d-%d outside 1-65535 or inverted", r.Lo, r.Hi)
	}
	r.Owner = f[2]
	if len(f) > 3 {
		r.Note = strings.Join(f[3:], " ")
	}
	return r, nil
}

// RenderPortRangesLine is the exact inverse of ParsePortRangesLine.
func RenderPortRangesLine(r PortRange) string {
	l := fmt.Sprintf("%d %d %s", r.Lo, r.Hi, r.Owner)
	if r.Note != "" {
		l += " " + r.Note
	}
	return l
}

// ReadPortRanges parses the registry's ranges file — a missing file
// is no reservations, not an error.
func ReadPortRanges(reg string) []PortRange {
	b, err := os.ReadFile(PortRangesFile(reg))
	if err != nil {
		return nil
	}
	var out []PortRange
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if r, err := ParsePortRangesLine(l); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// WritePortRanges rewrites the ranges file atomically. Callers hold
// the registry lock. The registry dir is created when missing — the
// atomic rename target must exist inside it.
func WritePortRanges(reg string, rs []PortRange) error {
	if err := os.MkdirAll(reg, 0o700); err != nil {
		return err
	}
	var lines []string
	for _, r := range rs {
		lines = append(lines, RenderPortRangesLine(r))
	}
	body := ""
	if len(lines) > 0 {
		body = strings.Join(lines, "\n") + "\n"
	}
	return AtomicWriteFile(PortRangesFile(reg), []byte(body), 0o600)
}

// PortRangesOverlap: overlapping intervals would make release
// semantics ambiguous, so reservations reject intersections.
func PortRangesOverlap(a, b PortRange) bool {
	return a.Lo <= b.Hi && b.Lo <= a.Hi
}

// PortInRanges reports whether port falls inside any reserved range.
func PortInRanges(rs []PortRange, port int) bool {
	for _, r := range rs {
		if port >= r.Lo && port <= r.Hi {
			return true
		}
	}
	return false
}
