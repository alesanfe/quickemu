package main

import (
	"regexp"
	"strings"
)

// safeHostname mirrors quickget-vm's hostname scrubbing: hostnames
// must be DNS-safe or cloud-init/subiquity reject them.
func safeHostname(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == '_', r == ' ', r == '.':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// safeUsername keeps the POSIX login-name subset [a-z_][a-z0-9_-]{0,31}
// — the only charset that is simultaneously safe unquoted in shell
// words, Nix identifiers, sudoers filenames and JSON strings. A digit
// first char gets an "u" prefix; separators map to '-' like
// safeHostname; anything else is dropped. Empty collapses to "user".

func safeUsername(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '.':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "user"
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "u" + out
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

// safeAlnum keeps only [A-Za-z0-9] — for values like machine.ram
// ("4G") that land inside quickemu's key="value" conf lines where a
// quote, backslash or newline would corrupt the file.

func safeAlnum(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if out := b.String(); len(out) > 32 {
		return out[:32]
	} else {
		return out
	}
}

// safeZone keeps the zoneinfo charset [A-Za-z0-9_+./-] — "UTC",
// "Europe/Madrid", "Etc/GMT+3" all survive; shell/YAML metachars die.

func safeZone(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '+' ||
			r == '.' || r == '/' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// safeKeymap keeps [a-z0-9_-] — console keymaps are lowercase
// ("us", "es", "de-latin1-nodeadkeys").

func safeKeymap(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// safeLocale keeps [A-Za-z0-9_.@-] — covers "en_US.UTF-8", "C",
// "POSIX" and modifiers like "ca_ES.UTF-8@valencia" while stripping
// quotes/newlines that would break YAML/Nix/shell contexts.

func safeLocale(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '.' ||
			r == '@' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sshKeyShapeRe is the only authorized_keys form quickprovision
// emits: "<type> <base64> [comment]" — no leading options, no
// whitespace tricks, single line. The comment charset excludes every
// shell/perl/XML metachar (quotes, $, `, \, ;, &, <>) because renderers
// re-interpolate the key into double-quoted shell, perl single-quoted
// and XML contexts — "user@host" and "deploy key (prod)" pass, a
// quote or $ in the comment drops the whole line.
var sshKeyShapeRe = regexp.MustCompile(
	`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp256|ecdsa-sha2-nistp384|` +
		`ecdsa-sha2-nistp521|sk-ssh-ed25519@openssh.com|` +
		`sk-ecdsa-sha2-nistp256@openssh.com) [A-Za-z0-9+/=]+` +
		`( [A-Za-z0-9 ._@:+/()=-]+)?$`)

// cleanSSHKeys drops any authorized_keys line that isn't the strict
// key shape — option prefixes (command=, environment=, from=) and
// embedded newlines are rejected outright (QP-SEC-004).

func cleanSSHKeys(keys []string) []string {
	out := keys[:0]
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if sshKeyShapeRe.MatchString(k) {
			out = append(out, k)
		}
	}
	return out
}
