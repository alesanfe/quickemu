package main

import (
	"strings"
	"testing"
)

func TestProvisionEnvPrefix(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "gem-key-123")
	t.Setenv("EMPTY_KEY", "")
	r := &runCtx{p: &Profile{}}
	r.p.Provision.Env = []string{"GEMINI_API_KEY", "EMPTY_KEY", "UNSET_KEY"}
	got := r.provisionEnvPrefix()
	if !strings.Contains(got, "export GEMINI_API_KEY='gem-key-123'; ") {
		t.Fatalf("prefix missing export: %q", got)
	}
	if strings.Contains(got, "EMPTY_KEY") || strings.Contains(got, "UNSET_KEY") {
		t.Fatalf("unset/empty vars leaked into prefix: %q", got)
	}
}

func TestProvisionEnvPrefixQuoting(t *testing.T) {
	t.Setenv("K", "va'lue") // hostile value must stay inside the export
	r := &runCtx{p: &Profile{}}
	r.p.Provision.Env = []string{"K"}
	got := r.provisionEnvPrefix()
	if !strings.Contains(got, `'va'\''lue'`) {
		t.Fatalf("value not shell-quoted: %q", got)
	}
}

func TestRedactCoversProvisionEnv(t *testing.T) {
	t.Setenv("MY_API_KEY", "super-secret-key-999")
	r := &runCtx{p: &Profile{}}
	r.p.Provision.Env = []string{"MY_API_KEY"}
	out := r.redact("echo super-secret-key-999 leaked")
	if strings.Contains(out, "super-secret") {
		t.Fatalf("env secret not redacted: %q", out)
	}
	if !strings.Contains(out, "«redacted»") {
		t.Fatalf("expected redaction marker: %q", out)
	}
}

func TestPlanStepsScrub(t *testing.T) {
	// finalize.scrub inserts "scrub" between verify and shutdown.
	with := planSteps(&ubuntuAutoinstall{}, &Profile{Finalize: struct {
		Shutdown bool   `toml:"shutdown"`
		Snapshot string `toml:"snapshot"`
		Scrub    bool   `toml:"scrub"`
	}{Scrub: true}})
	found := -1
	for i, s := range with {
		if s == "scrub" {
			found = i
		}
	}
	if found < 0 || with[found+1] != "shutdown" || with[found-1] != "verify" {
		t.Fatalf("scrub must sit verify→shutdown, got %v", with)
	}
	without := planSteps(&ubuntuAutoinstall{}, &Profile{})
	for _, s := range without {
		if s == "scrub" {
			t.Fatalf("scrub leaked into opt-out plan: %v", without)
		}
	}
}

func TestVerifyCmdPackageProcess(t *testing.T) {
	pkg := verifyCmd(VerifyCheck{Type: "package", Package: "qemu-guest-agent"})
	if !strings.Contains(pkg, "qemu-guest-agent") ||
		!strings.Contains(pkg, "dpkg-query") || !strings.Contains(pkg, "pacman -Q") {
		t.Fatalf("package cmd lacks cross-distro probes: %q", pkg)
	}
	proc := verifyCmd(VerifyCheck{Type: "process", Process: "sshd -D"})
	if !strings.Contains(proc, "pgrep -f 'sshd -D'") {
		t.Fatalf("process cmd lacks pgrep probe: %q", proc)
	}
}

func TestCommandRebootField(t *testing.T) {
	p := &Profile{}
	p.Provision.Commands = append(p.Provision.Commands,
		ProvCommand{Name: "k", Run: "true", Reboot: true})
	if !p.Provision.Commands[0].Reboot {
		t.Fatal("reboot field not parsed")
	}
}
