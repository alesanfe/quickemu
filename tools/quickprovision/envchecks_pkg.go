package main

import (
	"strings"
)

// envchecks_pkg.go — package-manager data: presence/install
// command tables, family ordering and the fallback-try script.

// pmSudo is the privilege gate prepended to package commands that
// write or lock the package database. The battery runs as the SSH
// user — on provisioned guests that is a sudoer, not root — and a
// bare `dnf makecache`/`pacman -Sy`/`pkg_add` fails EPERM, reading as
// a guest defect it isn't. Root runs the command; sudo NOPASSWD runs
// it via sudo -n; anything else runs it bare, where a real EPERM
// failure still reports honestly instead of being masked.
const pmSudo = `s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; `

// pkgCheckCmds: family → {pkg-db-coherence probe, repos-configured
// probe}. The first proves the installed system is internally
// consistent (dpkg --audit, zypper verify, xbps-pkgdb -a); the
// second that it can actually reach its repositories' config.
var pkgCheckCmds = map[string][2]string{
	"apt":    {`command -v apt-get >/dev/null 2>&1 || exit 77; s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; $s apt-get -o DPkg::Lock::Timeout=30 check -qq >/dev/null 2>&1 || { echo "apt-get check failed" >&2; $s apt-get check 2>&1 | tail -5 >&2; exit 1; }; [ -z "$(dpkg --audit 2>/dev/null)" ] || { dpkg --audit 2>/dev/null | head -5 >&2; exit 1; }; if command -v debsums >/dev/null 2>&1; then [ -z "$(debsums -c 2>/dev/null)" ] || { debsums -c 2>/dev/null | head -5 >&2; exit 1; }; fi`, `cat /etc/apt/sources.list /etc/apt/sources.list.d/* 2>/dev/null | grep -qE "^(deb|URIs)"`},
	"dnf":    {`{ command -v dnf || command -v yum || command -v tdnf; } >/dev/null 2>&1 || exit 77; dnf check >/dev/null 2>&1 || yum check >/dev/null 2>&1 || tdnf check >/dev/null 2>&1`, `ls /etc/yum.repos.d/*.repo 2>/dev/null | grep -q .`},
	"zypper": {`command -v zypper >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s zypper -n verify >/dev/null 2>&1`, `zypper repos -d 2>/dev/null | grep -qi http`},
	"pacman": {`command -v pacman >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s pacman -Dk >/dev/null 2>&1 && [ "$(pacman -Qq 2>/dev/null | wc -l)" -gt 20 ]`, `grep -qs "^\[" /etc/pacman.conf`},
	"apk":    {`command -v apk >/dev/null 2>&1 || exit 77; apk policy >/dev/null 2>&1 && [ "$(apk info 2>/dev/null | wc -l)" -gt 20 ]`, `grep -qsE "^https?://" /etc/apk/repositories`},
	"xbps":   {`command -v xbps-query >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s xbps-pkgdb -a >/dev/null 2>&1`, `grep -rsq "repository=" /etc/xbps.d /usr/share/xbps.d 2>/dev/null`},
	"emerge": {`command -v emerge >/dev/null 2>&1 || exit 77; emerge --info >/dev/null 2>&1`, `emerge --info 2>/dev/null | grep -q PORTDIR || grep -rqs "sync-uri\|location" /etc/portage/repos.conf 2>/dev/null`},
	"nix":    {`command -v nix-store >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s nix-store --verify >/dev/null 2>&1`, `[ -e /etc/nixos/configuration.nix ] || nix-channel --list 2>/dev/null | grep -q .`},
	"guix":   {`command -v guix >/dev/null 2>&1 || exit 77; guix package -I >/dev/null 2>&1`, `guix describe 2>/dev/null | grep -q .`},
	"eopkg":  {`command -v eopkg >/dev/null 2>&1 || exit 77; [ "$(eopkg li 2>/dev/null | wc -l)" -gt 20 ]`, `eopkg lr 2>/dev/null | grep -q .`},
	"aptrpm": {`command -v apt-get >/dev/null 2>&1 || exit 77; s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; $s apt-get -o DPkg::Lock::Timeout=30 check >/dev/null 2>&1`, `cat /etc/apt/sources.list /etc/apt/sources.list.d/* /etc/apt/vendors.list 2>/dev/null | grep -qE "^(rpm|deb|URIs)"`},
	"urpmi":  {`command -v rpm >/dev/null 2>&1 || exit 77; [ "$(rpm -qa 2>/dev/null | wc -l)" -gt 20 ] && { ! command -v dnf >/dev/null 2>&1 || dnf check >/dev/null 2>&1; }`, `grep -qs . /etc/urpmi/urpmi.cfg || ls /etc/yum.repos.d/*.repo 2>/dev/null | grep -q .`},
	"slack":  {`[ -d /var/log/packages ] || exit 77; [ "$(ls /var/log/packages 2>/dev/null | wc -l)" -gt 20 ]`, `grep -rsqE "^[^#]" /etc/slackpkg/mirrors 2>/dev/null || exit 77`},
	"opkg": {`command -v opkg >/dev/null 2>&1 || exit 77; [ "$(opkg list-installed 2>/dev/null | wc -l)" -gt 10 ]`,
		// Feeds layout drifted across OpenWrt releases (distfeeds.conf
		// → customfeeds.conf → consolidated opkg.conf) — grep the whole
		// /etc/opkg tree for any src/URL line instead of named paths.
		`{ cat /etc/opkg.conf 2>/dev/null; find /etc/opkg -type f -exec cat {} \; 2>/dev/null; } | grep -qE 'src/|https?://'`},
	"bsdpkg":  {`command -v pkg >/dev/null 2>&1 || exit 77; [ "$(env ASSUME_ALWAYS_YES=yes pkg info -q 2>/dev/null | wc -l)" -gt 5 ]`, `pkg -vv 2>/dev/null | grep -qi "url\|repositories" || cat /etc/pkg/*.conf /usr/local/etc/pkg/repos/*.conf 2>/dev/null | grep -qi "url\|enable.*yes"`},
	"openbsd": {`command -v pkg_info >/dev/null 2>&1 || exit 77; pkg_info -q >/dev/null 2>&1`, `grep -qs . /etc/installurl`},
	"netbsd":  {`{ command -v pkg_info || command -v pkgin; } >/dev/null 2>&1 || exit 77; pkg_info 2>/dev/null | grep -q . || pkgin list 2>/dev/null | grep -q .`, `[ -f /usr/pkg/etc/pkgin/repositories.conf ] || ls /var/db/pkg 2>/dev/null | grep -q .`},
	"ips":     {`command -v pkg >/dev/null 2>&1 || exit 77; pkg list 2>/dev/null | grep -q .`, `pkg publisher 2>/dev/null | grep -q .`},
	"tazpkg":  {`command -v tazpkg >/dev/null 2>&1 || exit 77; [ "$(tazpkg list 2>/dev/null | wc -l)" -gt 20 ]`, `grep -qs . /var/lib/tazpkg/mirror`},
	"tce":     {`command -v tce-status >/dev/null 2>&1 || exit 77; tce-status -i 2>/dev/null | grep -q .`, `grep -qs . /opt/tcemirror`},
	"petget":  {`ls /root/.packages /var/log/packages /initrd/pup_rw/var/log/packages 2>/dev/null | grep -q . || exit 77`, `exit 77`},
	"snap":    {`command -v snap >/dev/null 2>&1 || exit 77; snap list 2>/dev/null | tail -n +2 | grep -q .`, `snap version 2>/dev/null | grep -q .`},
	"ostree":  {`{ command -v rpm-ostree || command -v ostree; } >/dev/null 2>&1 || exit 77; rpm-ostree status 2>/dev/null | grep -qi state || ostree admin status 2>/dev/null | grep -q .`, `ostree remote list 2>/dev/null | grep -q . || rpm-ostree status -v 2>/dev/null | grep -qi remote`},
	"haiku":   {`command -v pkgman >/dev/null 2>&1 || exit 77; pkgman list 2>/dev/null | grep -q .`, `pkgman list-repos 2>/dev/null | grep -q .`},
	"moss":    {`command -v moss >/dev/null 2>&1 || exit 77; moss list installed 2>/dev/null | grep -q .`, `moss repo list 2>/dev/null | grep -q .`},
	"pisi":    {`command -v pisi >/dev/null 2>&1 || exit 77; pisi list-installed 2>/dev/null | grep -q .`, `pisi list-repo 2>/dev/null | grep -q .`},
	"luet":    {`command -v luet >/dev/null 2>&1 || exit 77; luet search --installed 2>/dev/null | grep -q .`, `luet repo list 2>/dev/null | grep -q .`},
	"crux":    {`command -v pkginfo >/dev/null 2>&1 || exit 77; pkginfo -i 2>/dev/null | grep -q .`, `ls /etc/ports 2>/dev/null | grep -q .`},
	"gobo":    {`ls /Programs 2>/dev/null | grep -q . || exit 77`, `[ -f /Data/Compile/Recipes ] || ls /Data/Compile 2>/dev/null | grep -q .`},
	"pakfire": {`command -v pakfire >/dev/null 2>&1 || exit 77; pakfire status >/dev/null 2>&1`, `pakfire list 2>/dev/null | grep -q .`},
}

