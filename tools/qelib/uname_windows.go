//go:build windows

package qelib

import "strings"

// UnameFields renders the requested uname flags ("-s -r -m") — the
// Windows analogue reports the platform honestly rather than
// emulating unix fields: -s → "windows", -m → arch, -r empty
// (kernel version semantics don't map).
func UnameFields(flags string) string {
	var out []string
	for _, f := range strings.Fields(flags) {
		var s string
		switch f {
		case "-s":
			s = "windows"
		case "-m":
			s = "amd64"
		case "-r":
			s = ""
		}
		if s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}
