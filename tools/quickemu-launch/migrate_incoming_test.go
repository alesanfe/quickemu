package main

import "testing"

func TestIncomingArgs(t *testing.T) {
	if a := incomingArgs(Conf{"incoming": "tcp:0.0.0.0:4444"}); len(a) != 2 ||
		a[0] != "-incoming" || a[1] != "tcp:0.0.0.0:4444" {
		t.Fatalf("tcp uri → %v", a)
	}
	for _, c := range []Conf{
		{"incoming": ""},
		{"incoming": "exec:cat /etc/passwd"}, // shell smuggle refused
		{"incoming": "fd:3"},                 // fd: not allowed via conf
		{"incoming": "tcp:host;evil:1"},
	} {
		if a := incomingArgs(c); a != nil {
			t.Fatalf("%v → %v", c, a)
		}
	}
}