// pkgUpdateCmds: family → {refresh, updates} — the REAL update
// path, not just db coherence: pm-refresh syncs the package index
// from its repos (apt-get update, dnf makecache, pacman -Sy,
// pkg update…), pm-updates proves an upgrade transaction resolves
// (apt-get -s upgrade, dnf check-update rc≤100, xbps-install -un,
// rpm-ostree upgrade --check…). Families whose update path is
// absent or too heavy for a probe get no entry — absence is honest.
var pkgUpdateCmds = map[string][2]string{
	"apt":    {`command -v apt-get >/dev/null 2>&1 || exit 77; s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; $s apt-get -o DPkg::Lock::Timeout=30 update -qq`, `apt-get -s upgrade >/dev/null 2>&1`},
	"aptrpm": {`command -v apt-get >/dev/null 2>&1 || exit 77; s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; $s apt-get -o DPkg::Lock::Timeout=30 update -qq || $s apt-get update`, `apt-get -s upgrade >/dev/null 2>&1`},
	"dnf": {`{ command -v dnf || command -v yum || command -v tdnf; } >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s dnf makecache --refresh >/dev/null 2>&1 || $s yum makecache >/dev/null 2>&1 || $s tdnf makecache >/dev/null 2>&1`,
		`dnf check-update >/dev/null 2>&1; rc=$?; { [ $rc -eq 0 ] || [ $rc -eq 100 ]; } || yum check-update >/dev/null 2>&1`},
	"zypper": {`command -v zypper >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s zypper -n ref`, `zypper -n --no-refresh lu >/dev/null 2>&1`},
	"pacman": {`command -v pacman >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s pacman -Sy --noconfirm`, `pacman -Qu >/dev/null 2>&1`},
	"apk":    {`command -v apk >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s apk update`, `apk upgrade --simulate >/dev/null 2>&1`},
	"xbps":   {`command -v xbps-install >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s xbps-install -S`, `xbps-install -un >/dev/null 2>&1`},
	"eopkg":  {`command -v eopkg >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s eopkg update-repo >/dev/null 2>&1 || $s eopkg ur`, `eopkg lu >/dev/null 2>&1`},
	"emerge": {`command -v emerge >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s emerge --sync --quiet`, `emerge -pvq --update @world >/dev/null 2>&1`},
	"nix":    {`command -v nix-channel >/dev/null 2>&1 || exit 77; nix-channel --update >/dev/null 2>&1`, `nix-env -q >/dev/null 2>&1`},
	"guix":   {`command -v guix >/dev/null 2>&1 || exit 77; guix pull --quiet >/dev/null 2>&1`, `guix package -I >/dev/null 2>&1`},
	"urpmi": {`command -v rpm >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s dnf makecache >/dev/null 2>&1 || $s urpmi.update -a >/dev/null 2>&1`,
		`dnf check-update >/dev/null 2>&1; rc=$?; { [ $rc -eq 0 ] || [ $rc -eq 100 ]; } || urpmq --auto-select >/dev/null 2>&1`},
	"slack":   {`command -v slackpkg >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s slackpkg update`, `slackpkg check-updates >/dev/null 2>&1`},
	"opkg":    {`command -v opkg >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s opkg update`, `opkg list-upgradable >/dev/null 2>&1`},
	"bsdpkg":  {`command -v pkg >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s env ASSUME_ALWAYS_YES=yes pkg update -q`, `env ASSUME_ALWAYS_YES=yes pkg upgrade -n >/dev/null 2>&1`},
	"openbsd": {`command -v syspatch >/dev/null 2>&1 || command -v pkg_add >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s syspatch -c >/dev/null 2>&1 || $s pkg_add -n -u >/dev/null 2>&1`, `syspatch -c 2>/dev/null | grep -qc . || pkg_info -u 2>/dev/null | head -1 | grep -q . || exit 77`},
	"netbsd":  {`{ command -v pkgin || command -v pkg_add; } >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s pkgin update >/dev/null 2>&1 || exit 77`, `pkgin -n upgrade >/dev/null 2>&1 || exit 77`},
	"ips":     {`command -v pkg >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s pkg refresh --full`, `pkg update -nv >/dev/null 2>&1`},
	"tazpkg":  {`command -v tazpkg >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s tazpkg recharge`, `tazpkg list --upgradeable >/dev/null 2>&1 || exit 77`},
	"snap":    {`command -v snap >/dev/null 2>&1 || exit 77; snap refresh --list >/dev/null 2>&1`, `snap list >/dev/null 2>&1`},
	"ostree":  {`command -v rpm-ostree >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s rpm-ostree upgrade --check >/dev/null 2>&1`, `rpm-ostree status >/dev/null 2>&1`},
	"haiku":   {`command -v pkgman >/dev/null 2>&1 || exit 77; pkgman refresh`, `pkgman update --check >/dev/null 2>&1 || exit 77`},
	"moss":    {`command -v moss >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s moss sync >/dev/null 2>&1`, `moss list installed >/dev/null 2>&1`},
	"pisi":    {`command -v pisi >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s pisi update-repo >/dev/null 2>&1`, `pisi list-upgradable >/dev/null 2>&1 || exit 77`},
	"luet":    {`command -v luet >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s luet repo update >/dev/null 2>&1`, `luet upgrade --pretend >/dev/null 2>&1 || exit 77`},
	"crux":    {`command -v ports >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s ports -u >/dev/null 2>&1`, `pkginfo -i >/dev/null 2>&1`},
	"pakfire": {`command -v pakfire >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s pakfire update >/dev/null 2>&1`, `pakfire list upgrade >/dev/null 2>&1 || exit 77`},
}

