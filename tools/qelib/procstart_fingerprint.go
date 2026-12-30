package qelib

// procstart_fingerprint.go — numeric process-generation token shared
// by janitors and lifecycle guards. ProcStartTime's units differ by
// platform (Linux jiffies, Darwin epoch seconds.useconds); the numeric
// fingerprint is only an equality token, so a stable representation is
// all that matters.

import (
	"strconv"
	"strings"
)

// ProcStartFingerprint returns pid's start-time generation as a
// uint64, or 0 when the platform cannot supply one. Linux keeps the
// procfs jiffies value; Darwin folds epoch seconds and microseconds
// into one microsecond-resolution epoch value. Callers must treat 0
// as "unknown", never as a match.
func ProcStartFingerprint(pid int) uint64 {
	tok := ProcStartTime(pid)
	if tok == "" {
		return 0
	}
	if i := strings.IndexByte(tok, '.'); i >= 0 {
		sec, err := strconv.ParseUint(tok[:i], 10, 64)
		if err != nil {
			return 0
		}
		frac := tok[i+1:]
		if len(frac) > 6 {
			frac = frac[:6]
		}
		for len(frac) < 6 {
			frac += "0"
		}
		usec, err := strconv.ParseUint(frac, 10, 64)
		if err != nil || sec > (^uint64(0)-usec)/1_000_000 {
			return 0
		}
		return sec*1_000_000 + usec
	}
	v, err := strconv.ParseUint(tok, 10, 64)
	if err != nil {
		return 0
	}
	return v
}
