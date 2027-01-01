package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The profile generator is the zero-config entry point — a wrong
// TOML here strands the user at step one, and a silent support gap
// strands them twenty minutes into a download.
func TestCmdProfileGeneratesValidTOML(t *testing.T) {
	out, rc := captureStdout(t, func() int {
		return cmdProfile([]string{"ubuntu", "24.04", "desktop"})
	})
	if rc != 0 {
		t.Fatalf("cmdProfile rc=%d for ubuntu desktop", rc)
	}
	for _, want := range []string{
		`os = "ubuntu"`, `release = "24.04"`, `edition = "desktop"`,
		`username = "quickemu"`, "password = ", "inferred automation provider",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated profile missing %q:\n%s", want, out)
		}
	}
	// Desktop guidance rides along — the autologin default must be
	// discoverable from the artifact itself.
	if !strings.Contains(out, "autologin") {
		t.Error("desktop profile must document the autologin default")
	}
	// The password is random per invocation — a constant across
	// profiles would be a brute-force gift in every artifact.
	out2, _ := captureStdout(t, func() int {
		return cmdProfile([]string{"ubuntu", "24.04", "desktop"})
	})
	if out == out2 {
		t.Error("two generations produced identical output — password not random")
	}
	// And it round-trips: the loader must accept what the generator emits.
	pf := filepath.Join(t.TempDir(), "p.toml")
	if err := os.WriteFile(pf, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := loadProfile(pf)
	if err != nil {
		t.Fatalf("generated profile fails to load: %v", err)
	}
	// Desktop defaults bite on the generated shape: autologin and the
	// visual probe come on without the user typing a word about them.
	if !p.Identity.Autologin {
		t.Error("generated desktop profile must load with autologin on")
	}
	if !p.Provision.VisualCheck {
		t.Error("generated desktop profile must load with visual_check on")
	}
}

func TestCmdProfileArgs(t *testing.T) {
	stubEmitErr(t)
	_, rc := captureStdout(t, func() int { return cmdProfile([]string{"ubuntu"}) })
	if rc == 0 {
		t.Error("missing release must fail")
	}
	_, rc = captureStdout(t, func() int { return cmdProfile(nil) })
	if rc == 0 {
		t.Error("no args must fail")
	}
}