// familyPMOrder maps each osFamily to the pm keywords its guests
// try FIRST — providers that emit fallback install loops (live-clone's
// chroot post-script, which can't SSH-probe) reorder candidates so a
// debian guest's first try is apt, a void guest's first try is xbps.
// The remaining pms still follow as fallback: family knowledge is a
// prior, never a gate — a derivative reporting its base gets both.
var familyPMOrder = map[string][]string{
	"apt": {"apt"}, "aptrpm": {"apt"}, "dnf": {"dnf", "yum", "tdnf"},
	"zypper": {"zypper"}, "pacman": {"pacman"}, "apk": {"apk"},
	"xbps": {"xbps"}, "eopkg": {"eopkg"}, "urpmi": {"urpmi", "dnf", "yum"},
	"emerge": {"emerge"}, "tazpkg": {"tazpkg"}, "bsdpkg": {"pkg"},
	"openbsd": {"pkg_add"}, "netbsd": {"pkgin", "pkg_add"},
	"ips": {"pkg"}, "slack": {"slackpkg"}, "opkg": {"opkg"},
	"nix": {"nix-env"}, "guix": {"guix"}, "pisi": {"pisi"},
}

// pmInstallTries: purpose → ordered (pm, command) pairs — the
// canonical try-list the family ordering shuffles. Every pm a
// live-clone target can ship belongs here; providers keep the
// shotgun fallback but no longer pay six doomed tries before the
// right one.
var pmInstallTries = map[string][][2]string{
	"sshd": {
		{"apt", `sed -i -e '/cdrom:/d' -e '/cdrom\//d' -e '/live\/medium/d' -e '/casper\/medium/d' /etc/apt/sources.list /etc/apt/sources.list.d/*.list 2>/dev/null; for f in /etc/apt/sources.list.d/*.sources; do [ -f "$f" ] && { awk 'BEGIN{RS="";ORS="\n\n"} !/live\/medium|cdrom:|casper\/medium/' "$f" > "$f.qp" && mv "$f.qp" "$f" || rm -f "$f.qp"; }; done; mkdir -p /var/cache/apt/archives/partial /var/lib/apt/lists/partial 2>/dev/null; apt-get install -y --allow-downgrades openssh-server || { (apt-get --allow-releaseinfo-change -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update 2>/dev/null || apt-get -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update) || { sed -i -e 's|deb\.debian\.org|archive.debian.org|g' -e 's|security\.debian\.org|archive.debian.org|g' -e 's|archive\.ubuntu\.com|old-releases.ubuntu.com|g' -e 's|security\.ubuntu\.com|old-releases.ubuntu.com|g' /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources 2>/dev/null; (apt-get --allow-releaseinfo-change -o Acquire::Check-Valid-Until=false -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update 2>/dev/null || apt-get -o Acquire::Check-Valid-Until=false -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update) || true; }; apt-get install -y --allow-downgrades openssh-server; }`},
		{"pacman", `pacman -Sy --noconfirm openssh`},
		{"dnf", `dnf install -y openssh-server`},
		{"yum", `yum install -y openssh-server`},
		{"zypper", `zypper --non-interactive install openssh`},
		{"xbps", `xbps-install -Sy openssh`},
		{"apk", `apk add openssh`},
		{"eopkg", `eopkg install -y --ignore-dependency --ignore-file-conflicts openssh-server`},
		{"urpmi", `urpmi --auto openssh-server`},
		{"tazpkg", `tazpkg -gi openssh`},
		{"emerge", `emerge -1 net-misc/openssh`},
		{"pisi", `pisi install -y openssh || pisi install -y openssh-server`},
		{"pkg", `env ASSUME_ALWAYS_YES=yes pkg install -y openssh`},
		{"pkg_add", `pkg_add openssh`},
		{"pkgin", `pkgin -y install openssh`},
		{"opkg", `opkg update && opkg install openssh`},
		{"slackpkg", `slackpkg -batch=on -default_answer=y install openssh`},
		{"tdnf", `tdnf install -y openssh`},
	},
	"qga": {
		{"apt", `sed -i -e '/cdrom:/d' -e '/cdrom\//d' -e '/live\/medium/d' -e '/casper\/medium/d' /etc/apt/sources.list /etc/apt/sources.list.d/*.list 2>/dev/null; for f in /etc/apt/sources.list.d/*.sources; do [ -f "$f" ] && { awk 'BEGIN{RS="";ORS="\n\n"} !/live\/medium|cdrom:|casper\/medium/' "$f" > "$f.qp" && mv "$f.qp" "$f" || rm -f "$f.qp"; }; done; mkdir -p /var/cache/apt/archives/partial /var/lib/apt/lists/partial 2>/dev/null; apt-get install -y --allow-downgrades qemu-guest-agent || { (apt-get --allow-releaseinfo-change -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update 2>/dev/null || apt-get -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update) || { sed -i -e 's|deb\.debian\.org|archive.debian.org|g' -e 's|security\.debian\.org|archive.debian.org|g' -e 's|archive\.ubuntu\.com|old-releases.ubuntu.com|g' -e 's|security\.ubuntu\.com|old-releases.ubuntu.com|g' /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources 2>/dev/null; (apt-get --allow-releaseinfo-change -o Acquire::Check-Valid-Until=false -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update 2>/dev/null || apt-get -o Acquire::Check-Valid-Until=false -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update) || true; }; apt-get install -y --allow-downgrades qemu-guest-agent; }`},
		{"pacman", `pacman -Sy --noconfirm qemu-guest-agent`},
		{"dnf", `dnf install -y qemu-guest-agent`},
		{"zypper", `zypper --non-interactive install qemu-guest-agent`},
		{"xbps", `xbps-install -Sy qemu-guest-agent`},
		{"apk", `apk add qemu-guest-agent`},
		{"eopkg", `eopkg install -y --ignore-dependency --ignore-file-conflicts qemu-guest-agent`},
		{"urpmi", `urpmi --auto qemu-guest-agent`},
		{"emerge", `emerge -1 app-emulation/qemu-guest-agent`},
		{"pkg", `env ASSUME_ALWAYS_YES=yes pkg install -y qemu-guest-agent`},
		{"pkg_add", `pkg_add qemu-guest-agent`},
		{"pkgin", `pkgin -y install qemu-guest-agent`},
		{"opkg", `opkg update && opkg install qemu-guest-agent`},
		{"slackpkg", `slackpkg -batch=on -default_answer=y install qemu-guest-agent`},
		{"tdnf", `tdnf install -y qemu-guest-agent`},
		{"pisi", `pisi install -y qemu-guest-agent`},
	},
	"grub": {
		{"apt", `sed -i -e '/cdrom:/d' -e '/cdrom\//d' -e '/live\/medium/d' -e '/casper\/medium/d' /etc/apt/sources.list /etc/apt/sources.list.d/*.list 2>/dev/null; for f in /etc/apt/sources.list.d/*.sources; do [ -f "$f" ] && { awk 'BEGIN{RS="";ORS="\n\n"} !/live\/medium|cdrom:|casper\/medium/' "$f" > "$f.qp" && mv "$f.qp" "$f" || rm -f "$f.qp"; }; done; mkdir -p /var/cache/apt/archives/partial /var/lib/apt/lists/partial 2>/dev/null; apt-get install -y --allow-downgrades grub-pc-bin grub2-common || { (apt-get --allow-releaseinfo-change -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update 2>/dev/null || apt-get -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update) || { sed -i -e 's|deb\.debian\.org|archive.debian.org|g' -e 's|security\.debian\.org|archive.debian.org|g' -e 's|archive\.ubuntu\.com|old-releases.ubuntu.com|g' -e 's|security\.ubuntu\.com|old-releases.ubuntu.com|g' /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources 2>/dev/null; (apt-get --allow-releaseinfo-change -o Acquire::Check-Valid-Until=false -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update 2>/dev/null || apt-get -o Acquire::Check-Valid-Until=false -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30 update) || true; }; apt-get install -y --allow-downgrades grub-pc-bin grub2-common; }`},
		{"pacman", `pacman -Sy --noconfirm grub`},
		{"dnf", `dnf install -y grub2-pc`},
		{"yum", `yum install -y grub2-pc`},
		{"zypper", `zypper --non-interactive install grub2-i386-pc`},
		{"xbps", `xbps-install -Sy grub`},
		{"apk", `apk add grub-bios`},
		{"eopkg", `eopkg install -y --ignore-dependency --ignore-file-conflicts grub`},
		{"urpmi", `urpmi --auto grub`},
		{"emerge", `emerge -1 sys-boot/grub`},
		{"slackpkg", `slackpkg -batch=on -default_answer=y install grub`},
		{"tdnf", `tdnf install -y grub2`},
		{"pisi", `pisi install -y grub2 || pisi install -y grub-pc || pisi install -y grub`},
	},
}

