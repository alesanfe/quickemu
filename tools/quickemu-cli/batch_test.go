package main

import "testing"

// parseBatch is the meta-mode grammar: unit coverage pins the flag
// accounting so a regression cannot silently leak single-VM grammar
// into the positional conf list.
func TestParseBatch(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		seen  bool
		op    string
		dry   bool
		confs []string
	}{
		{"not batch", []string{"--vm", "a.conf", "--start"}, false, "", false, nil},
		{"basic", []string{"--batch", "status", "a.conf", "b.conf"}, true, "status", false,
			[]string{"a.conf", "b.conf"}},
		{"dry-run both spellings", []string{"--batch", "start", "--dry-run", "a.conf"}, true, "start", true,
			[]string{"a.conf"}},
		{"echo is dry", []string{"--batch", "start", "--echo", "a.conf"}, true, "start", true,
			[]string{"a.conf"}},
		{"vm value swallowed", []string{"--batch", "stop", "--vm", "x.conf", "a.conf"}, true, "stop", false,
			[]string{"a.conf"}},
		{"format value consumed", []string{"--batch", "status", "--format", "json", "a.conf"}, true, "status", false,
			[]string{"a.conf"}},
		{"unknown flags dropped", []string{"--batch", "kill", "--brutal", "a.conf"}, true, "kill", false,
			[]string{"a.conf"}},
		{"batch last", []string{"a.conf", "--batch", "reset"}, true, "reset", false,
			[]string{"a.conf"}},
		{"missing op", []string{"--batch"}, true, "", false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, seen := parseBatch(tc.args)
			if seen != tc.seen {
				t.Fatalf("seen = %v, want %v", seen, tc.seen)
			}
			if !seen {
				return
			}
			if b.op != tc.op || b.dry != tc.dry {
				t.Fatalf("op/dry = %q/%v, want %q/%v", b.op, b.dry, tc.op, tc.dry)
			}
			if len(b.confs) != len(tc.confs) {
				t.Fatalf("confs = %v, want %v", b.confs, tc.confs)
			}
			for i := range b.confs {
				if b.confs[i] != tc.confs[i] {
					t.Fatalf("confs = %v, want %v", b.confs, tc.confs)
				}
			}
		})
	}
}
