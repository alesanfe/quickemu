package main

import (
	"fmt"
	"github.com/BurntSushi/toml"
	"golang.org/x/crypto/ssh"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// loadProfile reads + validates a TOML profile, applying defaults for
// anything omitted. Validation only rejects what would make a run
// nonsensical — capability checks (does this OS support the provider)
// happen at plan time when the catalog is consulted.
func loadProfile(path string) (*Profile, error) {
	return loadProfileMode(path, false)
}

// loadProfileForAttach loads a profile for --attach: the guest is
// already installed, so system.os/system.release stop being required
// (there is no install to describe). system.os still serves as an
// expectation — attach compares its family against the conf's
// guest_os and warns on mismatch; when absent it is derived from the
// conf instead.

func loadProfileForAttach(path string) (*Profile, error) {
	return loadProfileMode(path, true)
}

func loadProfileMode(path string, attach bool) (*Profile, error) {
	p, err := parseProfileMode(path, attach)
	if err != nil {
		return nil, err
	}
	if err := validateProfile(p); err != nil {
		return nil, err
	}
	return p, nil
}

func parseProfileMode(path string, attach bool) (*Profile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p Profile
	md, err := toml.Decode(string(b), &p)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if abs, err := filepath.Abs(path); err == nil {
		p.sourcePath = abs
	}
	if p.System.OS == "" && !attach {
		return nil, fmt.Errorf("system.os is required")
	}
	if p.System.Release == "" && !attach {
		return nil, fmt.Errorf("system.release is required")
	}
	if p.System.Arch == "" {
		p.System.Arch = "amd64"
	}
	if p.Profile.Name == "" {
		p.Profile.Name = strings.Trim(p.System.OS+"-"+p.System.Release, "-")
	}
	// Attach runs never default the hostname into the VM's name —
	// an undeclared identity.hostname must NOT rename a foreign guest.
	if p.Identity.Hostname == "" && !attach {
		p.Identity.Hostname = p.Profile.Name
	}
	// Always scrub — an explicit hostname= in the TOML reaches shell
	// (proxmox firstboot), Nix (nixos config) and XML renderers;
	// safeHostname keeps only DNS-safe chars so "a; rm -rf /" or a
	// quote/backtick can't inject into the guest.
	p.Identity.Hostname = safeHostname(p.Identity.Hostname)
	if p.Identity.Username == "" {
		p.Identity.Username = "quickemu"
	}
	// Same rule as the hostname: the name lands unquoted in shell
	// (useradd, preseed late_command), Nix attrnames, sudoers paths
	// and JSON — keep only the POSIX-login subset everywhere.
	p.Identity.Username = safeUsername(p.Identity.Username)
	// Desktop zero-config defaults — opinionated but overridable:
	// IsDefined tells "absent" apart from an explicit false, so a
	// desktop-edition profile that never mentions autologin boots
	// straight into the session while `autologin = false` stays a
	// deliberate greeter. visual_check rides along: a desktop boot
	// without pixels is definitionally broken and the frame artifact
	// is the evidence — the loader pins the intent so `plan` output
	// shows it honestly (the visual probe also self-enables as a
	// safety net for programmatically built profiles).
	if desktopExpected(p.System.OS, p.System.Edition) {
		if !md.IsDefined("identity", "autologin") {
			p.Identity.Autologin = true
		}
		if !md.IsDefined("provision", "visual_check") {
			p.Provision.VisualCheck = true
		}
	}
	// Locale fields reach shell (zoneinfo ln -sf), YAML answer files,
	// Nix strings, kickstart and the quickemu conf — all unquoted.
	// Restrict each to its real-world charset (QP-SEC-004/005).
	p.Locale.Lang = safeLocale(p.Locale.Lang)
	p.Locale.Keyboard = safeKeymap(p.Locale.Keyboard)
	p.Locale.Timezone = safeZone(p.Locale.Timezone)
	p.Machine.RAM = safeAlnum(p.Machine.RAM)
	p.Machine.DiskSize = safeAlnum(p.Machine.DiskSize)
	p.Machine.Boot = safeAlnum(p.Machine.Boot)
	// A password is typed verbatim into serial dialogs (vyos,
	// routeros) — CR/LF would inject extra answers into the
	// conversation. No legitimate password needs them here.
	p.Identity.Password = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, p.Identity.Password)
	// authorized_keys lines support leading OPTIONS (command=, env=,
	// from=) — a crafted "key" could smuggle `command="…"` into every
	// guest's authorized_keys. Keep only the strict
	// "type base64 [comment]" shape (QP-SEC-004).
	p.Identity.SSHAuthorizedKeys = cleanSSHKeys(p.Identity.SSHAuthorizedKeys)
	// ssh_key_file is the host-side credential the runner connects
	// with — but nothing wrote its public half into the guest's
	// authorized_keys, so the declared identity lost SSH access as
	// soon as the ephemeral run key disappeared (seen live on
	// NetBSD: dev ended with only the run key). Derive the pubkey
	// here so every renderer converges it without per-provider
	// wiring; a missing/unparseable file stays non-fatal — the
	// credential check at run start reports it.
	if p.Identity.SSHKeyFile != "" {
		kf := p.Identity.SSHKeyFile
		if !filepath.IsAbs(kf) {
			kf = filepath.Join(filepath.Dir(path), kf)
		}
		if b, err := os.ReadFile(kf); err == nil {
			if signer, err := ssh.ParsePrivateKey(b); err == nil {
				pub := strings.TrimSpace(
					string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
				if !slices.Contains(p.Identity.SSHAuthorizedKeys, pub) {
					p.Identity.SSHAuthorizedKeys = append(
						p.Identity.SSHAuthorizedKeys, pub)
				}
			}
		}
	}
	// GUEST-06: password_env keeps secrets out of the TOML — the
	// value is resolved from the process environment at load time so
	// answer-file rendering stays unchanged.
	if p.Identity.Password == "" && p.Identity.PasswordEnv != "" {
		p.Identity.Password = os.Getenv(p.Identity.PasswordEnv)
	}
	if p.Machine.CPUs <= 0 {
		p.Machine.CPUs = 2
	}
	if p.Machine.RAM == "" {
		p.Machine.RAM = "4G"
	}
	if p.Automation.Provider == "" || p.Automation.Provider == "auto" {
		p.Automation.Provider = inferProvider(&p)
	}
	if p.Automation.InstallTimeoutMin <= 0 {
		p.Automation.InstallTimeoutMin = 45
	}
	if p.Automation.SSHTimeoutMin <= 0 {
		p.Automation.SSHTimeoutMin = 15
	}
	if p.Automation.RecheckIntervalMin < 0 {
		return nil, fmt.Errorf("automation.recheck_interval_min %d is negative",
			p.Automation.RecheckIntervalMin)
	}
	// Purpose roles splice their packages/commands/checks first so
	// presets and declared checks validate against the concrete list;
	// preset markers expand second — names and needs resolve against
	// real entries, never against the marker.
	expandPurposes(&p)
	expandVerifyPresets(&p)
	return &p, nil
}
