package main

// purposes.go: development-environment roles — provision.purposes
// names what the VM is FOR and the loader splices each role's
// packages, install-if-absent toolchain commands, resource floors
// and smoke-test checks into the concrete profile. Package names
// are canonical (Debian-ish) and translate per detected manager —
// pkgInstallCmd consumes the guest's real name.

import (
	"encoding/base64"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// vmPurpose is one role's contribution to the profile.
type vmPurpose struct {
	desc     string
	packages []string      // canonical names → pkgTranslate at install
	services []string      // enable+start via detected init
	commands []ProvCommand // toolchain installs — idempotent, run as login user
	checks   []VerifyCheck // presence (required) + smoke (mostly warning)
	needsEnv []string      // env vars the role's commands consume — spliced into provision.env so the runner exports them (values resolve host-side, never in TOML)
	// platforms widens the generated commands/checks past the linux
	// default — only for roles whose install path (brew/pkg name
	// translations + installer script) and probes are genuinely
	// portable, so a macOS/BSD guest gets the platform list instead of a
	// blanket notApplicable.
	platforms []string
	minCPUs   int // resource floor — raises, never lowers
	minGiB    int
}

// steamcmdBootstrapRun installs the steamcmd client when the distro
// package is absent — the official tarball self-extracts into
// ~/steamcmd (steamcmd.sh wrapper + linux32/linux64 binaries).
const steamcmdBootstrapRun = `command -v steamcmd >/dev/null 2>&1 || ` +
	`{ mkdir -p "$HOME/steamcmd" && cd "$HOME/steamcmd" && ` +
	`curl -fsSL https://steamcdn-a.akamaihd.net/client/installer/steamcmd_linux.tar.gz | tar xz; }`

// steamcmdBinExpr resolves the steamcmd entrypoint across the
// package layout (/usr/games), the script layout (~/steamcmd) and a
// bare PATH install — SC degrades to "steamcmd" when nothing is
// found so the caller fails honestly instead of silently skipping.
const steamcmdBinExpr = `SC="steamcmd"; ` +
	`command -v steamcmd >/dev/null 2>&1 || ` +
	`{ [ -x /usr/games/steamcmd.sh ] && SC="/usr/games/steamcmd.sh"; ` +
	`[ -x "$HOME/steamcmd/steamcmd.sh" ] && SC="$HOME/steamcmd/steamcmd.sh"; ` +
	`[ -x "$HOME/steamcmd/linux64/steamcmd" ] && SC="$HOME/steamcmd/linux64/steamcmd"; }; `

// steamcmdAppUpdate returns the anonymous +app_update … validate
// +quit sequence for a dedicated-server depot — validate keeps
// partial downloads consistent across re-runs.
func steamcmdAppUpdate(dir, appid string) string {
	return steamcmdBinExpr + `mkdir -p ` + dir +
		` && "$SC" +force_install_dir ` + dir +
		` +login anonymous +app_update ` + appid + ` validate +quit`
}

// steamAppIDRun seeds steam_appid.txt (Valve dedicated servers need
// it to resolve depots without a client login) and verifies the
// content stuck.
func steamAppIDRun(dir, appid string) string {
	return `cd ` + dir + ` && { test -f steam_appid.txt || echo ` + appid +
		` > steam_appid.txt; } && grep -q '^` + appid + `$' steam_appid.txt`
}

// gameStartScript drops an executable launcher — the body rides
// base64 so quoting and $VARS survive the SSH hop intact and only
// expand when the operator actually runs the script.
func gameStartScript(dir, file, body string) ProvCommand {
	return ProvCommand{Name: file + "-script",
		Run: `mkdir -p ` + dir + ` && echo ` +
			base64.StdEncoding.EncodeToString([]byte(body)) +
			` | base64 -d > ` + dir + `/` + file +
			` && chmod +x ` + dir + `/` + file}
}

// dirWritableCheck is the shared "the server can actually write its
// data" atom — mkdir + touch + rm proves it end to end.
func dirWritableCheck(name, dir string, severity string) VerifyCheck {
	return VerifyCheck{Name: name, Type: "chain", Severity: severity,
		Steps: []VerifyCheck{
			{Name: "mkdir", Run: `mkdir -p ` + dir},
			{Name: "touch", Run: `touch ` + dir + `/.qp-w`},
			{Name: "rm", Run: `rm ` + dir + `/.qp-w`},
		}}
}

// portFreeCheck warns when a game port is already bound — the
// server cannot start until the squatter moves.
func portFreeCheck(name string, ports string, severity string) VerifyCheck {
	return VerifyCheck{Name: name, Type: "command", Severity: severity,
		Run: "! ss -lntup 2>/dev/null | grep -qE ':(" + ports + ") '"}
}

// gameBootCommand is the opt-in boot probe: QP_GAME_BOOT=1 launches
// the server detached in tmux (survives the SSH session) and drops a
// marker file the verify phase reads. Unset/empty leaves the VM
// untouched — booting game servers costs real RAM and first-boot
// world-gen can take minutes, so it is never implicit.
func gameBootCommand(name, session, start string) ProvCommand {
	return ProvCommand{Name: "boot",
		Run: `[ "${QP_GAME_BOOT:-}" = "1" ] && { tmux new-session -d -s ` + session + ` ` + start +
			`; touch "$HOME/.qp-boot-` + name + `"; } || true`}
}

// gameBootCheck verifies the booted server actually listens on its
// game ports — the marker gates it so a disabled boot-smoke reports
// "disabled" instead of failing. Retries+timeout give slow world-gen
// boots room; the server is LEFT RUNNING (that is the point of the
// probe — the operator gets a live server, not a stopped one).
func gameBootCheck(name, ports string, timeoutSec, retries int) VerifyCheck {
	return VerifyCheck{Name: "listening", Type: "command",
		Severity: "warning", TimeoutSec: timeoutSec, Retries: retries,
		Run: `if [ -f "$HOME/.qp-boot-` + name + `" ]; then ` +
			"ss -lntup 2>/dev/null | grep -qE ':(" + ports + ") ' || " +
			`{ echo "boot-smoke: no listener on ` + ports + `"; exit 1; }; ` +
			`else echo "boot-smoke disabled (QP_GAME_BOOT!=1)"; fi`}
}

// composeFileRun renders the canonical "drop a docker-compose.yml under
// $HOME/<dir>" provision command — mkdir + quoted heredoc so compose
// YAML stays literal (no shell expansion of $VARS inside it). yaml must
// end with a newline; the terminator lands on its own line.
func composeFileRun(dir, yaml string) string {
	return `mkdir -p "$HOME/` + dir + `" && cat > "$HOME/` + dir +
		`/docker-compose.yml" <<'YAML'` + "\n" + yaml + `YAML` + "\n"
}

// purposes is the role catalogue. Checks prefix their names with the
// role so a profile can declare plain names without colliding.
var purposes = buildPurposes()

// buildPurposes returns the role catalogue. It is a function,
// not a package-level literal, so the composite expression is
// instrumented: var initializers run before hit accounting
// starts and mutation tools report every mutant inside as
// NOT COVERED.
func buildPurposes() map[string]vmPurpose {
	m := make(map[string]vmPurpose, 74)
	for _, part := range []map[string]vmPurpose{
		purposes_dev(), purposes_desktop(), purposes_server(),
		purposes_gameserver(), purposes_infra(), purposes_sec(), purposes_lab(),
	} {
		for k, v := range part {
			m[k] = v
		}
	}
	return m
}

// pkgAliases maps a canonical (Debian-ish) package name to the
// guest manager's real names — one canonical may expand to several
// (build-essential → base-devel) or drop when the feature ships in
// the base image (python3-venv → stdlib venv on Fedora). Translation
// applies to every provisioned name: a user declaring "g++" means
// "the C++ compiler", not a literal string match — on Fedora that IS
// gcc-c++.
var pkgAliases = map[string]map[string][]string{
	"dnf": {
		"build-essential": {"gcc", "gcc-c++", "make"},
		"g++":             {"gcc-c++"},
		"libgtk-3-dev":    {"gtk3-devel"},
		"pkg-config":      {"pkgconf"},
		"python3-venv":    nil, // venv+ensurepip ride in python3 itself
		"docker":          {"docker"},
		"docker-compose":  {"docker-compose"},
		"golang":          {"golang"},
		"libicu":          {"libicu"},
		"ninja-build":     {"ninja-build"},
		"xz-utils":        {"xz"},
		"default-jdk":     {"java-17-openjdk-devel"},
		"tshark":          {"wireshark-cli"},
		"netcat-openbsd":  {"nmap-ncat"},
		"qemu-system-x86": {"qemu-system-x86"},
		"qemu-utils":      {"qemu-img"},
		"cpu-checker":     nil, // /dev/kvm check needs no package
		"iproute2":        {"iproute"},
		// purposes extendidos — divergencias rpm/deb/arch
		"postgresql":                {"postgresql-server"},
		"postgresql-client":         {"postgresql"},
		"nfs-kernel-server":         {"nfs-utils"},
		"krb5-user":                 {"krb5-workstation"},
		"dnsutils":                  {"bind-utils"},
		"gddrescue":                 {"ddrescue"},
		"libimage-exiftool-perl":    {"perl-Image-ExifTool"},
		"smbclient":                 {"samba-client"},
		"mono-runtime":              {"mono-core"},
		"mesa-utils":                {"glx-utils"},
		"imagemagick":               {"ImageMagick"},
		"auditd":                    {"audit"},
		"volatility3":               {"python3-volatility3"},
		"hashdeep":                  {"md5deep"},
		"printer-driver-gutenprint": {"gutenprint-cups"},
		"dpkg-dev":                  {"rpmdevtools"},
		"jackd2":                    {"jack-audio-connection-kit"},
		"lua5.4":                    {"lua"},
		"cron":                      {"cronie"},
		"sane-utils":                {"sane-backends"},
		"nvme-cli":                  {"nvme-cli"},
		"cifs-utils":                {"cifs-utils"},

		"php-fpm":           {"php-fpm"},
		"php-mbstring":      {"php-mbstring"},
		"php-xml":           {"php-xml"},
		"php-curl":          nil, // in php-common
		"php-zip":           {"php-pecl-zip"},
		"php-gd":            {"php-gd"},
		"php-mysql":         {"php-mysqlnd"},
		"php-pgsql":         {"php-pgsql"},
		"ruby-dev":          {"ruby-devel"},
		"python3-sklearn":   {"python3-scikit-learn"},
		"gcc-arm-none-eabi": {"arm-none-eabi-gcc-cs"},
		"libssl-dev":        {"openssl-devel"},
		"zlib1g-dev":        {"zlib-devel"},
		"libffi-dev":        {"libffi-devel"},
		"xvfb":              {"xorg-x11-server-Xvfb"},
		"x11-xserver-utils": nil, // xset is optional hardening only
		"nodm":              nil,
		"tigervnc-viewer":   {"tigervnc"},
		"kubectl":           {"kubernetes-client"},
		"slapd":             {"openldap-servers"},
		"ldap-utils":        {"openldap-clients"},
		"dovecot-imapd":     {"dovecot"},
		"mailutils":         {"mailx"},
		"mosquitto-clients": {"mosquitto"},
		"v4l2loopback-dkms": nil, // rpmfusion akmod-v4l2loopback
	},
	"zypper": {
		"build-essential":        {"gcc", "gcc-c++", "make"},
		"g++":                    {"gcc-c++"},
		"libgtk-3-dev":           {"gtk3-devel"},
		"pkg-config":             {"pkgconf"},
		"python3-venv":           nil,
		"golang":                 {"go"},
		"libicu":                 {"libicu"},
		"ninja-build":            {"ninja"},
		"xz-utils":               {"xz"},
		"default-jdk":            {"java-17-openjdk-devel"},
		"tshark":                 {"wireshark"},
		"netcat-openbsd":         {"netcat-openbsd"},
		"qemu-system-x86":        {"qemu-x86"},
		"qemu-utils":             {"qemu-tools"},
		"cpu-checker":            nil,
		"postgresql-client":      {"postgresql"},
		"nfs-kernel-server":      {"nfs-kernel-server"},
		"krb5-user":              {"krb5-client"},
		"dnsutils":               {"bind-utils"},
		"gddrescue":              {"ddrescue"},
		"libimage-exiftool-perl": {"exiftool"},
		"smbclient":              {"samba-client"},
		"mono-runtime":           {"mono-core"},
		"imagemagick":            {"ImageMagick"},
		"auditd":                 {"audit"},
		"dpkg-dev":               {"dpkg"},
		"jackd2":                 {"jack2"},
		"lua5.4":                 {"lua54"},
		"cron":                   {"cron"},
		"sane-utils":             {"sane-backends"},

		"php-cli":           {"php8"},
		"php-fpm":           {"php8-fpm"},
		"php-mbstring":      nil,
		"php-xml":           nil,
		"php-curl":          nil,
		"php-zip":           nil,
		"php-gd":            nil,
		"php-mysql":         nil,
		"php-pgsql":         nil,
		"composer":          nil,
		"ruby-dev":          {"ruby-devel"},
		"bundler":           nil, // gem covers it
		"libssl-dev":        {"libopenssl-devel"},
		"zlib1g-dev":        {"zlib-devel"},
		"libffi-dev":        {"libffi-devel"},
		"python3-sklearn":   {"python3-scikit-learn"},
		"gcc-arm-none-eabi": nil,
		"xvfb":              nil,
		"x11-xserver-utils": nil,
		"nodm":              nil,
		"tigervnc-viewer":   {"tigervnc"},
		"kubectl":           nil, // binary install covers it
		"slapd":             {"openldap2"},
		"ldap-utils":        {"openldap2-client"},
		"dovecot-imapd":     {"dovecot"},
		"mailutils":         {"mailx"},
		"mosquitto-clients": {"mosquitto"},
		"v4l2loopback-dkms": nil,
	},
	"pacman": {
		"build-essential":           {"base-devel"},
		"g++":                       {"gcc"},
		"python3-pip":               {"python-pip"},
		"python3-venv":              nil,
		"golang":                    {"go"},
		"libgtk-3-dev":              {"gtk3"},
		"pkg-config":                {"pkgconf"},
		"docker":                    {"docker"},
		"docker-compose":            {"docker-compose"},
		"libicu":                    {"icu"},
		"ninja-build":               {"ninja"},
		"xz-utils":                  {"xz"},
		"default-jdk":               {"jdk-openjdk"},
		"tshark":                    {"wireshark-cli"},
		"netcat-openbsd":            {"openbsd-netcat"},
		"qemu-system-x86":           {"qemu-full"},
		"qemu-utils":                nil, // rides in qemu-full
		"cpu-checker":               nil,
		"postgresql-client":         nil, // in postgresql
		"nfs-kernel-server":         {"nfs-utils"},
		"krb5-user":                 {"krb5"},
		"dnsutils":                  {"bind"},
		"gddrescue":                 {"ddrescue"},
		"libimage-exiftool-perl":    {"perl-image-exiftool"},
		"smbclient":                 {"samba"},
		"mono-runtime":              {"mono"},
		"auditd":                    {"audit"},
		"p7zip":                     {"7zip"},
		"jackd2":                    {"jack2"},
		"lua5.4":                    {"lua54"},
		"cron":                      {"cronie"},
		"libreoffice":               {"libreoffice-fresh"},
		"cifs-utils":                {"cifs-utils"},
		"printer-driver-gutenprint": {"gutenprint"},

		"php-cli":             {"php"},
		"php-fpm":             {"php-fpm"},
		"php-mbstring":        nil, // exts ride in php
		"php-xml":             nil,
		"php-curl":            nil,
		"php-zip":             nil,
		"php-gd":              {"php-gd"},
		"php-mysql":           nil,
		"php-pgsql":           {"php-pgsql"},
		"bundler":             {"bundler"},
		"libssl-dev":          nil, // openssl is base
		"zlib1g-dev":          nil, // zlib is base
		"libffi-dev":          nil, // libffi is base
		"ruby-dev":            nil,
		"python3-numpy":       {"python-numpy"},
		"python3-pandas":      {"python-pandas"},
		"python3-sklearn":     {"python-scikit-learn"},
		"python3-matplotlib":  {"python-matplotlib"},
		"gcc-arm-none-eabi":   {"arm-none-eabi-gcc"},
		"xvfb":                {"xorg-server-xvfb"},
		"x11-xserver-utils":   {"xorg-xset"},
		"nodm":                nil,
		"tigervnc-viewer":     {"tigervnc"},
		"slapd":               {"openldap"},
		"ldap-utils":          nil, // in openldap
		"dovecot-imapd":       {"dovecot"},
		"mailutils":           {"s-nail"},
		"transmission-daemon": {"transmission-cli"},
		"mosquitto-clients":   {"mosquitto"},
		"minikube-unused":     nil,
	},
	"apk": {
		"build-essential":        {"build-base"},
		"g++":                    {"g++"},
		"python3-pip":            {"py3-pip"},
		"python3-venv":           nil,
		"golang":                 {"go"},
		"libgtk-3-dev":           {"gtk+3.0-dev"},
		"pkg-config":             {"pkgconf"},
		"libicu":                 {"icu"},
		"ninja-build":            {"ninja"},
		"xz-utils":               {"xz"},
		"default-jdk":            {"openjdk17"},
		"tshark":                 {"tshark"},
		"netcat-openbsd":         {"netcat-openbsd"},
		"qemu-system-x86":        {"qemu-system-x86_64"},
		"qemu-utils":             {"qemu-img"},
		"cpu-checker":            nil,
		"postgresql-client":      {"postgresql-client"},
		"nfs-kernel-server":      {"nfs-utils"},
		"krb5-user":              {"krb5"},
		"dnsutils":               {"bind-tools"},
		"gddrescue":              {"ddrescue"},
		"libimage-exiftool-perl": {"perl-image-exiftool"},
		"smbclient":              {"samba-client"},
		"auditd":                 {"audit"},
		"p7zip":                  {"7z"},
		"jackd2":                 {"jack"},
		"cron":                   {"dcron"},
		"sane-utils":             {"sane-backends"},

		"php-cli":            {"php83"},
		"php-fpm":            {"php83-fpm"},
		"php-mbstring":       {"php83-mbstring"},
		"php-xml":            {"php83-xml"},
		"php-curl":           {"php83-curl"},
		"php-zip":            {"php83-zip"},
		"php-gd":             {"php83-gd"},
		"php-mysql":          {"php83-mysqli"},
		"php-pgsql":          {"php83-pgsql"},
		"composer":           {"composer"},
		"bundler":            nil, // gem covers it
		"libssl-dev":         {"openssl-dev"},
		"zlib1g-dev":         {"zlib-dev"},
		"libffi-dev":         {"libffi-dev"},
		"python3-numpy":      {"py3-numpy"},
		"python3-pandas":     {"py3-pandas"},
		"python3-sklearn":    nil,
		"python3-matplotlib": nil,
		"xvfb":               {"xvfb"},
		"x11-xserver-utils":  {"xset"},
		"nodm":               nil,
		"gcc-arm-none-eabi":  {"gcc-arm-none-eabi"},
		"godot":              nil,
		"tigervnc-viewer":    {"tigervnc"},
		"slapd":              {"openldap"},
		"ldap-utils":         nil,
		"dovecot-imapd":      {"dovecot"},
		"mailutils":          {"mailx"},
		"v4l2loopback-dkms":  nil,
	},
	"xbps": {
		"build-essential": {"base-devel"},
		"g++":             {"gcc"},
		"golang":          {"go"},
		"libgtk-3-dev":    {"gtk+3-devel"},
		"pkg-config":      {"pkg-config"},
		"libicu":          {"icu"},
		"ninja-build":     {"ninja"},
		"xz-utils":        {"xz"},
		"default-jdk":     {"openjdk17"},
		"tshark":          {"wireshark"},
		"netcat-openbsd":  {"netcat"},
		"qemu-system-x86": {"qemu"},
		"qemu-utils":      nil,
		"cpu-checker":     nil,

		"php-cli":             {"php"},
		"php-fpm":             nil,
		"php-mbstring":        nil,
		"php-xml":             nil,
		"php-curl":            nil,
		"php-zip":             nil,
		"php-gd":              nil,
		"php-mysql":           nil,
		"php-pgsql":           nil,
		"bundler":             nil,
		"libssl-dev":          {"openssl-devel"},
		"zlib1g-dev":          {"zlib-devel"},
		"libffi-dev":          {"libffi-devel"},
		"python3-sklearn":     {"python3-scikit-learn"},
		"gcc-arm-none-eabi":   {"arm-none-eabi-gcc"},
		"xvfb":                {"xvfb"},
		"x11-xserver-utils":   {"xset"},
		"nodm":                nil,
		"tigervnc-viewer":     {"tigervnc"},
		"kubectl":             nil,
		"slapd":               {"openldap"},
		"ldap-utils":          nil,
		"dovecot-imapd":       {"dovecot"},
		"mailutils":           nil,
		"transmission-daemon": {"transmission"},
		"mosquitto-clients":   nil,
		"v4l2loopback-dkms":   nil,
	},
	"pkg": {
		"build-essential":        {"gcc", "gmake"},
		"g++":                    {"gcc"},
		"python3-pip":            {"py311-pip"},
		"python3-venv":           nil,
		"golang":                 {"go"},
		"libicu":                 {"icu"},
		"ninja-build":            {"ninja"},
		"xz-utils":               {"xz"},
		"default-jdk":            {"openjdk17"},
		"tshark":                 {"tshark"},
		"netcat-openbsd":         {"netcat"},
		"qemu-system-x86":        {"qemu"},
		"qemu-utils":             nil,
		"cpu-checker":            nil,
		"postgresql-client":      {"postgresql"},
		"krb5-user":              {"krb5"},
		"libimage-exiftool-perl": {"perl-Image-ExifTool"},
		"smbclient":              {"samba"},
		"mono-runtime":           {"mono"},
		"auditd":                 {"audit"},
		"cron":                   {"cronie"},
		"tar":                    nil, // bsdtar is base
		"make":                   {"gmake"},
		"ca-certificates":        {"ca_root_nss"},
		"nodejs":                 {"node"},
		"pkg-config":             {"pkgconf"},

		"php-cli":             {"php83"},
		"php-fpm":             nil, // fpm rides in php83
		"php-mbstring":        {"php83-mbstring"},
		"php-xml":             {"php83-xml"},
		"php-curl":            {"php83-curl"},
		"php-zip":             {"php83-zip"},
		"php-gd":              {"php83-gd"},
		"php-mysql":           {"php83-mysqli"},
		"php-pgsql":           {"php83-pgsql"},
		"composer":            nil,
		"ruby-dev":            nil,
		"bundler":             {"rubygem-bundler"},
		"libssl-dev":          nil,
		"zlib1g-dev":          nil,
		"libffi-dev":          nil,
		"python3-numpy":       {"py311-numpy"},
		"python3-pandas":      {"py311-pandas"},
		"python3-sklearn":     {"py311-scikit-learn"},
		"python3-matplotlib":  {"py311-matplotlib"},
		"gcc-arm-none-eabi":   nil,
		"esptool":             nil,
		"xvfb":                {"xorg-vfbserver"},
		"godot":               nil,
		"x11-xserver-utils":   {"xset"},
		"nodm":                nil,
		"tigervnc-viewer":     {"tigervnc"},
		"kubectl":             nil,
		"slapd":               nil,
		"ldap-utils":          nil,
		"dovecot-imapd":       {"dovecot"},
		"mailutils":           nil,
		"transmission-daemon": nil,
		"mosquitto-clients":   {"mosquitto"},
		"rabbitmq-server":     {"rabbitmq"},
		"pipewire":            nil,
		"v4l2loopback-dkms":   nil,
		"v4l-utils":           nil,
	},
	// brew: macOS base + Command Line Tools already cover most of
	// the POSIX surface — nil means "already there, install nothing"
	// (brew itself can't even run without CLT). Only true name
	// divergences get real entries.
	"brew": {
		"git":               nil, // CLT
		"curl":              nil, // base
		"tar":               nil, // bsdtar base
		"unzip":             nil, // base
		"zip":               nil, // base
		"make":              nil, // CLT
		"rsync":             nil, // base (openrsync on modern macOS)
		"python3-pip":       nil, // bundled in python3
		"python3-venv":      nil, // stdlib
		"npm":               nil, // bundled in node
		"nodejs":            {"node"},
		"golang":            {"go"},
		"gcc":               nil, // CLT cc covers rust's linker dep
		"build-essential":   nil, // CLT
		"g++":               nil, // CLT
		"ninja-build":       {"ninja"},
		"default-jdk":       {"openjdk"},
		"netcat-openbsd":    {"netcat"},
		"qemu-system-x86":   {"qemu"},
		"qemu-utils":        nil,
		"cpu-checker":       nil,
		"xz-utils":          {"xz"},
		"pkg-config":        {"pkgconf"},
		"postgresql":        {"postgresql"},
		"postgresql-client": nil, // rides in postgresql
		"docker-compose":    {"docker-compose"},
		"imagemagick":       {"imagemagick"},
		"smbclient":         {"samba"},
		"mono-runtime":      {"mono"},
		"p7zip":             {"p7zip"},
		"cron":              nil, // launchd jobs, not a package

		"php-cli":             {"php"},
		"php-fpm":             nil,
		"php-mbstring":        nil,
		"php-xml":             nil,
		"php-curl":            nil,
		"php-zip":             nil,
		"php-gd":              nil,
		"php-mysql":           nil,
		"php-pgsql":           nil,
		"ruby-dev":            nil,
		"bundler":             nil,
		"libssl-dev":          nil,
		"zlib1g-dev":          nil,
		"libffi-dev":          nil,
		"python3-numpy":       nil,
		"python3-pandas":      nil,
		"python3-sklearn":     nil,
		"python3-matplotlib":  nil,
		"gcc-arm-none-eabi":   {"arm-none-eabi-gcc"},
		"esptool":             nil,
		"xvfb":                nil,
		"godot":               nil, // cask, not formula
		"x11-xserver-utils":   nil,
		"nodm":                nil,
		"tigervnc-viewer":     nil,
		"kubectl":             {"kubernetes-cli"},
		"slapd":               nil,
		"ldap-utils":          nil,
		"dovecot-imapd":       nil,
		"mailutils":           nil,
		"transmission-daemon": nil,
		"mosquitto-clients":   {"mosquitto"},
		"rabbitmq-server":     {"rabbitmq"},
		"unclutter":           nil,
		"openbox":             nil,
		"remmina":             nil,
		"obs-studio":          nil, // cask
		"pipewire":            nil,
		"v4l-utils":           nil,
		"v4l2loopback-dkms":   nil,
		"chromium":            nil, // cask
		"firefox":             nil, // cask
		"ca-certificates":     nil, // system keychain
	},
	"eopkg": {
		"build-essential": {"system.devel"},
		"g++":             nil, // inside system.devel
		"python3-venv":    nil,
		"golang":          {"golang"},
		"libicu":          {"libicu"},
		"ninja-build":     {"ninja"},
		"xz-utils":        {"xz"},
		"qemu-system-x86": {"qemu"},
		"cpu-checker":     nil,
		"cifs-utils":      {"samba-client"},

		"php-cli":             nil,
		"php-fpm":             nil,
		"php-mbstring":        nil,
		"php-xml":             nil,
		"php-curl":            nil,
		"php-zip":             nil,
		"php-gd":              nil,
		"php-mysql":           nil,
		"php-pgsql":           nil,
		"bundler":             nil,
		"libssl-dev":          {"openssl-devel"},
		"zlib1g-dev":          {"zlib-devel"},
		"libffi-dev":          {"libffi-devel"},
		"python3-sklearn":     nil,
		"xvfb":                nil,
		"x11-xserver-utils":   {"xset"},
		"nodm":                nil,
		"tigervnc-viewer":     nil,
		"kubectl":             nil,
		"slapd":               nil,
		"ldap-utils":          nil,
		"dovecot-imapd":       {"dovecot"},
		"mailutils":           nil,
		"transmission-daemon": {"transmission"},
		"mosquitto-clients":   {"mosquitto"},
		"v4l2loopback-dkms":   nil,
	},
	"emerge": {
		"build-essential":   {"sys-devel/gcc", "sys-devel/make"},
		"g++":               nil, // gcc ships g++
		"libicu":            {"dev-libs/icu"},
		"xz-utils":          {"app-arch/xz-utils"},
		"default-jdk":       {"dev-java/openjdk"},
		"tshark":            {"net-analyzer/wireshark"},
		"qemu-system-x86":   {"app-emulation/qemu"},
		"cpu-checker":       nil,
		"postgresql":        {"dev-db/postgresql"},
		"postgresql-client": nil, // in postgresql
		"nfs-kernel-server": {"net-fs/nfs-utils"},
		"krb5-user":         {"app-crypt/mit-krb5"},
		"samba":             {"net-fs/samba"},
		"smbclient":         nil, // in net-fs/samba
		"nginx":             {"www-servers/nginx"},
		"mono-runtime":      {"dev-lang/mono"},
		"libreoffice":       {"app-office/libreoffice-bin"},
		"thunderbird":       {"mail-client/thunderbird-bin"},
		"firefox":           {"www-client/firefox-bin"},
		"imagemagick":       {"media-gfx/imagemagick"},
		"lua5.4":            {"dev-lang/lua"},
		"jackd2":            {"media-sound/jack2"},
		"cron":              {"sys-process/cronie"},
		"auditd":            {"sys-process/audit"},
		"clamav":            {"app-antivirus/clamav"},
		"testdisk":          {"app-admin/testdisk"},
		"wireguard-tools":   {"net-vpn/wireguard-tools"},
		"gimp":              {"media-gfx/gimp"},
		"inkscape":          {"media-gfx/inkscape"},
		"blender":           {"media-gfx/blender"},
		"audacity":          {"media-sound/audacity"},
		"ffmpeg":            {"media-video/ffmpeg"},
		"restic":            {"app-backup/restic"},
		"borgbackup":        {"app-backup/borgmatic"}, // borg ships inside
		"rclone":            {"net-misc/rclone"},
		"wine":              {"app-emulation/wine-vanilla"},
		"docker":            {"app-containers/docker"},
		"docker-compose":    {"app-containers/docker-compose"},
		"git":               {"dev-vcs/git"},
		"curl":              {"net-misc/curl"},
		"jq":                {"app-misc/jq"},
		"nodejs":            {"net-libs/nodejs"},
		"npm":               nil, // rides in nodejs
		"python3":           {"dev-lang/python"},
		"python3-pip":       nil, // ensurepip
		"nmap":              {"net-analyzer/nmap"},
		"tcpdump":           {"net-analyzer/tcpdump"},
		"iperf3":            {"net-misc/iperf"},
		"mtr":               {"net-analyzer/mtr"},
		"traceroute":        {"net-analyzer/traceroute"},
		"dnsutils":          {"net-dns/bind-tools"},
		"cups":              {"net-print/cups"},
		"sane-utils":        {"media-gfx/sane-backends"},
		"avahi-daemon":      {"net-dns/avahi"},
		"mosquitto":         {"app-misc/mosquitto"},
		"mosquitto-clients": nil, // in mosquitto
		"openvpn":           {"net-vpn/openvpn"},
		"ansible":           {"app-admin/ansible"},
		"awscli":            {"dev-python/awscli"},
		"strace":            {"dev-debug/strace"},
		"ltrace":            {"dev-debug/ltrace"},
		"yara":              {"app-forensics/yara"},
		"sleuthkit":         {"app-forensics/sleuthkit"},
		"radare2":           {"dev-util/radare2"},
		"keepassxc":         {"app-admin/keepassxc"},
		"hunspell":          {"app-text/hunspell"},
		"fonts-liberation":  {"media-fonts/liberation-fonts"},
		"evince":            {"app-text/evince"},
		"p7zip":             {"app-arch/7zip"},
		"hashdeep":          {"app-forensics/md5deep"},
		"binwalk":           {"app-forensics/binwalk"},
		"smartmontools":     {"sys-apps/smartmontools"},
		"nvme-cli":          {"sys-apps/nvme-cli"},
		"gddrescue":         {"app-arch/dd_rescue"},
		"cryptsetup":        {"sys-fs/cryptsetup"},
		"lvm2":              {"sys-fs/lvm2"},
		"gparted":           {"sys-block/gparted"},
		"fail2ban":          {"net-analyzer/fail2ban"},
		"lynis":             {"app-forensics/lynis"},
		"aide":              {"app-forensics/aide"},
		"qrencode":          {"media-gfx/qrencode"},
		"certbot":           {"app-crypt/certbot"},
		"octave":            {"sci-mathematics/octave"},
		"onionshare":        nil, // flatpak only
		"steam":             nil, // external repo
		"steamcmd":          nil,
		"lutris":            nil, // external repo
		"gamemode":          {"games-util/gamemode"},
		"mangohud":          {"games-util/mangohud"},
		"vulkan-tools":      {"media-libs/vulkan-tools"},
		"mesa-utils":        {"x11-apps/mesa-progs"},
		"winetricks":        {"app-emulation/winetricks"},
		"dosbox":            {"games-emulation/dosbox"},
		"cabextract":        {"app-arch/cabextract"},
		"carla":             {"media-sound/carla"},
		"ardour":            {"media-sound/ardour"},
		"pipewire":          {"media-video/pipewire"},
		"kdenlive":          {"kde-apps/kdenlive"},
		"chromium":          {"www-client/chromium"},
		"lintian":           nil, // debian-only tool
		"file":              {"sys-apps/file"},
		"rsync":             {"net-misc/rsync"},
		"luarocks":          {"dev-lua/luarocks"},
		"volatility3":       {"app-forensics/volatility3"},
		"iptables":          {"net-firewall/iptables"},
		"ca-certificates":   {"app-misc/ca-certificates"},

		"php-cli":             {"dev-lang/php"},
		"php-fpm":             nil, // USE=fpm
		"php-mbstring":        nil,
		"php-xml":             nil,
		"php-curl":            nil,
		"php-zip":             nil,
		"php-gd":              nil,
		"php-mysql":           nil,
		"php-pgsql":           nil,
		"composer":            {"dev-php/composer"},
		"ruby-dev":            nil,
		"bundler":             {"dev-ruby/bundler"},
		"libssl-dev":          nil,
		"zlib1g-dev":          nil,
		"libffi-dev":          nil,
		"python3-numpy":       {"dev-python/numpy"},
		"python3-pandas":      {"dev-python/pandas"},
		"python3-sklearn":     {"sci-libs/scikit-learn"},
		"python3-matplotlib":  {"dev-python/matplotlib"},
		"gcc-arm-none-eabi":   nil, // crossdev territory
		"openocd":             {"dev-embedded/openocd"},
		"esptool":             nil,
		"dfu-util":            {"app-mobilephone/dfu-util"},
		"picocom":             {"app-dialout/picocom"},
		"xvfb":                {"x11-base/xorg-server"},
		"godot":               {"dev-games/godot"},
		"x11-xserver-utils":   {"x11-apps/xset"},
		"nodm":                nil,
		"tigervnc-viewer":     {"net-misc/tigervnc"},
		"kubectl":             {"sys-cluster/kubectl"},
		"slapd":               {"net-nds/openldap"},
		"ldap-utils":          nil,
		"dovecot-imapd":       {"net-mail/dovecot"},
		"mailutils":           nil,
		"transmission-daemon": {"net-p2p/transmission"},
		"qbittorrent-nox":     {"net-p2p/qbittorrent"},
		"rabbitmq-server":     {"net-misc/rabbitmq-server"},
		"unbound":             {"net-dns/unbound"},
		"dnsmasq":             {"net-dns/dnsmasq"},
		"remmina":             {"net-misc/remmina"},
		"virt-viewer":         {"app-emulation/virt-viewer"},
		"obs-studio":          {"media-video/obs-studio"},
		"pavucontrol":         {"media-sound/pavucontrol"},
		"unclutter":           nil,
		"v4l2loopback-dkms":   nil,
		"v4l-utils":           nil,
	},
}

// svcAliases translates service-unit names the way pkgAliases does
// for packages — the distro split matters here (Debian smbd vs
// Fedora smb, cron vs cronie), not the init system.
var svcAliases = map[string]map[string]string{
	"dnf":    {"smbd": "smb", "cron": "crond"},
	"zypper": {"smbd": "smb", "cron": "cron"},
	"pacman": {"smbd": "smb", "cron": "cronie"},
	"xbps":   {"smbd": "smb", "cron": "cronie"},
	"apk":    {"smbd": "samba", "cron": "crond"},
	"emerge": {"smbd": "samba"},
}

// svcTranslate resolves a canonical service name against the guest's
// package-manager family — absent entries pass through unchanged.
func svcTranslate(pm, name string) string {
	if aliases, ok := svcAliases[pm]; ok {
		if real, mapped := aliases[name]; mapped {
			return real
		}
	}
	return name
}

// pkgTranslate resolves a canonical purpose name into the detected
// manager's real package names — an entry absent from the alias map
// passes through unchanged, a nil slice means "already in base" and
// yields nothing to install.
func pkgTranslate(pm, name string) []string {
	if aliases, ok := pkgAliases[pm]; ok {
		if real, mapped := aliases[name]; mapped {
			return real
		}
	}
	return []string{name}
}

// purposesInapplicable lists the declared purposes whose platform
// floor excludes the profile's guest family — every command and check
// they carry will gate out at run time, so the run warns up front.
func purposesInapplicable(p *Profile) []string {
	plat := guestPlatform(p.System.OS)
	var off []string
	for _, name := range p.Provision.Purposes {
		pu, ok := purposes[name]
		if !ok {
			continue
		}
		floor := pu.platforms
		if floor == nil {
			floor = []string{"linux"}
		}
		if !slices.Contains(floor, plat) {
			off = append(off, name)
		}
	}
	return off
}

// expandPurposes splices each named role into the profile: packages
// and services dedup against declared ones, commands prepend before
// the user's own (toolchain deps land first), checks suffix their
// name with the role and land in declaration order, and resource
// floors raise — never lower — machine.cpus/ram. Unknown names are
// left for validateProfile to reject with the catalogue list.
func expandPurposes(p *Profile) {
	seen := map[string]bool{}
	for _, name := range p.Provision.Purposes {
		if seen[name] {
			continue
		}
		seen[name] = true
		pu, ok := purposes[name]
		if !ok {
			continue // validateProfile names the bad role
		}
		for _, pkg := range pu.packages {
			if !slices.Contains(p.Provision.Packages, pkg) {
				p.Provision.Packages = append(p.Provision.Packages, pkg)
			}
		}
		for _, svc := range pu.services {
			if !slices.Contains(p.Provision.Services, svc) {
				p.Provision.Services = append(p.Provision.Services, svc)
			}
		}
		for _, v := range pu.needsEnv {
			if !slices.Contains(p.Provision.Env, v) {
				p.Provision.Env = append(p.Provision.Env, v)
			}
		}
		// The role's platform floor — linux unless the catalogue
		// proves its install path and probes portable.
		plat := pu.platforms
		if plat == nil {
			plat = []string{"linux"}
		}
		cmds := make([]ProvCommand, 0, len(pu.commands)+len(p.Provision.Commands))
		for _, c := range pu.commands {
			c.Name = "purpose-" + name + "-" + c.Name
			if c.Platforms == nil {
				// Purpose toolchain installers are bash/apt —
				// gate them so Windows/BSD guests skip instead of
				// running Linux machinery.
				c.Platforms = plat
			}
			cmds = append(cmds, c)
		}
		p.Provision.Commands = append(cmds, p.Provision.Commands...)
		for _, chk := range pu.checks {
			chk.Name = name + "-" + chk.Name
			if chk.Capability == "" {
				chk.Capability = name
			}
			if chk.Platforms == nil {
				// Purpose checks are bash/Linux-machinery probes —
				// ungated they'd be guaranteed failures on a
				// Windows/macOS guest instead of honest skips.
				chk.Platforms = plat
			}
			p.Verify = append(p.Verify, chk)
		}
		if pu.minCPUs > p.Machine.CPUs {
			p.Machine.CPUs = pu.minCPUs
		}
		if pu.minGiB > ramGiB(p.Machine.RAM) {
			p.Machine.RAM = fmt.Sprintf("%dG", pu.minGiB)
		}
	}
}

// purposeNames lists the catalogue — error messages name what a
// profile may actually ask for.
func purposeNames() string {
	names := make([]string, 0, len(purposes))
	for n := range purposes {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
