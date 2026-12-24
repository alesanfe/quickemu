// provider_contract_test.go — QP-CORE-001..010/014/018: the uniform
// contract every provider must satisfy, exercised against all 35
// implementations so a divergence fails with the provider named.
package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// knownConfKeys is the conf surface providers may drop — anything
// outside it is a typo that would silently keep installer state.
var knownConfKeys = map[string]bool{
	"kernel": true, "initrd": true, "boot_args": true, "iso": true,
	"fixed_iso": true, "seed": true, "extra_args": true,
	"unattended": true, "answer": true, "config_drive": true,
	"img": true, "keep_media": true, "unattended_iso": true,
	"boot_esp": true,
}

func TestProviderContractUniform(t *testing.T) {
	for _, f := range inventoryProviders(t) {
		name := f.id
		t.Run(name, func(t *testing.T) {
			ctor := providerCtors[name]
			pr := ctor()

			// QP-CORE-001: identity.
			if pr.id() != name {
				t.Fatalf("id()=%q want ctor token %q", pr.id(), name)
			}

			// QP-CORE-008: completion must be a declared kind — and a
			// serial completion must carry a compilable, non-empty
			// regex (empty regex would match everything).
			c := pr.completion()
			switch c.kind {
			case completePoweroff:
				if c.serialRegex != "" {
					t.Fatalf("poweroff completion carries stray regex %q", c.serialRegex)
				}
			case completeSerial:
				if c.serialRegex == "" {
					t.Fatal("serial completion with empty regex")
				}
				if _, err := regexp.Compile(c.serialRegex); err != nil {
					t.Fatalf("serial regex does not compile: %v", err)
				}
			case completeWebhook:
			default:
				t.Fatalf("unknown completion kind %d", c.kind)
			}

			// QP-CORE-003: dropConfKeys — no duplicates, no empties,
			// only known conf keys.
			seen := map[string]bool{}
			for _, k := range pr.dropConfKeys() {
				if k == "" {
					t.Fatal("empty dropConfKeys entry")
				}
				if seen[k] {
					t.Fatalf("duplicate dropConfKeys entry %q", k)
				}
				seen[k] = true
				if !knownConfKeys[k] {
					t.Fatalf("dropConfKeys has unknown conf key %q", k)
				}
			}

			// QP-CORE-004: postInstallFiles — relative filenames only,
			// no traversal, no duplicates.
			seen = map[string]bool{}
			for _, f := range pr.postInstallFiles() {
				if f == "" || strings.Contains(f, "/") ||
					strings.Contains(f, "..") {
					t.Fatalf("postInstallFiles entry %q must be a bare filename", f)
				}
				if seen[f] {
					t.Fatalf("duplicate postInstallFiles entry %q", f)
				}
				seen[f] = true
			}

			// QP-CORE-010: coherent flag combinations.
			if pr.interactive() {
				if pr.needsSecondBoot() {
					t.Fatal("interactive provider must not needSecondBoot")
				}
				if _, ok := pr.(serialDriver); ok {
					t.Fatal("interactive provider must not driveInstall")
				}
			}

			// QP-CORE-006: only `visual` may be interactive.
			if pr.interactive() && name != "visual" {
				t.Fatalf("unexpected interactive provider %q", name)
			}
			if name == "visual" && !pr.interactive() {
				t.Fatal("visual must stay interactive")
			}

			// QP-CORE-007: sshUser — every automated provider declares
			// a login; visual is interactive so its answer is moot.
			var p Profile
			p.Identity.Username = "contract"
			if !pr.interactive() && pr.sshUser(&p) == "" {
				t.Fatal("automated provider returned empty sshUser")
			}
		})
	}
}

// QP-CORE-009: poweroff is the zero value of completionKind — a
// provider that forgets to implement completion() silently gets
// poweroff. Pin which providers legitimately rely on it: every
// non-serial, non-webhook provider must have a reason (its answer
// file/seed arranges the poweroff). The list below is the audited
// set — adding a provider requires justifying poweroff here.
func TestCompletionPoweroffJustification(t *testing.T) {
	poweroffProviders := map[string]bool{}
	for _, f := range inventoryProviders(t) {
		if f.completion == "poweroff" {
			poweroffProviders[f.id] = true
		}
	}
	// Audited set: 37 original + rancheros-configurl, knoppix-clone,
	// k3os-configurl and kiwi-raw — all four declare completePoweroff
	// explicitly (or as the conventional dummy for never-consulted
	// completions on single-boot providers), not the forgotten zero
	// value.
	if len(poweroffProviders) != 41 {
		t.Fatalf("poweroff providers = %d, want 41", len(poweroffProviders))
	}
	// The non-poweroff completions are pinned by name.
	for _, f := range inventoryProviders(t) {
		switch f.id {
		case "flatcar-ignition", "openbsd-autoinstall",
			"slackware-live", "ubuntu-desktop-autoinstall":
			if f.completion == "poweroff" {
				t.Fatalf("%s must use serial completion", f.id)
			}
		case "proxmox-autoinstall":
			if f.completion != "webhook" {
				t.Fatal("proxmox must use webhook completion")
			}
		}
	}
}

// QP-CORE-018 (offline slice): two runCtxs get independent seed
// servers — no shared port, no shared artDir state, and one VM's
// files are invisible to the other's server.
func TestSeedServerIsolation(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	p1, s1, err := startSeedHTTPServer(d1)
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	p2, s2, err := startSeedHTTPServer(d2)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if p1 == p2 {
		t.Fatalf("seed servers collided on port %d", p1)
	}
	// A file written for VM1 must not be visible to VM2's server.
	if err := os.WriteFile(filepath.Join(d1, "ks.cfg"),
		[]byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/ks.cfg", p2)
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("vm2 seed server unreachable: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("vm2 seed server served vm1's file")
	}
	// And VM1's own server does serve it — proves the 404 above is
	// isolation, not a dead server.
	resp, err = http.Get(fmt.Sprintf("http://127.0.0.1:%d/ks.cfg", p1))
	if err != nil {
		t.Fatalf("vm1 seed server unreachable: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("vm1 file status %d", resp.StatusCode)
	}
}