// pmTryScript renders one `for try in ...` loop ordered by the OS's
// family — expected pm(s) first, the canonical rest after. Missing
// families keep canonical order (generic try-all, same as before).
func pmTryScript(osName, purpose string) string {
	rows, ok := pmInstallTries[purpose]
	if !ok || len(rows) == 0 {
		return ""
	}
	seen := map[string]bool{}
	var ordered [][2]string
	for _, pm := range familyPMOrder[osFamily[osName]] {
		for _, r := range rows {
			if r[0] == pm && !seen[pm] {
				ordered = append(ordered, r)
				seen[pm] = true
			}
		}
	}
	for _, r := range rows {
		if !seen[r[0]] {
			ordered = append(ordered, r)
		}
	}
	var b strings.Builder
	b.WriteString("for try in")
	for i, r := range ordered {
		b.WriteString(" \"" + r[1] + "\"")
		if i < len(ordered)-1 {
			b.WriteString(" \\\n             ")
		}
	}
	b.WriteString("; do\n" +
		// stdout joins stderr in the capture file: apt/dnf report
		// their real errors (Err:/E:/Cannot) on stdout, so a
		// stderr-only capture leaves /tmp/qp-pm.err empty and the
		// FAIL marker undiagnosable (nitrux nosshd, crunchbang).
		"  # stderr+stdout land in /tmp so a total failure shows WHY.\n" +
		"  sh -c \"$try\" >/tmp/qp-pm.err 2>&1 && break ||\n" +
		// Redirect order matters: `>&2 2>/dev/null` sends tail's
		// stdout to the script's stderr (serial) BEFORE fd2 is
		// silenced — `2>/dev/null >&2` points stdout at the
		// just-nulled fd2 and swallows the diagnostic entirely.
		"    tail -2 /tmp/qp-pm.err >&2 2>/dev/null\n" +
		"done")
	return b.String()
}

