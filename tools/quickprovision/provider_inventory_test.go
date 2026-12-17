// provider_inventory_test.go — QP-GOV-001/003/004/007/008/012: the
// canonical provider inventory, verified against the code itself.
// Every assertion derives from providerCtors + the provider interface
// (plus a source scan for driveSerialScript call sites), so the
// "34 providers / N serial drivers / completion distribution"
// numbers can never silently drift from reality.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// providerFacts is the uniform ficha the inventory test collects —
// the same fields QP-GOV-002 requires in the docs table.
type providerFacts struct {
	ctorToken    string // providerCtors map key
	id           string // provider.id()
	serialDriver bool   // implements driveInstall
	completion   string // "poweroff" | "serial:<regex>" | "webhook"
	secondBoot   bool
	interactive  bool
	dropKeys     int
	postFiles    int
}

func inventoryProviders(t *testing.T) []providerFacts {
	t.Helper()
	var out []providerFacts
	for token, ctor := range providerCtors {
		pr := ctor()
		f := providerFacts{
			ctorToken:   token,
			id:          pr.id(),
			secondBoot:  pr.needsSecondBoot(),
			interactive: pr.interactive(),
			dropKeys:    len(pr.dropConfKeys()),
			postFiles:   len(pr.postInstallFiles()),
		}
		if _, ok := pr.(serialDriver); ok {
			f.serialDriver = true
		}
		switch c := pr.completion(); c.kind {
		case completePoweroff:
			f.completion = "poweroff"
		case completeSerial:
			f.completion = "serial:" + c.serialRegex
		case completeWebhook:
			f.completion = "webhook"
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// QP-GOV-001/004: the canonical count is whatever providerCtors
// holds — pinned so adding/removing a provider forces a conscious
// update of every consumer (matrix, docs, tests). The original
// analysis said 34; the map actually holds 45 — reconciled here.
func TestProviderInventoryCount(t *testing.T) {
	inv := inventoryProviders(t)
	if len(inv) != 48 {
		t.Fatalf("providerCtors holds %d providers, expected 48", len(inv))
	}
	seen := map[string]bool{}
	for _, f := range inv {
		if f.id == "" {
			t.Fatalf("provider %q returned empty id()", f.ctorToken)
		}
		if seen[f.id] {
			t.Fatalf("duplicate provider id %q", f.id)
		}
		seen[f.id] = true
		if f.ctorToken != f.id {
			t.Fatalf("ctor token %q != id() %q — pickProvider maps the token",
				f.ctorToken, f.id)
		}
	}
}

// QP-GOV-007: reconcile the driveInstall census — the 25 serialDriver
// implementations are pinned by name so a silent switch to a custom
// driver (or a dropped one) is caught.
func TestProviderSerialDriverCensus(t *testing.T) {
	inv := inventoryProviders(t)
	var drivers []string
	for _, f := range inv {
		if f.serialDriver {
			drivers = append(drivers, f.id)
		}
	}
	wantDrivers := []string{
		"arch-pacstrap", "artix-basestrap", "calculate-clinstall",
		"casper-clone", "flatcar-ignition", "freebsd-shell", "gentoo-stage3",
		"guix-serial", "hardenedbsd-shell", "knoppix-clone", "live-clone",
		"macos-recovery",
		"netbsd-sets", "nixos-serial", "openbsd-autoinstall",
		"openwrt-serial", "parrot-live",
		"proxmox-autoinstall", "routeros-chr",
		"slackware-live", "solus-clone", "turnkey-clone", "turnkey-live",
		"ultramarine-live", "void-xbps", "vyos-live",
	}
	if len(drivers) != len(wantDrivers) {
		t.Fatalf("serialDriver count %d, want %d\ndrivers: %v",
			len(drivers), len(wantDrivers), drivers)
	}
	for i := range wantDrivers {
		if drivers[i] != wantDrivers[i] {
			t.Fatalf("driver[%d]=%q want %q\nall: %v",
				i, drivers[i], wantDrivers[i], drivers)
		}
	}
	// alpine-unattended injects apkovl into the ISO — it must NOT be
	// a serialDriver (its install runs inside setup-alpine -ef).
	for _, f := range inv {
		if f.id == "alpine-unattended" && f.serialDriver {
			t.Fatal("alpine-unattended must not implement driveInstall")
		}
	}
}

// QP-GOV-007 cont.: the eight driveSerialScript callers, detected by
// scanning the provider sources — each expected provider id must live
// in a file that also calls driveSerialScript, and the total call-site
// count is pinned so a silent delegation change fails here.
func TestDriveSerialScriptCallers(t *testing.T) {
	want := map[string]bool{
		"arch-pacstrap":       true,
		"calculate-clinstall": true, "flatcar-ignition": true,
		"gentoo-stage3": true, "guix-serial": true,
		"nixos-serial": true, "slackware-live": true,
		"solus-clone": true, "void-xbps": true, "live-clone": true,
		"knoppix-clone": true,
	}
	files, err := filepath.Glob("provider_*.go")
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	fileHasCall := map[string]bool{}
	fileSrc := map[string]string{}
	// Only files declaring a REGISTERED provider id belong to the
	// shipped census — an unregistered WIP provider file (solus-clone
	// pending real-ISO validation) cannot affect the binary, and
	// counting it would break the pin before it ever ships. When the
	// provider registers, its file joins the census and the count
	// must be bumped consciously.
	registeredIDs := map[string]bool{}
	for _, ctor := range providerCtors {
		registeredIDs[ctor().id()] = true
	}
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		b, err := os.ReadFile(fn)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		declaresRegistered := false
		for id := range registeredIDs {
			if strings.Contains(src, `"`+id+`"`) {
				declaresRegistered = true
				break
			}
		}
		if !declaresRegistered {
			continue
		}
		fileSrc[fn] = src
		n := strings.Count(src, "driveSerialScript(ctx, r,")
		total += n
		if n > 0 {
			fileHasCall[fn] = true
		}
	}
	// Twelve call sites — flatcar-ignition lives in provider_misc.go
	// and was missed by the original "eight providers" census; artix
	// is back on the serial channel via init=/bin/sh (its live media
	// exposes no ttyS0 getty, and the VGA sendkey path raced the
	// getty login fields); solus-clone joined once its Calamares-only
	// media proved it needs the serial clone path; live-clone
	// generalises that clone to any live rootfs; knoppix-clone drives
	// the documented poor-man's install over init=/bin/bash.
	if total != 12 {
		t.Fatalf("driveSerialScript call sites = %d, want 12", total)
	}
	// Each expected provider's id() string and a driveSerialScript
	// call must share a file — that file is its driveInstall home.
	for _, f := range inventoryProviders(t) {
		if !want[f.id] {
			continue
		}
		declared := false
		for fn, src := range fileSrc {
			if fileHasCall[fn] && strings.Contains(src, `"`+f.id+`"`) {
				declared = true
			}
		}
		if !declared {
			t.Fatalf("%s: no driveInstall→driveSerialScript delegation found in source", f.id)
		}
	}
}

// QP-GOV-001 data export: prints the full ficha table — used to keep
// docs/provisioning.md honest (regenerate and diff).
func TestProviderInventoryDump(t *testing.T) {
	inv := inventoryProviders(t)
	var b strings.Builder
	b.WriteString("id\tctor\tserial\tpoweroff/serial/webhook\t2ndBoot\tinteractive\tdropKeys\tpostFiles\n")
	for _, f := range inv {
		fmt.Fprintf(&b, "%s\t%s\t%v\t%s\t%v\t%v\t%d\t%d\n",
			f.id, f.ctorToken, f.serialDriver, f.completion,
			f.secondBoot, f.interactive, f.dropKeys, f.postFiles)
	}
	t.Log("\n" + b.String())
}
