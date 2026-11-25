package main

// provider_serial_macos_setup.go: the guest-side script the recovery
// Terminal runs in phase B — adapted from tart-image-bakery's
// 02_setup.sh (proven on real macOS installs): create the account
// with the target's own dscl, skip Setup Assistant, enable sshd and
// lay down SSH keys/hostname/sudoers so the installed system comes
// up reachable with no GUI steps left.
//
// It runs as root inside recoveryOS against the just-installed
// volumes: the writable Data volume carries /private/var, /Users,
// /Library — everything the script touches lives there; the sealed
// system snapshot is only used for its binaries.

import "strings"

// renderMacSetup produces macsetup.sh. {{PLACEHOLDERS}} are filled
// from the profile; the script itself is POSIX/bash-3.2 safe
// (recoveryOS ships bash 3.2).
func renderMacSetup(p *Profile, pubkey string) string {
	user := p.Identity.Username
	if user == "" {
		user = "dev"
	}
	host := p.Identity.Hostname
	if host == "" {
		host = "macos-vm"
	}
	pw := p.Identity.Password
	// dscl -passwd wants a real password; an empty profile password
	// yields a key-only account (SSH still works, no autologin).
	script := macSetupScript
	repl := strings.NewReplacer(
		"{{USER}}", user,
		"{{HOST}}", host,
		"{{PUBKEY}}", strings.TrimSpace(pubkey),
		"{{PASSWORD}}", pw,
	)
	return repl.Replace(script)
}