// pmInstallCmds: family → install+remove of `ed`, the POSIX editor
// shipped by every major base repo — a full real transaction cycle.
// Only families actually reachable through osFamily; repos where
// ed availability is uncertain get an availability guard → rc77.
var pmInstallCmds = map[string]string{
	"apt":    `command -v apt-get >/dev/null 2>&1 || exit 77; apt-cache policy ed 2>/dev/null | grep -q 'Candidate: [0-9]' || exit 77; s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; $s apt-get -o DPkg::Lock::Timeout=60 install -y ed >/dev/null 2>&1 && $s apt-get -o DPkg::Lock::Timeout=30 remove -y ed >/dev/null 2>&1`,
	"aptrpm": `command -v apt-get >/dev/null 2>&1 || exit 77; apt-cache policy ed 2>/dev/null | grep -q 'Candidate: [0-9]' || exit 77; s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; $s apt-get -o DPkg::Lock::Timeout=60 install -y ed >/dev/null 2>&1 && $s apt-get -o DPkg::Lock::Timeout=30 remove -y ed >/dev/null 2>&1`,
	"dnf":    `command -v dnf >/dev/null 2>&1 || command -v yum >/dev/null 2>&1 || command -v tdnf >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s dnf install -y ed >/dev/null 2>&1 || $s yum install -y ed >/dev/null 2>&1 || $s tdnf install -y ed >/dev/null 2>&1; { rpm -q ed >/dev/null 2>&1 || dpkg -s ed >/dev/null 2>&1; } && { $s dnf remove -y ed >/dev/null 2>&1 || $s yum remove -y ed >/dev/null 2>&1 || $s tdnf remove -y ed >/dev/null 2>&1; }`,
	// Immutability probe: /usr unwritable-by-root (ro mount or immutable
	// attr — kairos/microos-class) means no real install is possible →
	// honest n/a. Runs only when we can elevate; otherwise the install
	// attempt below decides, same as before.
	"zypper": `command -v zypper >/dev/null 2>&1 || exit 77; ` + pmSudo +
		`{ [ "$(id -u)" = 0 ] || [ -n "$s" ]; } && ` +
		`{ $s sh -c 'touch /usr/.qpw 2>/dev/null && rm -f /usr/.qpw' || exit 77; }; ` +
		`$s zypper -n in -y ed >/dev/null 2>&1 && $s zypper -n rm -y ed >/dev/null 2>&1`,
	"pacman": `command -v pacman >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s pacman -S --noconfirm ed >/dev/null 2>&1 && $s pacman -R --noconfirm ed >/dev/null 2>&1`,
	"apk":    pmSudo + `$s apk add ed >/dev/null 2>&1 && $s apk del ed >/dev/null 2>&1`,
	"xbps":   pmSudo + `$s xbps-install -y ed >/dev/null 2>&1 && $s xbps-remove -y ed >/dev/null 2>&1`,
	"emerge": pmSudo + `$s emerge --quiet-build=y ed >/dev/null 2>&1 && $s emerge -C ed >/dev/null 2>&1`,
	// ROSA's urpmi media occasionally lack 'ed' (or carry it only as a
	// dep) — walk a few tiny candidates like the openbsd row does.
	"urpmi": pmSudo + `for p in ed nano words sl; do $s urpmi --auto $p >/dev/null 2>&1 && $s urpme $p --auto >/dev/null 2>&1 && exit 0; done; exit 1`,
	// opkg needs `update` first — fresh OpenWrt ships empty
	// /var/opkg-lists, so install alone reports "unknown package".
	"opkg":  `command -v opkg >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s opkg update >/dev/null 2>&1; $s opkg install ed >/dev/null 2>&1 && $s opkg remove ed >/dev/null 2>&1`,
	"slack": pmSudo + `$s slackpkg -batch=on -default_answer=y install ed >/dev/null 2>&1 && $s slackpkg -batch=on -default_answer=y remove ed >/dev/null 2>&1`,
	// Fresh BSDs bootstrap pkg but carry no repo metadata — `pkg
	// update` fetches it or install finds nothing (freebsd cluster).
	"bsdpkg":  `command -v pkg >/dev/null 2>&1 || exit 77; ` + pmSudo + `$s env ASSUME_ALWAYS_YES=yes pkg update >/dev/null 2>&1; $s env ASSUME_ALWAYS_YES=yes pkg install -y ed >/dev/null 2>&1 && $s env ASSUME_ALWAYS_YES=yes pkg delete -y ed >/dev/null 2>&1`,
	"openbsd": pmSudo + `for p in figlet sl; do $s pkg_add -I $p >/dev/null 2>&1 && $s pkg_delete -I $p >/dev/null 2>&1 && exit 0; done; exit 1`,
	"ips":     `pkg list -a ed 2>/dev/null | grep -q ed || exit 77; ` + pmSudo + `$s pkg install --accept ed >/dev/null 2>&1 && $s pkg uninstall ed >/dev/null 2>&1`,
	"pisi":    `pisi search ed 2>/dev/null | grep -q ed || exit 77; ` + pmSudo + `$s pisi install -y ed >/dev/null 2>&1 && $s pisi remove -y ed >/dev/null 2>&1`,
}
