package main

// provider_macos_golden_setup.go: the guest-side script the bootstrap
// SSH session sudo-runs on the LIVE golden macOS — the live-path twin of
// macSetupScript (which ran offline inside recoveryOS against
// /Volumes/Data). It creates the requested profile account with the run
// key authorized, applies the profile password + hostname, grants
// passwordless sudo and pins sshd's PasswordAuthentication to the
// profile's allow_pw_auth policy. Everything is idempotent so a resumed
// bootstrap-ssh step can replay it safely.

import "strings"

// renderMacGoldenSetup produces macgolden-setup.sh. {{PLACEHOLDERS}}
// come from the profile + run keypair.
func renderMacGoldenSetup(p *Profile, pubkey string) string {
	user := p.Identity.Username
	if user == "" {
		user = "dev"
	}
	host := p.Identity.Hostname
	if host == "" {
		host = "macos-golden"
	}
	pw := p.Identity.Password
	// Extra authorized_keys the profile pins — the run key is always
	// first so wait-ssh/provision never depend on profile input.
	var keys []string
	keys = append(keys, strings.TrimSpace(pubkey))
	for _, k := range p.Identity.SSHAuthorizedKeys {
		if k = strings.TrimSpace(k); k != "" {
			keys = append(keys, k)
		}
	}
	allowPw := "yes"
	if !p.Identity.AllowPwAuth {
		allowPw = "no"
	}
	// The password lands inside a shell assignment — shellQ single-quotes
	// it so quotes/$/backticks in the profile password can't break or
	// inject into the script.
	script := macGoldenSetupScript
	repl := strings.NewReplacer(
		"{{USER}}", shellQ(user),
		"{{HOST}}", shellQ(host),
		"{{PUBKEYS}}", strings.Join(keys, "\n"),
		"{{PASSWORD}}", shellQ(pw),
		"{{ALLOW_PW}}", allowPw,
		"{{BOOTSTRAP_USER}}", shellQ(goldenBootstrapUser),
		// Raw (unquoted) form for the sshd_config Match line — the
		// bootstrap username is a compile-time constant, never user input.
		"{{BOOTSTRAP_SSHD}}", goldenBootstrapUser,
	)
	return repl.Replace(script)
}

