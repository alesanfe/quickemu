package main

import "testing"

func TestMigrateParse(t *testing.T) {
	oldA, oldE, oldC := cli.actions, cli.extra, cli.confOpts
	cli.actions, cli.extra, cli.confOpts = nil, map[string]string{}, map[string]string{}
	t.Cleanup(func() { cli.actions, cli.extra, cli.confOpts = oldA, oldE, oldC })
	parseArgs([]string{"--migrate", "tcp:192.168.1.5:4444", "--vm", "x.conf"})
	if len(cli.actions) != 1 || cli.actions[0] != "migrate_vm" {
		t.Fatalf("--migrate → %v", cli.actions)
	}
	if cli.extra["migrate"] != "tcp:192.168.1.5:4444" {
		t.Fatalf("uri = %q", cli.extra["migrate"])
	}
}

func TestMigrateURIGate(t *testing.T) {
	for _, ok := range []string{"tcp:10.0.0.1:4444", "tcp:[::1]:4444",
		"unix:/tmp/mig.sock", "rdma:10.0.0.1:4444"} {
		if !migrateURIRe.MatchString(ok) {
			t.Fatalf("valid URI rejected: %q", ok)
		}
	}
	for _, bad := range []string{"", "tcp:", "http://x", "tcp:host;rm -rf /",
		"exec:cat /etc/passwd | nc bad 1", "tcp:a b:1", `tcp:"x":1`} {
		if migrateURIRe.MatchString(bad) {
			t.Fatalf("unsafe URI accepted: %q", bad)
		}
	}
}