const macSetupScript = `#!/bin/bash
# macsetup.sh — runs in recoveryOS Terminal as root against the
# installed volumes. Creates the user, skips Setup Assistant, enables
# sshd, installs the run SSH key, sets hostname via a first-boot
# LaunchDaemon and grants passwordless sudo.
set -x
exec 2>&1

# The install names the system volume MACOS (eraseDisk APFS MACOS);
# "Macintosh HD" is kept as a fallback for hand-built targets.
TARGET=""
for v in MACOS "Macintosh HD"; do
  [ -d "/Volumes/$v/usr" ] && TARGET="/Volumes/$v" && break
done
DATA="/Volumes/Data"
export PATH="$TARGET/usr/bin:$TARGET/usr/sbin:$PATH"

log() { echo "[macsetup] $*"; }

# --- mount the installed APFS volumes -------------------------------
# recoveryOS leaves them unmounted after install; mount by name first,
# then sweep every APFS volume device we can find.
mount_target() {
  for v in MACOS "Macintosh HD" Data; do
    diskutil mount "$v" >/dev/null 2>&1 || true
  done
  if [ ! -d "$DATA" ]; then
    for d in $(diskutil apfs list 2>/dev/null |
        sed -n 's/.*APFS Volume Disk (Role):[[:space:]]*\(disk[0-9]*s[0-9]*\).*/\1/p' |
        sort -u); do
      diskutil mount "$d" >/dev/null 2>&1 || true
    done
  fi
  # last resort: every synthesized volume under the container
  for d in $(diskutil list 2>/dev/null |
      awk '$1 ~ /^disk[0-9]+$/ && $3 == "Apple_APFS" {print $1}' |
      while read c; do diskutil apfs list "$c" 2>/dev/null |
        sed -n 's/.*APFS Volume Disk (Role):[[:space:]]*\(disk[0-9]*s[0-9]*\).*/\1/p'; done |
      sort -u); do
    diskutil mount "$d" >/dev/null 2>&1 || true
  done
}
mount_target

if [ ! -d "$DATA" ]; then
  # HFS+ single-volume installs (high-sierra and older, JHFS+ wizard
  # targets): /var and /Users live on the system volume itself —
  # private/var == var via symlink, so DATA=TARGET is equivalent.
  if [ -d "$TARGET/private/var/db" ] || [ -d "$TARGET/var/db" ]; then
    log "HFS+ target — DATA=$TARGET"
    DATA="$TARGET"
  else
    log "FATAL: Data volume not found under /Volumes"
    diskutil list >&2
    exit 1
  fi
fi
if [ ! -d "$TARGET" ]; then
  log "WARN: system volume not mounted — binaries may be missing"
fi

USER="{{USER}}"
PASS="{{PASSWORD}}"
PUB="{{PUBKEY}}"
HOST="{{HOST}}"
UID_N=501
GID_N=20

DSCL() {
  command dscl -f "$DATA/private/var/db/dslocal/nodes/Default" localhost "$@"
}

# --- user account ----------------------------------------------------
user_path="/Local/Default/Users/$USER"
if ! DSCL -read "$user_path" RealName >/dev/null 2>&1; then
  log "creating user $USER"
  DSCL -create "$user_path"
  DSCL -create "$user_path" UserShell "/bin/zsh"
  DSCL -create "$user_path" RealName "$USER"
  DSCL -create "$user_path" UniqueID "$UID_N"
  DSCL -create "$user_path" PrimaryGroupID "$GID_N"
  DSCL -create "$user_path" NFSHomeDirectory "/Users/$USER"
  if [ -n "$PASS" ]; then
    ( set +x; DSCL -passwd "$user_path" "$PASS" )
  fi
  uuid=$(DSCL -read "$user_path" GeneratedUID | awk '{print $2}')
  for grp in staff admin; do
    DSCL -append "/Local/Default/Groups/$grp" GroupMembership "$USER"
    DSCL -append "/Local/Default/Groups/$grp" GroupMembers "$uuid"
  done
  # standard home skeleton; ownership fixed at the end
  cp -R "$TARGET/System/Library/User Template/Non_localized" \
     "$DATA/Users/$USER" 2>/dev/null || \
  cp -R "/System/Library/User Template/Non_localized" \
     "$DATA/Users/$USER"
fi

# --- SSH: host keys + authorized_keys + sshd enable -------------------
# Host keys first — sshd-keygen-wrapper can mint them at first boot but
# needs a TCC grant that may not take; generating them here is
# deterministic. /etc/ssh lives on the Data volume.
ssh_dir="$DATA/private/etc/ssh"
mkdir -p "$ssh_dir"
if [ ! -f "$ssh_dir/ssh_host_ed25519_key" ]; then
  "$TARGET/usr/bin/ssh-keygen" -q -t ed25519 \
    -f "$ssh_dir/ssh_host_ed25519_key" -N "" || \
  ssh-keygen -q -t ed25519 -f "$ssh_dir/ssh_host_ed25519_key" -N ""
fi
if [ ! -f "$ssh_dir/ssh_host_rsa_key" ]; then
  "$TARGET/usr/bin/ssh-keygen" -q -t rsa -b 3072 \
    -f "$ssh_dir/ssh_host_rsa_key" -N "" || \
  ssh-keygen -q -t rsa -b 3072 -f "$ssh_dir/ssh_host_rsa_key" -N ""
fi
chmod 600 "$ssh_dir"/ssh_host_*_key 2>/dev/null || true
chmod 644 "$ssh_dir"/ssh_host_*_key.pub 2>/dev/null || true
chown -R root:wheel "$ssh_dir" 2>/dev/null || true

mkdir -p "$DATA/Users/$USER/.ssh"
echo "$PUB" > "$DATA/Users/$USER/.ssh/authorized_keys"
chmod 700 "$DATA/Users/$USER/.ssh"
chmod 600 "$DATA/Users/$USER/.ssh/authorized_keys"

# launchd enable helper — flips the disabled.plist bit the same way
# System Settings > Remote Login does.
launchd_enable() {
  local svc="$1"
  local plist="$DATA/private/var/db/com.apple.xpc.launchd/disabled.plist"
  [ -f "$plist" ] || plutil -create binary1 "$plist"
  plutil -replace "$svc" -bool false "$plist" 2>/dev/null || \
    plutil -insert "$svc" -bool false "$plist"
}
launchd_enable "com.openssh.sshd"

# TCC: sshd-keygen-wrapper needs Full Disk Access to mint host keys —
# grant it in the target TCC.db (best effort; codesign/csreq may be
# absent from the recovery userland).
tcc_db="$DATA/Library/Application Support/com.apple.TCC/TCC.db"
if [ -f "$tcc_db" ] && command -v codesign >/dev/null 2>&1; then
  tcc_grant() {
    local service="$1" client="$2" ctype="$3" binary="$4"
    local req_str req_hex
    req_str=$(codesign -d -r- "$binary" 2>&1 | awk -F ' => ' '/designated/{print $2}')
    req_hex=$(echo "$req_str" | csreq -r- -b >(xxd -p | tr -d '\n'))
    sqlite3 "$tcc_db" <<SQL
INSERT OR REPLACE INTO access
(service, client, client_type, auth_value, auth_reason, auth_version, csreq, flags)
VALUES ('$service', '$client', $ctype, 2, 4, 1, X'$req_hex', 0);
SQL
  }
  tcc_grant 'kTCCServiceSystemPolicyAllFiles' \
    '/usr/libexec/sshd-keygen-wrapper' 1 \
    "$TARGET/usr/libexec/sshd-keygen-wrapper" || true
fi

# --- skip Setup Assistant --------------------------------------------
# sw_vers must come from the INSTALLED system — recoveryOS reports its
# own build, which would never match LastSeenBuddyBuildVersion.
sw_build=$("$TARGET/usr/bin/sw_vers" -buildVersion 2>/dev/null || \
  sw_vers -buildVersion 2>/dev/null || echo unknown)
sa_plist="$DATA/Users/$USER/Library/Preferences/com.apple.SetupAssistant.plist"
mkdir -p "${sa_plist%/*}"
plutil -create binary1 "$sa_plist" 2>/dev/null || true
plutil -insert LastSeenBuddyBuildVersion -string "$sw_build" "$sa_plist" 2>/dev/null || true
touch "$DATA/private/var/db/.AppleSetupDone"

# --- auto-login (only when a password exists) --------------------------
if [ -n "$PASS" ]; then
  kcpassword() {
    local passwd="$1"
    local key=(125 137 82 35 210 188 221 234 163 185 31)
    local key_len=${#key[@]} padding_multiple=12
    local passwd_bytes=() i
    for ((i = 0; i < ${#passwd}; i++)); do
      passwd_bytes+=($(printf '%d' "'${passwd:$i:1}"))
    done
    passwd_bytes+=(0)
    local passwd_len=${#passwd_bytes[@]} remainder=$((passwd_len % padding_multiple))
    if ((remainder > 0)); then
      local padding=$((padding_multiple - remainder))
      for ((i = 0; i < padding; i++)); do passwd_bytes+=(0); done
    fi
    local result=()
    for ((i = 0; i < ${#passwd_bytes[@]}; i++)); do
      result+=($((passwd_bytes[i] ^ key[i % key_len])))
    done
    for byte in "${result[@]}"; do printf '%02x' "$byte"; done
  }
  ( set +x; kcpassword "$PASS" ) | xxd -r -p > "$DATA/private/etc/kcpassword"
  chmod 600 "$DATA/private/etc/kcpassword"
  lw="$DATA/Library/Preferences/com.apple.loginwindow.plist"
  plutil -create binary1 "$lw" 2>/dev/null || true
  plutil -insert autoLoginUser -string "$USER" "$lw" 2>/dev/null || true
fi

# --- hostname via first-boot LaunchDaemon ------------------------------
# scutil must run on the live system; a LaunchDaemon does it once at
# first boot then removes itself.
mkdir -p "$DATA/Library/LaunchDaemons" "$DATA/private/var/root"
cat > "$DATA/private/var/root/qp-hostname.sh" <<'EOS'
#!/bin/sh
/usr/sbin/scutil --set Hostname {{HOST}}
/usr/sbin/scutil --set LocalHostName {{HOST}}
/usr/sbin/scutil --set ComputerName {{HOST}}
# A sleeping VM dies to every guest channel (ssh + QGA) — Energy Saver
# defaults would kill the env-check battery mid-run.
/usr/bin/pmset -a sleep 0 displaysleep 0 powernap 0 2>/dev/null || true
rm -f /Library/LaunchDaemons/com.quickprovision.hostname.plist \
      /private/var/root/qp-hostname.sh
EOS
chmod 755 "$DATA/private/var/root/qp-hostname.sh"
cat > "$DATA/Library/LaunchDaemons/com.quickprovision.hostname.plist" <<'EOS'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>com.quickprovision.hostname</string>
  <key>ProgramArguments</key><array>
    <string>/bin/sh</string><string>/private/var/root/qp-hostname.sh</string>
  </array>
  <key>RunAtLoad</key><true/>
</dict></plist>
EOS
chmod 644 "$DATA/Library/LaunchDaemons/com.quickprovision.hostname.plist"

# --- passwordless sudo -------------------------------------------------
if [ -n "$PASS" ] || true; then
  echo "$USER ALL=(ALL) NOPASSWD: ALL" >> "$DATA/private/etc/sudoers"
  mkdir -p "$DATA/private/etc/sudoers.d"
  echo "$USER ALL=(ALL) NOPASSWD: ALL" > \
    "$DATA/private/etc/sudoers.d/$USER-nopasswd"
  chmod 440 "$DATA/private/etc/sudoers.d/$USER-nopasswd"
fi

# --- ownership + sync ---------------------------------------------------
chown -R "$USER:staff" "$DATA/Users/$USER" 2>/dev/null || true
chown root:wheel "$DATA/private/etc/kcpassword" 2>/dev/null || true
# InstallAssistant-era expansion leaves ~13G of staging on the target —
# the sealed image must not carry it.
rm -rf "$TARGET/iax" "$TARGET/ia.pkg" 2>/dev/null || true
sync
echo "__MACOS_SETUP_DONE__"
shutdown -h now
`