const macGoldenSetupScript = `#!/bin/bash
# macgolden-setup.sh — runs as root on the live golden macOS (sudo from
# the cocoon bootstrap login). Creates {{USER}}, authorizes the run key,
# sets the hostname, grants sudo and pins sshd password auth.
#
# NOTE: variable assignments come BEFORE set -x — tracing PASS={{PASSWORD}}
# would leak the profile password into the captured SSH output.
USER={{USER}}
PASS={{PASSWORD}}
HOST={{HOST}}
ALLOW_PW={{ALLOW_PW}}
UID_N=0
GID_N=20

set -x
exec 2>&1

DSCL() { dscl localhost "$@"; }
user_path="/Local/Default/Users/$USER"

# --- user account ------------------------------------------------------
if ! DSCL -read "$user_path" RealName >/dev/null 2>&1; then
  echo "[goldensetup] creating user $USER"
  # Pick a free local UID — cocoon already holds 501, so a hardcoded
  # value would collide for any non-cocoon profile username.
  USED_UIDS=$(DSCL -list /Local/Default/Users UniqueID 2>/dev/null | awk '{print $2}')
  for cand in $(seq 501 700); do
    if ! echo "$USED_UIDS" | grep -qx "$cand"; then UID_N=$cand; break; fi
  done
  [ "$UID_N" -eq 0 ] && UID_N=$(( $(echo "$USED_UIDS" | sort -n | tail -1) + 1 ))
  DSCL -create "$user_path"
  DSCL -create "$user_path" UserShell "/bin/zsh"
  DSCL -create "$user_path" RealName "$USER"
  DSCL -create "$user_path" UniqueID "$UID_N"
  DSCL -create "$user_path" PrimaryGroupID "$GID_N"
  DSCL -create "$user_path" NFSHomeDirectory "/Users/$USER"
  # Never rewrite the bootstrap account's password — cocoon/cocoon must
  # keep working so a resumed bootstrap-ssh can re-authenticate.
  if [ "$USER" != {{BOOTSTRAP_USER}} ] && [ -n "$PASS" ]; then
    ( set +x; DSCL -passwd "$user_path" "$PASS" )
  fi
  uuid=$(DSCL -read "$user_path" GeneratedUID 2>/dev/null | awk '{print $2}')
  for grp in staff admin; do
    DSCL -append "/Local/Default/Groups/$grp" GroupMembership "$USER" 2>/dev/null || true
    [ -n "$uuid" ] && DSCL -append "/Local/Default/Groups/$grp" GroupMembers "$uuid" 2>/dev/null || true
  done
  # standard home skeleton from the user template
  if [ ! -d "/Users/$USER" ]; then
    cp -R "/System/Library/User Template/Non_localized" "/Users/$USER" 2>/dev/null || true
  fi
else
  echo "[goldensetup] user $USER already exists — ensuring attributes"
  DSCL -create "$user_path" UserShell "/bin/zsh" 2>/dev/null || true
  # Never rewrite the bootstrap account's password — cocoon/cocoon must
  # keep working so a resumed bootstrap-ssh can re-authenticate.
  if [ "$USER" != {{BOOTSTRAP_USER}} ] && [ -n "$PASS" ]; then
    ( set +x; DSCL -passwd "$user_path" "$PASS" )
  fi
fi

# --- SSH authorized_keys ------------------------------------------------
mkdir -p "/Users/$USER/.ssh"
cat > "/Users/$USER/.ssh/authorized_keys" <<'KEYS'
{{PUBKEYS}}
KEYS
chmod 700 "/Users/$USER/.ssh"
chmod 600 "/Users/$USER/.ssh/authorized_keys"
chown -R "$USER:staff" "/Users/$USER/.ssh" "/Users/$USER" 2>/dev/null || true

# --- hostname ------------------------------------------------------------
/usr/sbin/scutil --set Hostname "$HOST" 2>/dev/null || true
/usr/sbin/scutil --set LocalHostName "$HOST" 2>/dev/null || true
/usr/sbin/scutil --set ComputerName "$HOST" 2>/dev/null || true

# --- passwordless sudo ----------------------------------------------------
mkdir -p /etc/sudoers.d
printf '%s ALL=(ALL) NOPASSWD: ALL\n' "$USER" > "/etc/sudoers.d/$USER-nopasswd"
chmod 440 "/etc/sudoers.d/$USER-nopasswd"
chown root:wheel "/etc/sudoers.d/$USER-nopasswd" 2>/dev/null || true

# --- sshd: Remote Login on + PasswordAuthentication policy ----------------
/usr/sbin/systemsetup -f -setremotelogin on || true
# Drop-in override. sshd reads /etc/ssh/sshd_config.d/*.conf only when the
# main config carries the Include — ensure it is wired (first-match wins,
# so a top Include lets the drop-in override any later PasswordAuthentication).
mkdir -p /etc/ssh/sshd_config.d
{
  printf 'PasswordAuthentication %s\n' "$ALLOW_PW"
  # Keep the bootstrap account reachable for a resumed bootstrap-ssh even
  # when the profile disables password auth for normal users. Match all
  # closes the block so the rest of sshd_config parses in global context.
  printf 'Match User %s\n    PasswordAuthentication yes\nMatch all\n' "{{BOOTSTRAP_SSHD}}"
} > /etc/ssh/sshd_config.d/99-quickprovision.conf
chmod 644 /etc/ssh/sshd_config.d/99-quickprovision.conf
SSHD_CFG=/etc/ssh/sshd_config
if ! grep -qiE '^[[:space:]]*Include[[:space:]]+.*/sshd_config\.d' "$SSHD_CFG" 2>/dev/null; then
  cp -p "$SSHD_CFG" "$SSHD_CFG.qpbackup" 2>/dev/null || true
  { printf 'Include /etc/ssh/sshd_config.d/*.conf\n'; cat "$SSHD_CFG"; } > "$SSHD_CFG.qpnew" \
    && cat "$SSHD_CFG.qpnew" > "$SSHD_CFG" && rm -f "$SSHD_CFG.qpnew" || true
fi
# Reload sshd so new connections honour the drop-in (socket-activated per
# connection; kickstart is harmless and deterministic).
/bin/launchctl kickstart -k system/com.openssh.sshd 2>/dev/null || \
  /usr/sbin/systemsetup -f -setremotelogin off && /usr/sbin/systemsetup -f -setremotelogin on || true

# --- power management -----------------------------------------------------
# A sleeping VM dies to every guest channel at once — ssh exec deadlines
# and the guest-exec socket both go silent (observed on tahoe env-checks).
/usr/bin/pmset -a sleep 0 displaysleep 0 powernap 0 2>/dev/null || true
/usr/sbin/systemsetup -setsleep Never 2>/dev/null || true

# --- network time --------------------------------------------------------
# A golden image may carry NTP off; a provisioned machine must keep time.
/usr/sbin/systemsetup -setnetworktimeserver time.apple.com 2>/dev/null || true
/usr/sbin/systemsetup -setusingnetworktime on 2>/dev/null || true

# --- DNS back to DHCP ------------------------------------------------------
# Golden images can carry a static resolver from their build network —
# unreachable under slirp, which breaks name resolution even though a
# nameserver is configured. "Empty" restores DHCP-supplied DNS per service.
/usr/sbin/networksetup -listallnetworkservices 2>/dev/null | tail -n +2 | sed 's/^\* //' |
while IFS= read -r svc; do
  [ -n "$svc" ] && /usr/sbin/networksetup -setdnsservers "$svc" Empty 2>/dev/null || true
done

echo "__GOLDEN_SETUP_DONE__ user=$USER host=$HOST"
`
