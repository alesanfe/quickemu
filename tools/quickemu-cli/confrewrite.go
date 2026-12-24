package main

// confrewrite.go — style-preserving conf key mutation shared by the
// management verb families (port forwards, secondary disks). The
// rewrite updates the existing key line in place — quote style and
// trailing comments survive — or appends the key when absent. Writes
// go through qelib.AtomicWriteFile at the call sites.

import "strings"

// rewriteConfKey replaces key's value in the conf body, preserving
// the line's quote style and any trailing comment after the closing
// quote. The key is appended at the end when absent. Pure for testing.
func rewriteConfKey(body, key, value string) string {
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	done := false
	for i, l := range lines {
		k := strings.TrimSpace(strings.SplitN(l, "=", 2)[0])
		if k != key {
			continue
		}
		trailing := ""
		if eq := strings.Index(l, "="); eq >= 0 {
			rest := l[eq+1:]
			if q := strings.IndexAny(rest, `"'`); q >= 0 {
				quote := rest[q]
				if end := strings.IndexByte(rest[q+1:], quote); end >= 0 {
					trailing = rest[q+1+end+1:]
				}
			}
		}
		if strings.Contains(l, `'`) && !strings.Contains(l, `"`) {
			lines[i] = key + "='" + value + "'" + trailing
		} else {
			lines[i] = key + `="` + value + `"` + trailing
		}
		done = true
		break
	}
	if !done {
		lines = append(lines, key+`="`+value+`"`)
	}
	return strings.Join(lines, "\n") + "\n"
}
