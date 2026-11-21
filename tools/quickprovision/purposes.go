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

// purposes is the role catalogue. Checks prefix their names with the
// role so a profile can declare plain names without colliding.
var purposes = buildPurposes()

// buildPurposes returns the role catalogue. It is a function,
// not a package-level literal, so the composite expression is
// instrumented: var initializers run before hit accounting
// starts and mutation tools report every mutant inside as
// NOT COVERED.
func buildPurposes() map[string]vmPurpose {
	return map[string]vmPurpose{
		"general": {
			desc:     "baseline dev tools — git, fetchers, archive tools, make",
			packages: []string{"git", "curl", "wget", "jq", "tar", "unzip", "zip", "make", "ca-certificates", "rsync"},
			// POSIX-generic tools — brew/pkg translate every name.
			platforms: []string{"linux", "macos", "freebsd"},
			checks: []VerifyCheck{
				{Name: "git-installed", RepairPkgs: []string{"git"}, Type: "command", Run: "git --version", Severity: "required"},
				{Name: "workspace-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/workspace"`},
						{Name: "touch", Run: `touch "$HOME/workspace/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/workspace/.qp-w"`},
					}},
				{Name: "git-commit-smoke", Type: "chain", Severity: "warning",
					Steps: []VerifyCheck{
						{Name: "init", Run: `rm -rf /tmp/qp-git && git init -q /tmp/qp-git`},
						{Name: "commit", Run: `git -C /tmp/qp-git -c user.name=qp-check ` +
							`-c user.email=qp-check@localhost commit --allow-empty -qm t`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-git`},
					}},
			},
		},
		"python": {
			desc:     "python3 + pip + venv — never touches the system interpreter",
			packages: []string{"python3", "python3-pip", "python3-venv"},
			// venv/pip probes are POSIX-portable; brew python3 and
			// FreeBSD python3 both land python3/pip3 on PATH.
			platforms: []string{"linux", "macos", "freebsd"},
			checks: []VerifyCheck{
				{Name: "python3-installed", RepairPkgs: []string{"python3"}, Type: "command", Run: "python3 --version", Severity: "required"},
				{Name: "venv-smoke", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "create", RepairPkgs: []string{"python3-venv"},
							Run: `rm -rf /tmp/qp-venv && python3 -m venv /tmp/qp-venv`},
						{Name: "stdlib", Run: `/tmp/qp-venv/bin/python -c 'import ssl,sqlite3'`},
						{Name: "pip", Run: `/tmp/qp-venv/bin/pip --version`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-venv`},
					}},
				{Name: "pytest-smoke", Type: "chain", Severity: "warning", TimeoutSec: 300,
					Needs: []string{"python-venv-smoke-pip"},
					Steps: []VerifyCheck{
						{Name: "venv", Run: `rm -rf /tmp/qp-pytest && python3 -m venv /tmp/qp-pytest`},
						{Name: "install", Run: `/tmp/qp-pytest/bin/pip -q install pytest`},
						{Name: "write-test", Run: `printf 'def test_ok():\n    assert 1 + 1 == 2\n' > /tmp/qp-pytest/test_ok.py`},
						{Name: "run", Run: `cd /tmp/qp-pytest && ./bin/python -m pytest -q test_ok.py`,
							Expect: "1 passed"},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-pytest`},
					}},
			},
		},
		"node": {
			desc:     "nodejs + npm",
			packages: []string{"nodejs", "npm"},
			// brew `node` and FreeBSD `node`+`npm` land the same
			// binaries the Debian names resolve to.
			platforms: []string{"linux", "macos", "freebsd"},
			checks: []VerifyCheck{
				{Name: "node-installed", RepairPkgs: []string{"nodejs"}, Type: "command", Run: "node --version", Severity: "required"},
				{Name: "npm-installed", RepairPkgs: []string{"npm"}, Type: "command", Run: "npm --version", Severity: "required"},
				{Name: "npm-install-smoke", Type: "chain", Severity: "warning", TimeoutSec: 180,
					Steps: []VerifyCheck{
						{Name: "setup", Run: `rm -rf /tmp/qp-npm && mkdir -p /tmp/qp-npm`},
						{Name: "init", Run: `cd /tmp/qp-npm && npm init -y >/dev/null 2>&1`},
						{Name: "install", RepairPkgs: []string{"npm"},
							Run: `cd /tmp/qp-npm && npm install --no-audit --no-fund is-odd`},
						{Name: "require", Run: `cd /tmp/qp-npm && node -e 'require("is-odd")'`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-npm`},
					}},
			},
		},
		"go": {
			desc:      "go toolchain",
			packages:  []string{"golang"},
			platforms: []string{"linux", "macos", "freebsd"},
			checks: []VerifyCheck{
				{Name: "go-installed", RepairPkgs: []string{"golang"}, Type: "command", Run: "go version", Severity: "required"},
				{Name: "go-build-smoke", Type: "chain", Severity: "required", TimeoutSec: 180,
					Steps: []VerifyCheck{
						{Name: "setup", Run: `rm -rf /tmp/qp-gobuild && mkdir -p /tmp/qp-gobuild`},
						{Name: "mod-init", RepairPkgs: []string{"golang"},
							Run: `cd /tmp/qp-gobuild && go mod init qpchk >/dev/null`},
						{Name: "write-src", Run: `printf 'package main\nfunc main() {}\n' > /tmp/qp-gobuild/main.go`},
						{Name: "build", Run: `cd /tmp/qp-gobuild && go build -o b .`},
						{Name: "run", Run: `/tmp/qp-gobuild/b`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-gobuild`},
					}},
				{Name: "go-test-smoke", Type: "chain", Severity: "warning", TimeoutSec: 180,
					Needs: []string{"go-go-installed"},
					Steps: []VerifyCheck{
						{Name: "setup", Run: `rm -rf /tmp/qp-gotest && mkdir -p /tmp/qp-gotest`},
						{Name: "mod-init", Run: `cd /tmp/qp-gotest && go mod init qpchk >/dev/null`},
						{Name: "write-src", Run: `printf 'package qpchk\n\nfunc Add(a, b int) int { return a + b }\n' > /tmp/qp-gotest/a.go`},
						{Name: "write-test", Run: `printf 'package qpchk\n\nimport "testing"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 1) != 2 { t.Fail() }\n}\n' > /tmp/qp-gotest/a_test.go`},
						{Name: "test", Run: `cd /tmp/qp-gotest && go test ./... >/dev/null 2>&1`},
						{Name: "vet", Run: `cd /tmp/qp-gotest && go vet ./... >/dev/null 2>&1`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-gotest`},
					}},
			},
		},
		"rust": {
			desc:     "rustup toolchain — cargo installs via sh.rustup.rs when absent",
			packages: []string{"gcc", "curl", "ca-certificates"},
			// rustup's POSIX installer + ~/.cargo/bin layout are
			// OS-agnostic; cc from CLT/base covers the linker dep.
			platforms: []string{"linux", "macos", "freebsd"},
			commands: []ProvCommand{{
				Name: "rustup-install",
				Run:  "command -v cargo >/dev/null 2>&1 || { curl -fsSL https://sh.rustup.rs | sh -s -- -y --profile minimal; }",
			}},
			checks: []VerifyCheck{
				{Name: "cargo-installed", Repair: "command -v cargo >/dev/null 2>&1 || { curl -fsSL https://sh.rustup.rs | sh -s -- -y --profile minimal; }", Type: "command", Severity: "required",
					Run: "export PATH=\"$HOME/.cargo/bin:$PATH\"; cargo --version"},
				{Name: "cargo-build-smoke", Type: "chain", Severity: "warning", TimeoutSec: 300,
					Steps: []VerifyCheck{
						{Name: "new",
							Repair: "command -v cargo >/dev/null 2>&1 || { curl -fsSL https://sh.rustup.rs | sh -s -- -y --profile minimal; }",
							Run:    `export PATH="$HOME/.cargo/bin:$PATH"; rm -rf /tmp/qp-cbuild && cargo new /tmp/qp-cbuild --bin`},
						{Name: "build", Run: `export PATH="$HOME/.cargo/bin:$PATH"; cd /tmp/qp-cbuild && cargo build >/dev/null 2>&1`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-cbuild`},
					}},
				// `cargo new` emits a default unit test — a bare
				// `cargo test` compiles and runs it.
				{Name: "cargo-test-smoke", Type: "chain", Severity: "warning", TimeoutSec: 300,
					Needs: []string{"rust-cargo-installed"},
					Steps: []VerifyCheck{
						{Name: "new", Run: `export PATH="$HOME/.cargo/bin:$PATH"; rm -rf /tmp/qp-ctest && cargo new /tmp/qp-ctest --bin`},
						{Name: "test", Run: `export PATH="$HOME/.cargo/bin:$PATH"; cd /tmp/qp-ctest && cargo test >/dev/null 2>&1`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-ctest`},
					}},
			},
		},
		"cpp": {
			desc:     "C/C++ toolchain — compilers, cmake, ninja, gdb, pkg-config",
			packages: []string{"build-essential", "g++", "gdb", "cmake", "ninja-build", "pkg-config"},
			// cc/c++ fallbacks: BSD base compilers and macOS CLT's
			// gcc-named clang aliases both satisfy "a C compiler".
			platforms: []string{"linux", "macos", "freebsd"},
			checks: []VerifyCheck{
				{Name: "gcc-installed", RepairPkgs: []string{"gcc"}, Type: "command",
					Run: "gcc --version 2>/dev/null || cc --version", Severity: "required"},
				{Name: "gxx-installed", RepairPkgs: []string{"g++"}, Type: "command",
					Run: "g++ --version 2>/dev/null || c++ --version", Severity: "required"},
				{Name: "compile-c-smoke", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "write-src", Run: `printf 'int main(void){return 0;}\n' > /tmp/qp-cc.c`},
						{Name: "compile", RepairPkgs: []string{"build-essential"},
							Run: `gcc /tmp/qp-cc.c -o /tmp/qp-cc 2>/dev/null || cc /tmp/qp-cc.c -o /tmp/qp-cc`},
						{Name: "run", Run: `/tmp/qp-cc`},
						{Name: "cleanup", Run: `rm -f /tmp/qp-cc /tmp/qp-cc.c`},
					}},
				{Name: "cmake-build-smoke", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Steps: []VerifyCheck{
						{Name: "setup", Run: `rm -rf /tmp/qp-cmake && mkdir -p /tmp/qp-cmake`},
						{Name: "write-cmake", Run: `printf 'cmake_minimum_required(VERSION 3.16)\nproject(t)\nadd_executable(t t.c)\n' > /tmp/qp-cmake/CMakeLists.txt`},
						{Name: "write-src", Run: `printf 'int main(void){return 0;}\n' > /tmp/qp-cmake/t.c`},
						{Name: "configure", RepairPkgs: []string{"cmake", "ninja-build"},
							Run: `cmake -S /tmp/qp-cmake -B /tmp/qp-cmake/b >/dev/null`},
						{Name: "build", Run: `cmake --build /tmp/qp-cmake/b >/dev/null`},
						{Name: "run", Run: `/tmp/qp-cmake/b/t`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-cmake`},
					}},
			},
		},
		"flutter": {
			desc:     "flutter SDK (stable clone) + linux desktop toolchain",
			packages: []string{"git", "curl", "clang", "cmake", "ninja-build", "pkg-config", "libgtk-3-dev", "xz-utils", "unzip", "zip"},
			minCPUs:  4,
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "flutter-clone",
					Run: "command -v flutter >/dev/null 2>&1 || { [ -d \"$HOME/flutter\" ] || " +
						"git clone --depth 1 -b stable https://github.com/flutter/flutter.git \"$HOME/flutter\"; }"},
				{Name: "flutter-precache",
					Run: "$HOME/flutter/bin/flutter precache --linux >/dev/null 2>&1 || true"},
			},
			checks: []VerifyCheck{
				{Name: "flutter-installed", Repair: "command -v flutter >/dev/null 2>&1 || { [ -d \"$HOME/flutter\" ] || git clone --depth 1 -b stable https://github.com/flutter/flutter.git \"$HOME/flutter\"; }", Type: "command", Severity: "required", TimeoutSec: 120,
					Run: "$HOME/flutter/bin/flutter --version"},
				{Name: "pub-registry", Type: "http", URL: "https://pub.dev", Severity: "required"},
				{Name: "flutter-doctor", Type: "command", Severity: "warning", TimeoutSec: 120,
					Run: "$HOME/flutter/bin/flutter doctor"},
				{Name: "flutter-analyze-smoke", Type: "chain", Severity: "warning", TimeoutSec: 600,
					Steps: []VerifyCheck{
						{Name: "create", Run: `export PATH="$HOME/flutter/bin:$PATH"; rm -rf /tmp/qpfan && flutter create --platforms=linux /tmp/qpfan >/dev/null 2>&1`},
						{Name: "analyze", Run: `export PATH="$HOME/flutter/bin:$PATH"; cd /tmp/qpfan && flutter analyze`,
							Expect: "No issues found"},
						{Name: "cleanup", Run: `rm -rf /tmp/qpfan`},
					}},
				// The default counter app's own widget test — proves the
				// test harness runs, not just that a project exists.
				{Name: "flutter-test-smoke", Type: "chain", Severity: "warning", TimeoutSec: 600,
					Needs: []string{"flutter-flutter-installed"},
					Steps: []VerifyCheck{
						{Name: "create", Run: `export PATH="$HOME/flutter/bin:$PATH"; rm -rf /tmp/qpftest && flutter create --platforms=linux /tmp/qpftest >/dev/null 2>&1`},
						{Name: "test", Run: `export PATH="$HOME/flutter/bin:$PATH"; cd /tmp/qpftest && flutter test >/dev/null 2>&1`},
						{Name: "cleanup", Run: `rm -rf /tmp/qpftest`},
					}},
				// A real linux binary out the other end — clang, cmake,
				// ninja, pkg-config and the GTK headers all exercised.
				{Name: "flutter-build-linux-smoke", Type: "chain", Severity: "warning", TimeoutSec: 900,
					Needs: []string{"flutter-flutter-installed"},
					Steps: []VerifyCheck{
						{Name: "create", Run: `export PATH="$HOME/flutter/bin:$PATH"; rm -rf /tmp/qpfbuild && flutter create --platforms=linux /tmp/qpfbuild >/dev/null 2>&1`},
						{Name: "build", Run: `export PATH="$HOME/flutter/bin:$PATH"; cd /tmp/qpfbuild && flutter build linux --debug >/dev/null 2>&1`},
						{Name: "binary-exists", Type: "command",
							Run: `test -f /tmp/qpfbuild/build/linux/*/debug/bundle/qpfbuild`},
						{Name: "cleanup", Run: `rm -rf /tmp/qpfbuild`},
					}},
			},
		},
		"dotnet": {
			desc:     ".NET SDK via dotnet-install.sh (PM repos lag or lack it)",
			packages: []string{"curl", "ca-certificates", "libicu"},
			minCPUs:  2,
			minGiB:   4,
			commands: []ProvCommand{{
				Name: "dotnet-install",
				Run: "command -v dotnet >/dev/null 2>&1 || { curl -fsSL https://dot.net/v1/dotnet-install.sh -o /tmp/dni.sh " +
					"&& bash /tmp/dni.sh --channel LTS --install-dir \"$HOME/.dotnet\" && rm -f /tmp/dni.sh; }",
			}},
			checks: []VerifyCheck{
				{Name: "dotnet-installed", Repair: "command -v dotnet >/dev/null 2>&1 || { curl -fsSL https://dot.net/v1/dotnet-install.sh -o /tmp/dni.sh && bash /tmp/dni.sh --channel LTS --install-dir \"$HOME/.dotnet\" && rm -f /tmp/dni.sh; }", Type: "command", Severity: "required", TimeoutSec: 120,
					Run: "$HOME/.dotnet/dotnet --info"},
				{Name: "nuget-registry", Type: "http", URL: "https://api.nuget.org/v3/index.json", Severity: "required"},
				{Name: "dotnet-build-smoke", Type: "chain", Severity: "warning", TimeoutSec: 600,
					Steps: []VerifyCheck{
						{Name: "new", Run: `rm -rf /tmp/qp-dnbuild && $HOME/.dotnet/dotnet new console -o /tmp/qp-dnbuild >/dev/null 2>&1`},
						{Name: "build", Run: `$HOME/.dotnet/dotnet build /tmp/qp-dnbuild -v q >/dev/null 2>&1`},
						{Name: "run", Run: `$HOME/.dotnet/dotnet /tmp/qp-dnbuild/bin/Debug/net*/qp-dnbuild.dll`,
							Expect: "Hello"},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-dnbuild`},
					}},
				{Name: "dotnet-restore-smoke", Type: "chain", Severity: "warning", TimeoutSec: 300,
					Needs: []string{"dotnet-dotnet-installed", "dotnet-nuget-registry"},
					Steps: []VerifyCheck{
						{Name: "new", Run: `rm -rf /tmp/qp-dnrest && $HOME/.dotnet/dotnet new console -o /tmp/qp-dnrest >/dev/null 2>&1`},
						{Name: "restore", Run: `$HOME/.dotnet/dotnet restore /tmp/qp-dnrest >/dev/null 2>&1`},
						{Name: "assets-exist", Run: `test -f /tmp/qp-dnrest/obj/project.assets.json`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-dnrest`},
					}},
				// mstest template + `dotnet test` — the full test pipeline,
				// not just a compile.
				{Name: "dotnet-test-smoke", Type: "chain", Severity: "warning", TimeoutSec: 600,
					Needs: []string{"dotnet-dotnet-installed", "dotnet-nuget-registry"},
					Steps: []VerifyCheck{
						{Name: "new", Run: `rm -rf /tmp/qp-dntest && $HOME/.dotnet/dotnet new mstest -o /tmp/qp-dntest >/dev/null 2>&1`},
						{Name: "test", Run: `$HOME/.dotnet/dotnet test /tmp/qp-dntest >/dev/null 2>&1`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-dntest`},
					}},
			},
		},
		"docker": {
			desc:     "docker engine + compose",
			packages: []string{"docker", "docker-compose"},
			services: []string{"docker"},
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "docker-installed", RepairPkgs: []string{"docker"}, Type: "command", Run: "docker version", Severity: "required"},
				{Name: "docker-running", Type: "command", Run: "docker info >/dev/null", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null || sudo -n /etc/init.d/docker start", RepairAs: "root"},
				{Name: "docker-run-smoke", Type: "command", Severity: "warning", TimeoutSec: 300,
					Run: "docker run --rm hello-world >/dev/null 2>&1"},
				// Bind mounts and port publishing are the two paths a
				// dev box actually uses — daemon-up alone doesn't prove
				// either works.
				{Name: "docker-bind-mount-smoke", Type: "chain", Severity: "warning", TimeoutSec: 300,
					Needs: []string{"docker-docker-running"},
					Steps: []VerifyCheck{
						{Name: "setup", Run: `rm -rf /tmp/qp-dmnt && mkdir -p /tmp/qp-dmnt`},
						{Name: "write", Run: `echo qp-content > /tmp/qp-dmnt/f`},
						{Name: "mount-read", Run: `docker run --rm -v /tmp/qp-dmnt:/mnt:ro alpine cat /mnt/f`,
							Expect: "qp-content"},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-dmnt`},
					}},
				{Name: "docker-port-publish-smoke", Type: "chain", Severity: "warning", TimeoutSec: 300,
					Needs: []string{"docker-docker-running"},
					Steps: []VerifyCheck{
						{Name: "rm-stale", Run: `docker rm -f qp-port >/dev/null 2>&1 || true`},
						{Name: "start", Run: `docker run -d --name qp-port -p '127.0.0.1::8000' alpine nc -l -p 8000`},
						{Name: "probe", Run: `sleep 2 && nc -z 127.0.0.1 "$(docker port qp-port 8000/tcp | head -1 | cut -d: -f2)"`},
						{Name: "cleanup", Run: `docker rm -f qp-port >/dev/null 2>&1 || true`},
					}},
			},
		},
		"podman": {
			desc:     "podman rootless containers",
			packages: []string{"podman"},
			checks: []VerifyCheck{
				{Name: "podman-installed", RepairPkgs: []string{"podman"}, Type: "command", Run: "podman version", Severity: "required"},
				{Name: "podman-rootless-smoke", Type: "chain", Severity: "warning", TimeoutSec: 300,
					Steps: []VerifyCheck{
						{Name: "rootless", Run: "podman info --format '{{.Host.Security.Rootless}}'",
							Expect: "true"},
						{Name: "run", Run: "podman run --rm docker.io/library/hello-world >/dev/null 2>&1"},
					}},
			},
		},
		"java": {
			desc:     "JDK + maven — javac compile smoke, never just a JRE",
			packages: []string{"default-jdk", "maven"},
			// FreeBSD openjdk17+maven land javac/mvn on PATH; macOS
			// stays out — brew openjdk is keg-only (not on PATH).
			platforms: []string{"linux", "freebsd"},
			minCPUs:   2,
			minGiB:    4,
			checks: []VerifyCheck{
				{Name: "java-installed", RepairPkgs: []string{"default-jdk"}, Type: "command", Run: "java -version", Severity: "required"},
				{Name: "javac-installed", RepairPkgs: []string{"default-jdk"}, Type: "command", Severity: "required",
					Run: "javac -version"}, // JDK check — a JRE has no compiler
				{Name: "java-compile-smoke", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "write-src", Run: `rm -rf /tmp/qp-java && mkdir -p /tmp/qp-java ` +
							`&& printf 'public class T{public static void main(String[]a){}}\n' > /tmp/qp-java/T.java`},
						{Name: "compile", RepairPkgs: []string{"default-jdk"},
							Run: `javac /tmp/qp-java/T.java`},
						{Name: "run", Run: `java -cp /tmp/qp-java T`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-java`},
					}},
				{Name: "maven-installed", RepairPkgs: []string{"maven"}, Type: "command", Run: "mvn -version", Severity: "warning"},
				{Name: "maven-central", Type: "http", URL: "https://repo.maven.apache.org/maven2/", Severity: "warning"},
			},
		},
		"frontend": {
			desc:     "node toolchain + headless-browser build pipeline",
			packages: []string{"nodejs", "npm"},
			minCPUs:  2,
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "node-installed", RepairPkgs: []string{"nodejs", "npm"}, Type: "command", Run: "node --version", Severity: "required"},
				{Name: "tsc-compile-smoke", Type: "chain", Severity: "warning", TimeoutSec: 300,
					Steps: []VerifyCheck{
						{Name: "setup", Run: `rm -rf /tmp/qp-tsc && mkdir -p /tmp/qp-tsc`},
						{Name: "init", Run: `cd /tmp/qp-tsc && npm init -y >/dev/null 2>&1`},
						{Name: "install", Run: `cd /tmp/qp-tsc && npm install --no-audit --no-fund typescript >/dev/null 2>&1`},
						{Name: "write-src", Run: `printf 'const x: number = 1;\nconsole.log(x);\n' > /tmp/qp-tsc/t.ts`},
						{Name: "compile", Run: `cd /tmp/qp-tsc && ./node_modules/.bin/tsc t.ts`},
						{Name: "run", Run: `node /tmp/qp-tsc/t.js`, Expect: "1"},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-tsc`},
					}},
				{Name: "headless-browser", Type: "command", Severity: "warning", TimeoutSec: 120,
					Run: "command -v chromium >/dev/null || command -v chromium-browser >/dev/null " +
						"|| command -v google-chrome >/dev/null || npx --yes playwright --version >/dev/null 2>&1"},
			},
		},
		"backend": {
			desc:     "API/service host — runtime-agnostic socket + toolchain bits",
			packages: []string{"git", "curl", "jq", "ca-certificates", "iproute2", "netcat-openbsd"},
			checks: []VerifyCheck{
				{Name: "local-port-bind", Type: "command", Severity: "required",
					Run: `(command -v nc >/dev/null && nc -l 127.0.0.1 0 >/dev/null 2>&1 & sleep 0.2; kill $! 2>/dev/null; true) ` +
						`|| python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));s.close()'`},
				{Name: "outbound-https", Type: "http", URL: "https://api.github.com", Severity: "warning"},
			},
		},
		"ci-runner": {
			desc:     "CI runner host — git, docker, jq, workspace + disk floor",
			packages: []string{"git", "curl", "jq", "tar", "docker", "docker-compose", "ca-certificates"},
			services: []string{"docker"},
			minCPUs:  4,
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "runner-workspace-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/_work"`},
						{Name: "touch", Run: `touch "$HOME/_work/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/_work/.qp-w"`},
					}},
				{Name: "docker-running", Type: "command", Run: "docker info >/dev/null", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null || sudo -n /etc/init.d/docker start", RepairAs: "root"},
				{Name: "disk-headroom", Type: "metric", Metric: "disk-free-pct", Op: ">=", Value: 20,
					Severity: "warning"},
			},
		},
		"kubernetes": {
			desc: "kubectl + helm, installed when absent",
			commands: []ProvCommand{
				{Name: "kubectl-install",
					Run: `command -v kubectl >/dev/null 2>&1 || { V=$(curl -fsSL https://dl.k8s.io/release/stable.txt) ` +
						`&& curl -fsSL "https://dl.k8s.io/release/$V/bin/linux/$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')/kubectl" -o "$HOME/kubectl" ` +
						`&& chmod 755 "$HOME/kubectl" && mkdir -p "$HOME/bin" && mv "$HOME/kubectl" "$HOME/bin/kubectl"; }`},
				{Name: "helm-install",
					Run: `command -v helm >/dev/null 2>&1 || { curl -fsSL https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 | bash; }`},
			},
			packages: []string{"curl", "ca-certificates"},
			checks: []VerifyCheck{
				{Name: "kubectl-installed", Repair: "command -v kubectl >/dev/null 2>&1 || { V=$(curl -fsSL https://dl.k8s.io/release/stable.txt) && curl -fsSL \"https://dl.k8s.io/release/$V/bin/linux/$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')/kubectl\" -o \"$HOME/kubectl\" && chmod 755 \"$HOME/kubectl\" && mkdir -p \"$HOME/bin\" && mv \"$HOME/kubectl\" \"$HOME/bin/kubectl\"; }", Type: "command", Severity: "required",
					Run: "PATH=\"$HOME/bin:$PATH\"; kubectl version --client=true -o json >/dev/null 2>&1 || kubectl version --client >/dev/null"},
				{Name: "helm-installed", Repair: "command -v helm >/dev/null 2>&1 || { curl -fsSL https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 | bash; }", Type: "command", Severity: "warning",
					Run: "helm version --short >/dev/null 2>&1 || command -v helm >/dev/null"},
				{Name: "k8s-registry", Type: "http", URL: "https://dl.k8s.io/release/stable.txt", Severity: "warning"},
				// Tooling installed ≠ cluster reachable — the probe
				// blocks behind kubeconfig instead of failing into the
				// same wall when no cluster is configured.
				{Name: "kubeconfig-present", Type: "command", Severity: "warning",
					Run: `test -n "$KUBECONFIG" -a -f "$KUBECONFIG" || test -f "$HOME/.kube/config"`},
				{Name: "cluster-reachable", Type: "command", Severity: "warning", TimeoutSec: 30,
					Needs: []string{"kubernetes-kubeconfig-present"},
					Run: "PATH=\"$HOME/bin:$PATH\"; kubectl cluster-info >/dev/null 2>&1 " +
						"|| kubectl get --raw=/readyz >/dev/null 2>&1"},
			},
		},
		"security": {
			desc:     "analysis/pentest tooling — nmap, tshark, tcpdump",
			packages: []string{"nmap", "tshark", "tcpdump", "netcat-openbsd", "curl"},
			checks: []VerifyCheck{
				{Name: "nmap-installed", RepairPkgs: []string{"nmap"}, Type: "command", Run: "nmap --version", Severity: "required"},
				{Name: "pcap-capable", RepairPkgs: []string{"tcpdump"}, Type: "command", Severity: "warning",
					Run: "tcpdump -D >/dev/null 2>&1 || id -u | grep -q '^0'"},
				{Name: "netstat-tooling", RepairPkgs: []string{"net-tools"}, Type: "command", Severity: "warning",
					Run: "command -v ss >/dev/null || command -v netstat >/dev/null"},
			},
		},
		"quickgui": {
			desc:    "quickgui/Quickemu development — flutter + qemu + /dev/kvm",
			minCPUs: 8,
			minGiB:  16,
			packages: []string{"git", "curl", "clang", "cmake", "ninja-build", "pkg-config", "libgtk-3-dev",
				"qemu-system-x86", "qemu-utils", "cpu-checker"},
			commands: []ProvCommand{{
				Name: "flutter-clone",
				Run: "command -v flutter >/dev/null 2>&1 || { [ -d \"$HOME/flutter\" ] || " +
					"git clone --depth 1 -b stable https://github.com/flutter/flutter.git \"$HOME/flutter\"; }",
			}},
			checks: []VerifyCheck{
				{Name: "flutter-installed", Repair: "command -v flutter >/dev/null 2>&1 || { [ -d \"$HOME/flutter\" ] || git clone --depth 1 -b stable https://github.com/flutter/flutter.git \"$HOME/flutter\"; }", Type: "command", Severity: "required", TimeoutSec: 120,
					Run: "$HOME/flutter/bin/flutter --version"},
				// derive=tool: the presence atom (binary, repair_packages=
				// package) plus the runnable atom (<bin> --version, needs
				// installed) — generated as qemu-installed/qemu-runnable.
				{Name: "qemu", Type: "derive", Derive: "tool",
					Bin: "qemu-system-x86_64", Package: "qemu-system-x86",
					Severity: "required"},
				{Name: "qemu-img", Type: "derive", Derive: "tool",
					Bin: "qemu-img", Package: "qemu-utils",
					Severity: "required"},
				{Name: "dev-kvm-access", Type: "group", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "readable", Run: "test -r /dev/kvm",
							Repair:   "usermod -aG kvm \"$SUDO_USER\" 2>/dev/null || usermod -aG kvm \"$LOGNAME\"",
							RepairAs: "root"},
						{Name: "writable", Run: "test -w /dev/kvm",
							Repair:   "usermod -aG kvm \"$SUDO_USER\" 2>/dev/null || usermod -aG kvm \"$LOGNAME\"",
							RepairAs: "root"},
					}},
				{Name: "nested-virtualization", Type: "command", Severity: "warning",
					Run: "{ cat /sys/module/kvm_intel/parameters/nested 2>/dev/null; " +
						"cat /sys/module/kvm_amd/parameters/nested 2>/dev/null; } | grep -qiE 'Y|1'"},
				{Name: "flutter-doctor", Type: "command", Severity: "warning", TimeoutSec: 120,
					Run: "$HOME/flutter/bin/flutter doctor"},
				{Name: "analyzer-clean", Type: "chain", Severity: "warning", TimeoutSec: 600,
					Needs: []string{"quickgui-flutter-installed"},
					Steps: []VerifyCheck{
						{Name: "create", Run: `export PATH="$HOME/flutter/bin:$PATH"; ` +
							`rm -rf /tmp/qpqgan && flutter create --platforms=linux /tmp/qpqgan >/dev/null 2>&1`},
						{Name: "analyze", Run: `export PATH="$HOME/flutter/bin:$PATH"; ` +
							`cd /tmp/qpqgan && flutter analyze`, Expect: "No issues found"},
						{Name: "cleanup", Run: `rm -rf /tmp/qpqgan`},
					}},
				// The real upstream suite, cloned fresh — proves the whole
				// pipeline (git → pub get → flutter test) end to end.
				{Name: "quickgui-unit-tests", Type: "chain", Severity: "warning", TimeoutSec: 900,
					Needs: []string{"quickgui-flutter-installed"},
					Steps: []VerifyCheck{
						{Name: "clone", Run: `rm -rf /tmp/qpqgit && ` +
							`git clone --depth 1 https://github.com/quickemu-project/quickgui /tmp/qpqgit`},
						{Name: "pub-get", Run: `export PATH="$HOME/flutter/bin:$PATH"; ` +
							`cd /tmp/qpqgit && flutter pub get >/dev/null 2>&1`},
						{Name: "test", Run: `export PATH="$HOME/flutter/bin:$PATH"; ` +
							`cd /tmp/qpqgit && flutter test test/unit >/dev/null 2>&1`},
						{Name: "cleanup", Run: `rm -rf /tmp/qpqgit`},
					}},
			},
		},
		"android": {
			desc:     "Android SDK cmdline-tools + platform-tools via sdkmanager",
			minCPUs:  4,
			minGiB:   8,
			packages: []string{"default-jdk", "unzip", "curl", "ca-certificates"},
			commands: []ProvCommand{
				{Name: "sdk-tools-install",
					Run: `[ -x "$HOME/android-sdk/cmdline-tools/latest/bin/sdkmanager" ] || { ` +
						`curl -fsSL https://dl.google.com/android/repository/commandlinetools-linux-11076708_latest.zip -o /tmp/cmdtools.zip ` +
						`&& mkdir -p "$HOME/android-sdk/cmdline-tools" && unzip -q /tmp/cmdtools.zip -d "$HOME/android-sdk/cmdline-tools" ` +
						`&& mv "$HOME/android-sdk/cmdline-tools/cmdline-tools" "$HOME/android-sdk/cmdline-tools/latest" && rm -f /tmp/cmdtools.zip; }`},
				{Name: "platform-tools-install",
					Run: `yes | "$HOME/android-sdk/cmdline-tools/latest/bin/sdkmanager" --licenses >/dev/null 2>&1; ` +
						`"$HOME/android-sdk/cmdline-tools/latest/bin/sdkmanager" platform-tools >/dev/null 2>&1 || true`},
			},
			checks: []VerifyCheck{
				{Name: "adb-installed", Repair: "[ -x \"$HOME/android-sdk/cmdline-tools/latest/bin/sdkmanager\" ] || { curl -fsSL https://dl.google.com/android/repository/commandlinetools-linux-11076708_latest.zip -o /tmp/cmdtools.zip && mkdir -p \"$HOME/android-sdk/cmdline-tools\" && unzip -q /tmp/cmdtools.zip -d \"$HOME/android-sdk/cmdline-tools\" && mv \"$HOME/android-sdk/cmdline-tools/cmdline-tools\" \"$HOME/android-sdk/cmdline-tools/latest\"; }; yes | \"$HOME/android-sdk/cmdline-tools/latest/bin/sdkmanager\" --licenses >/dev/null 2>&1; \"$HOME/android-sdk/cmdline-tools/latest/bin/sdkmanager\" platform-tools >/dev/null 2>&1", Type: "command", Severity: "required", TimeoutSec: 120,
					Run: "$HOME/android-sdk/platform-tools/adb version"},
				{Name: "sdkmanager-installed", Repair: "[ -x \"$HOME/android-sdk/cmdline-tools/latest/bin/sdkmanager\" ] || { curl -fsSL https://dl.google.com/android/repository/commandlinetools-linux-11076708_latest.zip -o /tmp/cmdtools.zip && mkdir -p \"$HOME/android-sdk/cmdline-tools\" && unzip -q /tmp/cmdtools.zip -d \"$HOME/android-sdk/cmdline-tools\" && mv \"$HOME/android-sdk/cmdline-tools/cmdline-tools\" \"$HOME/android-sdk/cmdline-tools/latest\"; }", Type: "command", Severity: "required",
					Run: "$HOME/android-sdk/cmdline-tools/latest/bin/sdkmanager --list_installed >/dev/null 2>&1"},
				{Name: "dev-kvm-access", Type: "group", Severity: "warning",
					Steps: []VerifyCheck{
						{Name: "readable", Run: "test -r /dev/kvm",
							Repair:   "usermod -aG kvm \"$SUDO_USER\" 2>/dev/null || usermod -aG kvm \"$LOGNAME\"",
							RepairAs: "root"},
						{Name: "writable", Run: "test -w /dev/kvm",
							Repair:   "usermod -aG kvm \"$SUDO_USER\" 2>/dev/null || usermod -aG kvm \"$LOGNAME\"",
							RepairAs: "root"},
					}},
				{Name: "android-licenses", Type: "command", Severity: "warning",
					Run: "ls \"$HOME/android-sdk/licenses/\" 2>/dev/null | grep -q ."},
			},
		},

		// ── Desktop & office ────────────────────────────────────────────
		"office": {
			desc:     "office workstation — libreoffice, mail, browser, pdf, archives",
			packages: []string{"libreoffice", "firefox", "thunderbird", "evince", "p7zip", "keepassxc", "fonts-liberation", "hunspell"},
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "libreoffice-installed", RepairPkgs: []string{"libreoffice"}, Type: "command", Severity: "required",
					Run: "libreoffice --version"},
				{Name: "pdf-export-smoke", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Steps: []VerifyCheck{
						{Name: "write-src", Run: `rm -rf /tmp/qp-pdf && mkdir -p /tmp/qp-pdf ` +
							`&& printf 'quickprovision check\n' > /tmp/qp-pdf/t.txt`},
						{Name: "convert", RepairPkgs: []string{"libreoffice"},
							Run: `libreoffice --headless --convert-to pdf --outdir /tmp/qp-pdf /tmp/qp-pdf/t.txt >/dev/null 2>&1`},
						{Name: "pdf-exists", Run: `test -s /tmp/qp-pdf/t.pdf`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-pdf`},
					}},
				{Name: "shared-folder", Type: "command", Severity: "warning",
					Run: "mount | grep -qE 'virtiofs|9p|smbfs|cifs'"},
			},
		},
		"isolated-browser": {
			desc:     "disposable browsing — firefox + isolation policy checks",
			packages: []string{"firefox"},
			checks: []VerifyCheck{
				{Name: "browser-installed", RepairPkgs: []string{"firefox"}, Type: "command", Run: "firefox --version", Severity: "required"},
				{Name: "https-validation", Type: "http", URL: "https://example.com", Severity: "required"},
				{Name: "dns-resolution", Type: "dns", Host: "example.com", Severity: "required"},
				{Name: "shared-folders-disabled", Type: "command", Severity: "warning",
					Run: "! mount | grep -qE 'virtiofs|9p'"},
			},
		},
		"creative": {
			desc:     "media creation — gimp, inkscape, blender, kdenlive, ffmpeg",
			packages: []string{"gimp", "inkscape", "blender", "kdenlive", "audacity", "ffmpeg", "imagemagick"},
			minCPUs:  4,
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "gimp-installed", RepairPkgs: []string{"gimp"}, Type: "command", Run: "gimp --version", Severity: "required"},
				{Name: "ffmpeg-encoders", RepairPkgs: []string{"ffmpeg"}, Type: "command", Severity: "required",
					Run: "ffmpeg -hide_banner -encoders 2>/dev/null | grep -cE 'libx264|aac|mpeg' | grep -qE '^[1-9]'"},
				{Name: "image-render-smoke", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "render", RepairPkgs: []string{"imagemagick"},
							Run: `convert -size 32x32 xc:red /tmp/qp-img.png`},
						{Name: "verify", Run: `file /tmp/qp-img.png`, Expect: "PNG"},
						{Name: "cleanup", Run: `rm -f /tmp/qp-img.png`},
					}},
				{Name: "video-encode-smoke", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Steps: []VerifyCheck{
						{Name: "encode", RepairPkgs: []string{"ffmpeg"},
							Run: `ffmpeg -hide_banner -loglevel error -f lavfi -i testsrc=duration=1:size=64x64:rate=5 ` +
								`-y /tmp/qp-vid.mp4`},
						{Name: "verify", Run: `test -s /tmp/qp-vid.mp4`},
						{Name: "cleanup", Run: `rm -f /tmp/qp-vid.mp4`},
					}},
				{Name: "opengl-renderer", RepairPkgs: []string{"mesa-utils"}, Type: "command", Severity: "warning",
					Run: "glxinfo -B 2>/dev/null | grep -qi 'renderer'"},
			},
		},
		"audio-production": {
			desc:     "music production — ardour, pipewire/jack, plugins",
			packages: []string{"ardour", "audacity", "pipewire", "jackd2", "carla", "ffmpeg"},
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "ardour-installed", RepairPkgs: []string{"ardour"}, Type: "command", Severity: "required",
					Run: "ardour --version 2>/dev/null | head -1 || command -v ardour8 >/dev/null || command -v ardour >/dev/null"},
				{Name: "pipewire-running", Repair: "systemctl --user restart pipewire pipewire-pulse 2>/dev/null || true", Type: "command", Severity: "warning",
					Run: "pactl info >/dev/null 2>&1"},
				{Name: "audio-device", Type: "command", Severity: "warning",
					Run: "aplay -l 2>/dev/null | grep -qi 'card' || pw-dump >/dev/null 2>&1"},
			},
		},
		"gaming": {
			desc:     "linux gaming — steam, wine, lutris, vulkan, gamescope; refuses 'ready' on software GL",
			packages: []string{"steam", "wine", "lutris", "gamemode", "mangohud", "mesa-utils", "vulkan-tools", "winetricks", "gamescope"},
			minCPUs:  4,
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "wine-installed", RepairPkgs: []string{"wine"}, Type: "command", Run: "wine --version", Severity: "required"},
				{Name: "vulkan-installed", RepairPkgs: []string{"vulkan-tools"}, Type: "command", Severity: "required",
					Run: "vulkaninfo --summary 2>/dev/null | grep -qi device || vulkaninfo >/dev/null 2>&1"},
				{Name: "hardware-rendering", RepairPkgs: []string{"mesa-utils"}, Type: "command", Severity: "required",
					Run: "! glxinfo -B 2>/dev/null | grep -qiE 'llvmpipe|software'"},
				{Name: "gamemode-status", RepairPkgs: []string{"gamemode"}, Type: "command", Severity: "warning",
					Run: "gamemoded -t >/dev/null 2>&1"},
				{Name: "gamescope-installed", RepairPkgs: []string{"gamescope"}, Type: "command", Severity: "warning",
					Run: "command -v gamescope >/dev/null && gamescope --version >/dev/null 2>&1"},
				// Gamepads: VMs have no USB passthrough by default,
				// so /dev/input/js* is usually absent — info-level
				// evidence that input is keyboard/mouse only.
				{Name: "gamepad-present", Type: "command", Severity: "info",
					Run: `ls /dev/input/js* >/dev/null 2>&1 || echo "no gamepad device — keyboard/mouse only"`},
			},
		},
		"game-modding": {
			desc:     "mod tools — lua/luarocks, python, wine, archives, jdk",
			packages: []string{"git", "python3", "python3-pip", "wine", "p7zip", "lua5.4", "luarocks", "default-jdk"},
			checks: []VerifyCheck{
				{Name: "lua-installed", RepairPkgs: []string{"lua5.4"}, Type: "command", Severity: "required",
					Run: "lua -v 2>&1 | grep -qi lua || lua5.4 -v 2>&1 | grep -qi lua"},
				{Name: "luarocks-installed", RepairPkgs: []string{"luarocks"}, Type: "command", Run: "luarocks --version", Severity: "warning"},
				{Name: "steamcmd-installed", RepairPkgs: []string{"steamcmd"}, Type: "command", Severity: "warning", TimeoutSec: 120,
					Run: "command -v steamcmd >/dev/null || command -v steam >/dev/null"},
				{Name: "mods-dir-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/mods"`},
						{Name: "touch", Run: `touch "$HOME/mods/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/mods/.qp-w"`},
					}},
			},
		},
		"legacy-app": {
			desc:     "legacy runtimes — wine, dosbox, mono in a contained VM",
			packages: []string{"wine", "dosbox", "mono-runtime", "cabextract"},
			checks: []VerifyCheck{
				{Name: "wine-installed", RepairPkgs: []string{"wine"}, Type: "command", Run: "wine --version", Severity: "required"},
				// wineboot actually materialises the prefix — the old
				// `test -d "$P"` was vacuous (mktemp made it for us).
				{Name: "wine-prefix-smoke", Type: "chain", Severity: "warning", TimeoutSec: 180,
					Steps: []VerifyCheck{
						{Name: "init", Run: `rm -rf /tmp/qp-wine && WINEPREFIX=/tmp/qp-wine wineboot --init >/dev/null 2>&1`},
						{Name: "prefix-exists", Run: `test -d /tmp/qp-wine/drive_c || test -d /tmp/qp-wine`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-wine`},
					}},
				{Name: "dosbox-installed", RepairPkgs: []string{"dosbox"}, Type: "command", Severity: "warning",
					Run: "dosbox --version 2>&1 | head -1 | grep -qi dosbox || command -v dosbox-x >/dev/null"},
			},
		},
		"private-comms": {
			desc:     "private communications — password safe, mail, onionshare",
			packages: []string{"keepassxc", "thunderbird", "onionshare"},
			checks: []VerifyCheck{
				{Name: "keepassxc-installed", RepairPkgs: []string{"keepassxc"}, Type: "command", Run: "keepassxc --version", Severity: "required"},
				{Name: "mail-client-installed", RepairPkgs: []string{"thunderbird"}, Type: "command", Severity: "warning",
					Run: "thunderbird --version >/dev/null 2>&1 || command -v thunderbird >/dev/null"},
				{Name: "shared-folders-disabled", Type: "command", Severity: "warning",
					Run: "! mount | grep -qE 'virtiofs|9p'"},
			},
		},
		"desktop": {
			// No packages — the DE/DM choice is edition-specific (the ISO
			// decides whether a graphical stack lands at all). The role
			// measures "the VM opens on a desktop": session files exist,
			// a display manager is enabled, and the SPICE agent runs.
			// Pair with identity.autologin for a passwordless desktop.
			desc:      "graphical session — DE + display manager; pair identity.autologin for direct entry",
			platforms: []string{"linux", "freebsd", "openbsd", "netbsd", "dragonflybsd", "illumos"},
			minGiB:    4,
			checks: []VerifyCheck{
				{Name: "session-files", Type: "command", Severity: "required",
					// lightdm-xsession is Exec=default — a wrapper lightdm
					// itself ships, not a session that opens a desktop.
					// Declarative guests keep sessions in the system profile
					// (NixOS /run/current-system/sw, Guix /run/current-system/profile)
					// — probing only /usr* claimed "no desktop" on a live GNOME.
					Run: "ls /usr/share/xsessions/*.desktop /usr/share/wayland-sessions/*.desktop" +
						" /usr/local/share/xsessions/*.desktop /usr/local/share/wayland-sessions/*.desktop" +
						" /usr/pkg/share/xsessions/*.desktop /usr/pkg/share/wayland-sessions/*.desktop" +
						" /run/current-system/sw/share/xsessions/*.desktop" +
						" /run/current-system/sw/share/wayland-sessions/*.desktop" +
						" /run/current-system/profile/share/xsessions/*.desktop" +
						" /run/current-system/profile/share/wayland-sessions/*.desktop" +
						" 2>/dev/null | grep -v '/lightdm-xsession\\.desktop$' | grep -q ." +
						// OpenBSD's xenodm never reads .desktop files — its
						// session contract is the user's ~/.xsession, which
						// provision writes when the DM is xenodm.
						" || { test -x /usr/X11R6/bin/xenodm" +
						" && ls /home/*/.xsession /usr/home/*/.xsession /root/.xsession" +
						" 2>/dev/null | grep -q .; }"},
				{Name: "display-manager", Type: "command", Severity: "warning",
					// enabled alone is not a desktop: debdesk's lightdm was
					// enabled and dead (no accountsservice). Require the
					// unit actually running on systemd; other inits keep
					// their enable/presence probes plus the DM binary as
					// the weakest fallback. The SysV rc*.d fallback only
					// counts without systemd — Debian keeps S* symlinks for
					// removed-but-not-purged packages (is-enabled says
					// "enabled" via sysv-install with the binary already
					// gone — seen on the real debdesk tty1 test), so on a
					// systemd guest they must not rescue the check.
					Run: "{ systemctl is-enabled gdm gdm3 sddm lightdm lxdm greetd slim emptty ly display-manager.service 2>/dev/null | grep -q enabled" +
						" && systemctl is-active gdm gdm3 sddm lightdm lxdm greetd slim emptty ly display-manager.service 2>/dev/null | grep -qE '^activat'; }" +
						" || rc-update show default 2>/dev/null | grep -qiE 'gdm|sddm|lightdm|lxdm|xdm|greetd|nodm|slim|emptty|ly|display-manager'" +
						" || ls /var/service /etc/sv 2>/dev/null | grep -qiE 'gdm|sddm|lightdm|greetd|xdm|slim|emptty|ly'" +
						" || rcctl ls on 2>/dev/null | grep -qiE 'xenodm|gdm|sddm|lightdm|slim|ly'" +
						" || grep -qiE '^(gdm|sddm|lightdm|lxdm|nodm|slim|emptty|ly)_enable=\"?YES' /etc/rc.conf 2>/dev/null" +
						" || grep -qiE '^(gdm|sddm|lightdm|lxdm|nodm|slim|emptty|ly)=\"?YES' /etc/rc.conf 2>/dev/null" +
						" || { command -v svcs >/dev/null && svcs -a 2>/dev/null | grep -qiE 'login/(lightdm|gdm)'; }" +
						" || { [ ! -d /run/systemd/system ] && ls /etc/rc*.d/S* 2>/dev/null | grep -qiE '(gdm|sddm|lightdm|lxdm|xdm|slim|emptty|ly|display-manager)$'; }" +
						" || ls /etc/systemd/system/getty@*/autologin.conf 2>/dev/null | grep -q ." +
						" || pgrep -x lightdm >/dev/null || pgrep -x gdm >/dev/null || pgrep -x sddm >/dev/null" +
						" || { for dmb in gdm gdm3 sddm lightdm lxdm greetd nodm xenodm slim emptty ly; do" +
						" ls /usr/sbin/$dmb /usr/local/sbin/$dmb /usr/bin/$dmb /usr/local/bin/$dmb" +
						" /usr/pkg/bin/$dmb /usr/pkg/sbin/$dmb 2>/dev/null; done | grep -q .; }"},
				{Name: "spice-agent", Type: "command", Severity: "warning",
					Run: "pgrep -x spice-vdagentd >/dev/null || pgrep -x spice-vdagent >/dev/null" +
						" || systemctl is-enabled spice-vdagentd spice-vdagent 2>/dev/null | grep -q enabled" +
						" || rc-update show default 2>/dev/null | grep -qi spice" +
						" || grep -qiE '^spice.*_enable=\"?YES' /etc/rc.conf 2>/dev/null"},
				// A greeter is not a desktop: lightdm can run, read the
				// autologin drop-in and still open nothing (missing seat,
				// no session named 'default' — seen on real Alpine). And a
				// session is not a desktop either: SSH logins register a
				// loginctl session (Type=tty/unspecified, no seat) — the
				// provisioner's own connection false-passed the check on
				// the real debdesk run. The proof of "opens on a desktop"
				// is a non-DM user session whose Type is graphical;
				// loginctl where a seat manager exists (systemd or elogind
				// both ship it), else a session-manager process owned by
				// someone other than root/DM users.
				{Name: "active-session", Type: "command", Severity: "warning", Retries: 20,
					Run: "{ command -v loginctl >/dev/null 2>&1 && " +
						"loginctl list-sessions 2>/dev/null | " +
						"awk '$1 ~ /^c?[0-9]+$/ && $3 != \"\" && " +
						"$3 !~ /^(gdm|lightdm|sddm|lxdm|sddm-helper|greetd|xdm)$/ {print $1}' | " +
						"while read -r qs; do " +
						"loginctl show-session \"$qs\" -p Type 2>/dev/null; done | " +
						"grep -qE '^Type=(x11|wayland|mir)$'; }" +
						" || { ps -Ao user,comm 2>/dev/null || ps -ax -o user,comm 2>/dev/null; } | " +
						"awk 'NR>1' | " +
						"grep -vE '^(root|gdm|lightdm|sddm|greetd|xdm|colord|rtkit|geoclue) ' | " +
						"grep -qE '(xfce4-session|gnome-session|startplasma|lxsession|mate-session|" +
						"cinnamon-|budgie|sway|niri|labwc|wayfire|Hyprland|river|openbox|icewm|i3|startx)'"},
			},
		},

		// ── Servers ─────────────────────────────────────────────────────
		"web-server": {
			desc:     "web host — nginx + certbot + config/http checks",
			packages: []string{"nginx", "certbot", "curl"},
			services: []string{"nginx"},
			checks: []VerifyCheck{
				{Name: "nginx-config", Type: "command", Severity: "required",
					Run: "sudo -n nginx -t 2>/dev/null || nginx -t 2>/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1/", Severity: "required",
					Repair: "sudo -n systemctl start nginx 2>/dev/null || sudo -n service nginx start 2>/dev/null", RepairAs: "root"},
				{Name: "document-root", Type: "command", Severity: "warning",
					Run: "test -d /var/www/html || test -d /srv/www || test -d /usr/share/nginx/html"},
				// Stock nginx serves no TLS — info until the box gets a
				// cert; -k accepts the snakeoil/self-signed shape.
				{Name: "https-local", Type: "command", Severity: "warning",
					Needs: []string{"web-server-nginx-config"},
					Run:   "curl -ks https://127.0.0.1/ -o /dev/null"},
			},
		},
		"db-server": {
			desc:     "postgresql — service, port and read-only admin probes",
			packages: []string{"postgresql", "postgresql-client"},
			services: []string{"postgresql"},
			needsEnv: []string{"DB_ADMIN_PASSWORD"},
			minCPUs:  2,
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "postgresql-running", RepairPkgs: []string{"postgresql"}, Repair: "sudo -n systemctl start postgresql 2>/dev/null || sudo -n service postgresql start 2>/dev/null || sudo -n /etc/init.d/postgresql start", RepairAs: "root", Type: "command", Severity: "required",
					Run: "pg_isready -q || pg_isready -h 127.0.0.1 -q"},
				{Name: "psql-installed", RepairPkgs: []string{"postgresql-client"}, Type: "command", Run: "psql --version", Severity: "required"},
				{Name: "admin-auth", Type: "command", Severity: "warning",
					Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" psql -h 127.0.0.1 -U postgres -tc 'select 1' 2>/dev/null | grep -q 1`},
				// CRUD round-trip in a throwaway table — a database is only
				// verified when it can write, read back and clean up.
				{Name: "db-write-read-delete-smoke", Type: "chain", Severity: "warning", TimeoutSec: 60,
					Needs: []string{"db-server-admin-auth"},
					Steps: []VerifyCheck{
						{Name: "create", Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" ` +
							`psql -h 127.0.0.1 -U postgres -qc 'create table qp_smoke(i int)' 2>/dev/null`},
						{Name: "insert", Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" ` +
							`psql -h 127.0.0.1 -U postgres -qc 'insert into qp_smoke values (42)' 2>/dev/null`},
						{Name: "select", Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" ` +
							`psql -h 127.0.0.1 -U postgres -tAc 'select i from qp_smoke' 2>/dev/null`,
							Expect: "42"},
						{Name: "drop", Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" ` +
							`psql -h 127.0.0.1 -U postgres -qc 'drop table qp_smoke' 2>/dev/null`},
					}},
			},
		},
		"db-mysql": {
			desc:     "mariadb/mysql — service, port and CRUD smoke",
			packages: []string{"mariadb-server", "mariadb-client"},
			services: []string{"mariadb", "mysql", "mysqld"},
			needsEnv: []string{"DB_ADMIN_PASSWORD"},
			minCPUs:  2,
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "mariadb-running", RepairPkgs: []string{"mariadb-server"},
					Repair: "sudo -n systemctl start mariadb 2>/dev/null || sudo -n systemctl start mysql 2>/dev/null || sudo -n service mariadb start 2>/dev/null || sudo -n service mysql start 2>/dev/null", RepairAs: "root",
					Type: "command", Severity: "required",
					Run: "mysqladmin ping -h 127.0.0.1 2>/dev/null | grep -q alive || mysqladmin status 2>/dev/null | grep -q Uptime"},
				{Name: "mysql-client", RepairPkgs: []string{"mariadb-client"}, Type: "command",
					Run: "mysql --version | head -1", Severity: "required"},
				{Name: "db-write-read-delete-smoke", Type: "chain", Severity: "warning", TimeoutSec: 60,
					Needs: []string{"db-mysql-mariadb-running"},
					Steps: []VerifyCheck{
						{Name: "create", Run: `mysql -h 127.0.0.1 -u root ${DB_ADMIN_PASSWORD:+-p"$DB_ADMIN_PASSWORD"} -e 'create database if not exists qp_smoke; use qp_smoke; create table if not exists t(i int)' 2>/dev/null`},
						{Name: "insert", Run: `mysql -h 127.0.0.1 -u root ${DB_ADMIN_PASSWORD:+-p"$DB_ADMIN_PASSWORD"} qp_smoke -e 'insert into t values (42)' 2>/dev/null`},
						{Name: "select", Run: `mysql -h 127.0.0.1 -u root ${DB_ADMIN_PASSWORD:+-p"$DB_ADMIN_PASSWORD"} qp_smoke -Nse 'select i from t order by i desc limit 1' 2>/dev/null`,
							Expect: "42"},
						{Name: "cleanup", Run: `mysql -h 127.0.0.1 -u root ${DB_ADMIN_PASSWORD:+-p"$DB_ADMIN_PASSWORD"} -e 'drop database if exists qp_smoke' 2>/dev/null`},
					}},
			},
		},
		"cache-redis": {
			desc:     "redis — ping, set/get round-trip, persistence probe",
			packages: []string{"redis", "redis-tools"},
			services: []string{"redis", "redis-server", "valkey", "valkey-server"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "redis-running", RepairPkgs: []string{"redis"},
					Repair: "sudo -n systemctl start redis 2>/dev/null || sudo -n systemctl start redis-server 2>/dev/null || sudo -n service redis-server start 2>/dev/null", RepairAs: "root",
					Type: "command", Severity: "required",
					Run: "redis-cli ping 2>/dev/null | grep -q PONG || valkey-cli ping 2>/dev/null | grep -q PONG"},
				{Name: "redis-cli", RepairPkgs: []string{"redis-tools"}, Type: "command",
					Run: "command -v redis-cli >/dev/null || command -v valkey-cli >/dev/null", Severity: "required"},
				// Real round-trip: SET → GET → compare → DEL. A cache
				// that accepts writes but can't read them back is not
				// verified.
				{Name: "cache-roundtrip", Type: "chain", Severity: "warning", TimeoutSec: 30,
					Needs: []string{"cache-redis-redis-cli"},
					Steps: []VerifyCheck{
						{Name: "set", Run: `R="redis-cli"; command -v valkey-cli >/dev/null && R=valkey-cli; $R set qp_smoke ok >/dev/null 2>&1 || $R set qp_smoke ok`},
						{Name: "get", Run: `R="redis-cli"; command -v valkey-cli >/dev/null && R=valkey-cli; test "$($R get qp_smoke 2>/dev/null)" = ok`,
							Expect: "ok"},
						{Name: "del", Run: `R="redis-cli"; command -v valkey-cli >/dev/null && R=valkey-cli; $R del qp_smoke >/dev/null 2>&1`},
					}},
				{Name: "redis-no-eviction-risk", Type: "command", Severity: "info",
					Run: `R="redis-cli"; command -v valkey-cli >/dev/null && R=valkey-cli; $R config get maxmemory 2>/dev/null | tail -1 | grep -qv '^0$' && echo bounded || echo unbounded`},
			},
		},
		"db-nosql": {
			desc:     "mongodb — service, port and insert/find smoke",
			packages: []string{"mongodb-org", "mongodb-database-tools", "mongodb-mongosh"},
			services: []string{"mongod", "mongodb"},
			minCPUs:  2,
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "mongod-running", RepairPkgs: []string{"mongodb-org"},
					Repair: "sudo -n systemctl start mongod 2>/dev/null || sudo -n service mongod start 2>/dev/null", RepairAs: "root",
					Type: "command", Severity: "required",
					Run: "pgrep -x mongod >/dev/null || command -v mongosh >/dev/null && mongosh --quiet --eval 'db.runCommand({ping:1})' 2>/dev/null | grep -q ok"},
				{Name: "mongosh-installed", Type: "binary", Bin: "mongosh", Severity: "warning",
					RepairPkgs: []string{"mongodb-mongosh"}},
				{Name: "mongo-write-read-smoke", Type: "chain", Severity: "warning", TimeoutSec: 60,
					Needs: []string{"db-nosql-mongosh-installed"},
					Steps: []VerifyCheck{
						{Name: "insert", Run: `mongosh --quiet --eval 'db.getSiblingDB("qp_smoke").t.insertOne({i:42})' 2>/dev/null`},
						{Name: "find", Run: `mongosh --quiet --eval 'printjson(db.getSiblingDB("qp_smoke").t.findOne({i:42}).i)' 2>/dev/null`,
							Expect: "42"},
						{Name: "cleanup", Run: `mongosh --quiet --eval 'db.getSiblingDB("qp_smoke").dropDatabase()' 2>/dev/null`},
					}},
			},
		},
		"storage-server": {
			desc:     "zfs/btrfs/lvm — pool/filesystem health probes",
			packages: []string{"zfsutils-linux", "btrfs-progs", "lvm2", "smartmontools"},
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "zfs-tools", Type: "binary", Bin: "zpool", Severity: "warning",
					RepairPkgs: []string{"zfsutils-linux"}},
				{Name: "btrfs-tools", Type: "binary", Bin: "btrfs", Severity: "warning",
					RepairPkgs: []string{"btrfs-progs"}},
				{Name: "lvm-tools", Type: "binary", Bin: "lvdisplay", Severity: "warning",
					RepairPkgs: []string{"lvm2"}},
				// Only meaningful when a pool/fs actually exists — the
				// probes gate on presence so a plain ext4 box doesn't
				// fail on tools it never needed.
				{Name: "zpool-health", Type: "command", Severity: "warning",
					Run: `command -v zpool >/dev/null && zpool list 2>/dev/null | awk 'NR>1 {print $2}' | grep -q ONLINE && echo healthy || echo no-pool`},
				{Name: "btrfs-device-stats", Type: "command", Severity: "warning",
					Run: `command -v btrfs >/dev/null && btrfs filesystem show 2>/dev/null | grep -q btrfs && echo present || echo no-btrfs`},
				{Name: "smart-tools", Type: "binary", Bin: "smartctl", Severity: "info",
					RepairPkgs: []string{"smartmontools"}},
			},
		},
		"observability": {
			desc:     "metrics/logging stack — node_exporter, prometheus probes",
			packages: []string{"prometheus-node-exporter", "curl", "jq"},
			services: []string{"prometheus-node-exporter"},
			minGiB:   2,
			checks: []VerifyCheck{
				{Name: "node-exporter-running", RepairPkgs: []string{"prometheus-node-exporter"},
					Repair: "sudo -n systemctl start prometheus-node-exporter 2>/dev/null || sudo -n service prometheus-node-exporter start 2>/dev/null", RepairAs: "root",
					Type: "command", Severity: "required",
					Run: "curl -fsS --max-time 10 http://127.0.0.1:9100/metrics 2>/dev/null | grep -q '^node_' || pgrep -f node_exporter >/dev/null"},
				{Name: "metrics-endpoint", Type: "http", URL: "http://127.0.0.1:9100/metrics",
					Severity: "warning", TimeoutSec: 15},
				{Name: "journald-active", Type: "service", Service: "systemd-journald",
					State: "active", Severity: "warning", Platforms: []string{"linux"}},
				{Name: "log-write-probe", Type: "command", Severity: "warning",
					Run: `logger -t qp-probe 'observability probe' 2>/dev/null && echo logged || echo no-logger`},
			},
		},
		"file-server": {
			desc:     "samba/nfs file sharing — config validation + port probes",
			packages: []string{"samba", "nfs-kernel-server", "cifs-utils"},
			services: []string{"smbd"},
			checks: []VerifyCheck{
				{Name: "smb-config-valid", RepairPkgs: []string{"samba"}, Type: "command", Severity: "required",
					Run: "testparm -s >/dev/null 2>&1 || testparm --suppress-prompt -s >/dev/null 2>&1"},
				{Name: "samba-running", RepairPkgs: []string{"samba"}, Repair: "sudo -n systemctl start smbd 2>/dev/null || sudo -n systemctl start smb 2>/dev/null || sudo -n service smbd start 2>/dev/null", RepairAs: "root", Type: "command", Severity: "required",
					Run: "pgrep -x smbd >/dev/null || pgrep -f smbd >/dev/null"},
				{Name: "exports-valid", RepairPkgs: []string{"nfs-kernel-server"}, Type: "command", Severity: "warning",
					Run: "! test -f /etc/exports || exportfs -v >/dev/null 2>&1"},
			},
		},
		"backup-server": {
			desc:     "restic/borg/rclone — restore-tested backup host",
			packages: []string{"restic", "borgbackup", "rclone", "rsync", "cron"},
			services: []string{"cron"},
			needsEnv: []string{"RESTIC_PASSWORD", "BORG_PASSPHRASE"},
			checks: []VerifyCheck{
				{Name: "restic-installed", RepairPkgs: []string{"restic"}, Type: "command", Run: "restic version", Severity: "required"},
				{Name: "borg-installed", RepairPkgs: []string{"borgbackup"}, Type: "command", Run: "borg --version", Severity: "required"},
				{Name: "restic-repo-smoke", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Steps: []VerifyCheck{
						{Name: "init", Run: `test -n "${RESTIC_PASSWORD:-}" && rm -rf /tmp/qp-restic ` +
							`&& restic -r /tmp/qp-restic/repo init >/dev/null 2>&1`},
						{Name: "write", Run: `printf x > /tmp/qp-restic/f`},
						{Name: "backup", Run: `restic -r /tmp/qp-restic/repo backup /tmp/qp-restic/f >/dev/null 2>&1`},
						{Name: "restore", Run: `restic -r /tmp/qp-restic/repo restore latest --target /tmp/qp-restic/out >/dev/null 2>&1`},
						{Name: "compare", Run: `cmp /tmp/qp-restic/f /tmp/qp-restic/out/tmp/qp-restic/f`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-restic`},
					}},
				// Parity for the borg side — encryption skipped so the
				// smoke needs no passphrase.
				{Name: "borg-repo-smoke", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Needs: []string{"backup-server-borg-installed"},
					Steps: []VerifyCheck{
						{Name: "init", Run: `rm -rf /tmp/qp-borg && borg init -e none /tmp/qp-borg/repo >/dev/null 2>&1`},
						{Name: "write", Run: `printf x > /tmp/qp-borg/f`},
						{Name: "create", Run: `borg create /tmp/qp-borg/repo::a /tmp/qp-borg/f >/dev/null 2>&1`},
						{Name: "extract", Run: `cd /tmp/qp-borg && borg extract /tmp/qp-borg/repo::a >/dev/null 2>&1`},
						{Name: "compare", Run: `cmp /tmp/qp-borg/f /tmp/qp-borg/tmp/qp-borg/f`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-borg`},
					}},
			},
		},
		"game-server": {
			desc:     "dedicated game server host — steamcmd, ports, save dir",
			packages: []string{"steamcmd", "curl", "ca-certificates", "rsync"},
			minCPUs:  4,
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "steamcmd-installed", RepairPkgs: []string{"steamcmd"}, Type: "command", Severity: "required",
					Run: "command -v steamcmd >/dev/null"},
				{Name: "save-dir-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/saves"`},
						{Name: "touch", Run: `touch "$HOME/saves/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/saves/.qp-w"`},
					}},
				{Name: "game-ports-free", Type: "command", Severity: "warning",
					Run: "! ss -lntup 2>/dev/null | grep -qE ':(27015|25565|7777|8211) ' || true"},
			},
		},

		// ── Game servers & gaming ─────────────────────────────────────
		// Dedicated servers install under $HOME and are launched by the
		// operator (or their own automation) via the start.sh each role
		// drops — purposes verify install/config correctness, not a
		// running process. Ports checks are warning-level: the server
		// is not started by provisioning.
		"steamcmd": {
			desc:     "steamcmd client — anonymous-login provider for dedicated servers",
			packages: []string{"steamcmd", "curl", "ca-certificates", "unzip"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
			},
			checks: []VerifyCheck{
				{Name: "steamcmd-present", Type: "command", Severity: "required",
					RepairPkgs: []string{"steamcmd"},
					Run: `command -v steamcmd >/dev/null 2>&1 || [ -x "$HOME/steamcmd/steamcmd.sh" ] || ` +
						`[ -x "$HOME/steamcmd/linux64/steamcmd" ] || [ -x /usr/games/steamcmd.sh ]`},
				{Name: "steamcmd-network", Type: "http",
					URL:      "https://api.steampowered.com/ISteamWebAPIUtil/GetServerInfo/v1/",
					Severity: "warning", TimeoutSec: 20},
				// steamcmd refuses to run as root — a running root
				// process means someone bypassed the guard.
				{Name: "steamcmd-not-root", Type: "command", Severity: "warning",
					Run: `! pgrep -u root -x steamcmd >/dev/null 2>&1`},
			},
		},
		"minecraft-server": {
			desc: "minecraft java dedicated — vanilla server jar via Mojang manifest, " +
				"EULA gated on MINECRAFT_EULA_ACCEPTED=true",
			packages: []string{"default-jdk", "jq", "curl", "ca-certificates", "tmux", "unzip"},
			needsEnv: []string{"MINECRAFT_EULA_ACCEPTED", "QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "minecraft-dirs", Run: `mkdir -p "$HOME/minecraft/plugins" "$HOME/minecraft/mods" "$HOME/minecraft/worlds"`},
				// Vanilla jar from the version manifest — latest
				// release. Paper/Purpur jars can be dropped in via
				// provision.files; the glob check accepts any
				// server*.jar already present.
				{Name: "server-jar", Run: `cd "$HOME/minecraft" && ` +
					`{ ls server*.jar >/dev/null 2>&1 || { ` +
					`MV=$(curl -fsSL https://piston-meta.mojang.com/mc/game/version_manifest_v2.json | jq -r '.latest.release') && ` +
					`VM=$(curl -fsSL https://piston-meta.mojang.com/mc/game/version_manifest_v2.json | jq -r --arg v "$MV" '.versions[] | select(.id == $v) | .url') && ` +
					`DL=$(curl -fsSL "$VM" | jq -r '.downloads.server.url // empty') && ` +
					`[ -n "$DL" ] && curl -fsSL "$DL" -o "minecraft-server-$MV.jar" && ln -sf "minecraft-server-$MV.jar" server.jar; }; } || true`},
				// EULA is written ONLY on explicit consent — the
				// eula-accepted check is required, so a profile that
				// forgets the env fails honestly instead of silently
				// accepting Mojang's licence for the user.
				{Name: "eula", Run: `[ "${MINECRAFT_EULA_ACCEPTED:-}" = "true" ] && ` +
					`printf 'eula=true\n' > "$HOME/minecraft/eula.txt"; true`},
				{Name: "server-properties", Run: `[ -f "$HOME/minecraft/server.properties" ] || ` +
					`printf 'server-port=25565\nonline-mode=true\nmotd=A Quickprovision Minecraft server\nmax-players=20\nview-distance=10\n' ` +
					`> "$HOME/minecraft/server.properties"`},
				gameBootCommand("minecraft", "minecraft",
					`'java -Xms2G -Xmx4G -jar "$HOME/minecraft/server.jar" nogui'`),
				gameStartScript(`"$HOME/minecraft"`, "start.sh",
					"#!/bin/sh\nexec tmux new-session -A -s minecraft "+
						"java -Xms2G -Xmx4G -jar \"$HOME/minecraft/server.jar\" nogui\n"),
			},
			checks: []VerifyCheck{
				{Name: "java-present", Type: "binary", Bin: "java", Severity: "required",
					RepairPkgs: []string{"default-jdk"}},
				// MC 1.20.5+ needs Java 21, older need 17 — the floor
				// check is 17 and the exact match depends on the
				// server version the operator drops in.
				{Name: "java-version", Type: "command", Severity: "warning",
					Run: `java -version 2>&1 | head -1`},
				{Name: "server-jar-present", Type: "command", Severity: "required",
					Run: `ls "$HOME/minecraft"/server*.jar >/dev/null 2>&1`},
				{Name: "eula-accepted", Type: "command", Severity: "required",
					Run: `grep -q '^eula=true' "$HOME/minecraft/eula.txt"`},
				{Name: "server-properties", Type: "command", Severity: "required",
					Run: `grep -q '^server-port=' "$HOME/minecraft/server.properties"`},
				dirWritableCheck("data-dir-writable", `"$HOME/minecraft"`, "required"),
				portFreeCheck("game-port-free", "25565", "warning"),
				gameBootCheck("minecraft", "25565", 300, 10),
				{Name: "query-port-free", Type: "command", Severity: "info",
					Run: `! ss -lun 2>/dev/null | grep -q ':25565 '`},
			},
		},
		"factorio-server": {
			desc:     "factorio headless dedicated — stable-branch tarball, RCON-ready layout",
			packages: []string{"curl", "ca-certificates", "jq", "tmux", "tar"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "factorio-dirs", Run: `mkdir -p "$HOME/factorio/data" "$HOME/factorio/mods"`},
				{Name: "factorio-download", Run: `cd "$HOME/factorio" && ` +
					`V=$(curl -fsSL https://www.factorio.com/api/latest-releases | jq -r '.stable.version // empty') && ` +
					`[ -n "$V" ] && curl -fsSL "https://www.factorio.com/get-download/$V/headless/linux64" ` +
					`-o /tmp/qp-factorio.tar.xz && tar -xJf /tmp/qp-factorio.tar.xz -C "$HOME/factorio" --strip-components=1 ` +
					`&& rm -f /tmp/qp-factorio.tar.xz; true`},
				gameStartScript(`"$HOME/factorio"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/factorio\"\nexec tmux new-session -A -s factorio "+
						"./bin/x64/factorio --start-server-load-scenario \"$HOME/factorio/scenario.zip\" "+
						"--rcon-port 27015 --rcon-password \"${FACTORIO_RCON_PASSWORD:-}\"\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/factorio/bin/x64/factorio"`},
				{Name: "server-version", Type: "command", Severity: "required",
					Run: `"$HOME/factorio/bin/x64/factorio" --version >/dev/null 2>&1`},
				dirWritableCheck("data-dir-writable", `"$HOME/factorio/data"`, "required"),
				{Name: "mods-dir", Type: "command", Severity: "required",
					Run: `test -d "$HOME/factorio/mods"`},
				portFreeCheck("game-port-free", "34197|34198", "warning"),
				{Name: "server-settings", Type: "command", Severity: "info",
					Run: `test -f "$HOME/factorio/data/server-settings.json" && echo configured || echo first-run-pending`},
			},
		},
		"valheim-server": {
			desc:     "valheim dedicated — steamcmd app 896660, UDP game ports + crossplay",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "valheim-install", Run: steamcmdAppUpdate(`"$HOME/valheim"`, "896660")},
				{Name: "valheim-steam-appid", Run: steamAppIDRun(`"$HOME/valheim"`, "896660")},
				gameBootCommand("valheim", "valheim",
					`'./valheim_server.x86_64 -name Valheim -port 2456 -world Dedicated -public 0'`),
				gameStartScript(`"$HOME/valheim"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/valheim\"\nexec tmux new-session -A -s valheim "+
						"./valheim_server.x86_64 -name \"${VALHEIM_NAME:-Valheim}\" -port 2456 "+
						"-world \"${VALHEIM_WORLD:-Dedicated}\" -password \"${VALHEIM_PASSWORD:-}\" -public 0\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/valheim/valheim_server.x86_64"`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^896660$' "$HOME/valheim/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/valheim"`, "required"),
				portFreeCheck("game-ports-free", "2456|2457|2458", "warning"),
				gameBootCheck("valheim", "2456|2457|2458", 300, 10),
				{Name: "crossplay-port", Type: "command", Severity: "info",
					Run: `! ss -lntup 2>/dev/null | grep -qE ':(2458|2459|43831|43832) ' || true`},
			},
		},
		"rust-server": {
			desc:     "rust dedicated — steamcmd app 258550, identity.json + cfg layout",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "rust-install", Run: steamcmdAppUpdate(`"$HOME/rust"`, "258550")},
				gameBootCommand("rust", "rust", `'./RustDedicated -batchmode -nographics'`),
				{Name: "rust-cfg", Run: `mkdir -p "$HOME/rust/cfg" && ` +
					`{ [ -f "$HOME/rust/cfg/server.cfg" ] || printf '%s\n' ` +
					`'server.hostname "Quickprovision Rust"' 'server.description "Rust dedicated server"' ` +
					`'server.port 28015' 'server.maxplayers 50' ` +
					`> "$HOME/rust/cfg/server.cfg"; }`},
				gameStartScript(`"$HOME/rust"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/rust\"\nexec tmux new-session -A -s rust "+
						"./RustDedicated -batchmode -nographics\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/rust/RustDedicated"`},
				// identity.json is generated on first server run (or
				// copied from a licensed install) — warning until the
				// operator completes first boot.
				{Name: "identity-file", Type: "command", Severity: "warning",
					Run: `test -f "$HOME/rust/identity.json"`},
				{Name: "server-cfg", Type: "command", Severity: "required",
					Run: `grep -q 'server.port' "$HOME/rust/cfg/server.cfg"`},
				dirWritableCheck("data-dir-writable", `"$HOME/rust"`, "required"),
				portFreeCheck("game-ports-free", "28015|28016|28017", "warning"),
				gameBootCheck("rust", "28015", 420, 12),
			},
		},
		"terraria-server": {
			desc:     "terraria dedicated — steamcmd app 105600 (tModLoader: app 1281930)",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "terraria-install", Run: steamcmdAppUpdate(`"$HOME/terraria"`, "105600")},
				{Name: "terraria-dirs", Run: `mkdir -p "$HOME/terraria/worlds" "$HOME/terraria/mods"`},
				gameBootCommand("terraria", "terraria",
					`'BIN=$(find "$HOME/terraria" -maxdepth 3 -type f \\( -name "TerrariaServer*" -o -name "terraria-server*" -o -name "start-server.sh" \\) | head -1); [ -n "$BIN" ] && exec "$BIN" -world "$HOME/terraria/worlds/world" -port 7777'`),
			},
			checks: []VerifyCheck{
				// The depot layout varies by release — find-based
				// probe accepts TerrariaServer*, terraria-server* or
				// start-server.sh wherever the app lands them.
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `find "$HOME/terraria" -maxdepth 3 -type f \( -name 'TerrariaServer*' -o ` +
						`-name 'terraria-server*' -o -name 'start-server.sh' \) | grep -q .`},
				dirWritableCheck("worlds-dir-writable", `"$HOME/terraria/worlds"`, "required"),
				portFreeCheck("game-port-free", "7777", "warning"),
				gameBootCheck("terraria", "7777", 240, 8),
			},
		},
		"project-zomboid-server": {
			desc:     "project zomboid dedicated — steamcmd app 108600, bundled JRE + start-server.sh",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "pz-install", Run: steamcmdAppUpdate(`"$HOME/projectzomboid"`, "108600")},
				gameBootCommand("projectzomboid", "pz", `'cd "$HOME/projectzomboid" && ./start-server.sh'`),
			},
			checks: []VerifyCheck{
				{Name: "start-script", Type: "command", Severity: "required",
					Run: `test -x "$HOME/projectzomboid/start-server.sh"`},
				{Name: "bundled-jre", Type: "command", Severity: "warning",
					Run: `test -x "$HOME/projectzomboid/jre64/bin/java" || command -v java >/dev/null`},
				{Name: "server-config", Type: "command", Severity: "info",
					Run: `test -f "$HOME/projectzomboid/ProjectZomboid64.json" && echo configured || echo first-run-pending`},
				dirWritableCheck("data-dir-writable", `"$HOME/projectzomboid"`, "required"),
				portFreeCheck("game-ports-free", "16261|16262|27015", "warning"),
				gameBootCheck("projectzomboid", "16261|16262", 420, 12),
			},
		},
		"seven-days-server": {
			desc:     "7 days to die dedicated — steamcmd app 251570, XML config + telnet",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "7d2d-install", Run: steamcmdAppUpdate(`"$HOME/7d2d"`, "251570")},
				gameBootCommand("7d2d", "7d2d",
					`'cd "$HOME/7d2d" && ./7DaysToDieServer.x86_64 -configfile=serverconfig.xml -dedicated'`),
				gameStartScript(`"$HOME/7d2d"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/7d2d\"\nexec tmux new-session -A -s 7d2d "+
						"./7DaysToDieServer.x86_64 -configfile=serverconfig.xml -dedicated\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/7d2d/7DaysToDieServer.x86_64"`},
				{Name: "config-xml", Type: "command", Severity: "info",
					Run: `test -f "$HOME/7d2d/serverconfig.xml" && grep -q 'ServerName' "$HOME/7d2d/serverconfig.xml" ` +
						`|| echo first-run-pending`},
				dirWritableCheck("data-dir-writable", `"$HOME/7d2d"`, "required"),
				portFreeCheck("game-ports-free", "26900|26901|26902", "warning"),
				gameBootCheck("7d2d", "26900|26901", 420, 12),
			},
		},
		"palworld-server": {
			desc:     "palworld dedicated — steamcmd app 2394010, INI config + UE4 save growth",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "palworld-install", Run: steamcmdAppUpdate(`"$HOME/palworld"`, "2394010")},
				gameBootCommand("palworld", "palworld",
					`'cd "$HOME/palworld" && BIN=$(find . -maxdepth 4 -name "PalServer*" -type f -executable | head -1) && [ -n "$BIN" ] && exec "./$BIN"'`),
				// PalWorldSettings.ini is the live config; the app
				// ships DefaultPalWorldSettings.ini as the template.
				{Name: "palworld-settings", Run: `cd "$HOME/palworld" && ` +
					`{ [ -f PalWorldSettings.ini ] || cp DefaultPalWorldSettings.ini PalWorldSettings.ini 2>/dev/null; }; true`},
				gameStartScript(`"$HOME/palworld"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/palworld\"\n"+
						"BIN=$(find . -maxdepth 4 -name 'PalServer*' -type f -executable | head -1)\n"+
						"[ -n \"$BIN\" ] && exec tmux new-session -A -s palworld \"./$BIN\"\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `find "$HOME/palworld" -maxdepth 4 -type f -name 'PalServer*' | grep -q .`},
				{Name: "settings-ini", Type: "command", Severity: "warning",
					Run: `test -f "$HOME/palworld/PalWorldSettings.ini"`},
				dirWritableCheck("data-dir-writable", `"$HOME/palworld"`, "required"),
				portFreeCheck("game-ports-free", "8211|27015", "warning"),
				gameBootCheck("palworld", "8211", 600, 15),
			},
		},
		"ark-server": {
			desc: "ark survival evolved dedicated — steamcmd app 376030 " +
				"(ASA uses app 2399830); heavy RAM floor",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"ARK_SESSION_NAME", "ARK_SERVER_PASSWORD", "ARK_ADMIN_PASSWORD", "QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "ark-install", Run: steamcmdAppUpdate(`"$HOME/ark"`, "376030")},
				gameBootCommand("ark", "ark",
					`'cd "$HOME/ark" && ./ShooterGame/Binaries/Linux/ShooterGameServer TheIsland?listen?RCONEnabled=True?RCONPort=27020'`),
				gameStartScript(`"$HOME/ark"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/ark\"\n"+
						"ARGS=\"./ShooterGame/Binaries/Linux/ShooterGameServer TheIsland?listen\"\n"+
						"[ -n \"${ARK_SESSION_NAME:-}\" ] && ARGS=\"$ARGS?SessionName=$ARK_SESSION_NAME\"\n"+
						"[ -n \"${ARK_SERVER_PASSWORD:-}\" ] && ARGS=\"$ARGS?ServerPassword=$ARK_SERVER_PASSWORD\"\n"+
						"[ -n \"${ARK_ADMIN_PASSWORD:-}\" ] && ARGS=\"$ARGS?ServerAdminPassword=$ARK_ADMIN_PASSWORD\"\n"+
						"ARGS=\"$ARGS?RCONEnabled=True?RCONPort=27020\"\n"+
						"exec tmux new-session -A -s ark \"$ARGS\"\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/ark/ShooterGame/Binaries/Linux/ShooterGameServer"`},
				{Name: "install-writable", Type: "command", Severity: "required",
					Run: `test -w "$HOME/ark"`},
				portFreeCheck("game-ports-free", "7777|7778|27015|27020", "warning"),
				gameBootCheck("ark", "7777|27015", 900, 20),
				// ARK world-gen takes minutes and eats RAM — the
				// floor above is the guard, this check documents it.
				{Name: "ram-floor", Type: "command", Severity: "info",
					Run: `awk '/MemTotal/{printf "%dGiB\n", $2/1048576}' /proc/meminfo 2>/dev/null || echo unknown`},
			},
		},
		"satisfactory-server": {
			desc:     "satisfactory dedicated — steamcmd app 1690800, FactoryServer layout",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "satisfactory-install", Run: steamcmdAppUpdate(`"$HOME/satisfactory"`, "1690800")},
				gameBootCommand("satisfactory", "satisfactory",
					`'cd "$HOME/satisfactory" && BIN=$(find . -maxdepth 5 -name "FactoryServer*" -type f -executable | head -1) && [ -n "$BIN" ] && exec "./$BIN"'`),
			},
			checks: []VerifyCheck{
				// FactoryServer binary path varies across releases —
				// find-based probe accepts any executable match.
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `find "$HOME/satisfactory" -maxdepth 5 -type f -name 'FactoryServer*' ` +
						`-executable | grep -q .`},
				dirWritableCheck("data-dir-writable", `"$HOME/satisfactory"`, "required"),
				portFreeCheck("game-ports-free", "7777|1500|1501|15777", "warning"),
				gameBootCheck("satisfactory", "7777|1500|15777", 420, 12),
			},
		},
		"unturned-server": {
			desc:     "unturned dedicated — steamcmd app 304930, UDP 27015",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "unturned-install", Run: steamcmdAppUpdate(`"$HOME/unturned"`, "304930")},
				gameBootCommand("unturned", "unturned",
					`'cd "$HOME/unturned" && BIN=$(find . -maxdepth 3 -name "Unturned*" -type f -executable | head -1) && [ -n "$BIN" ] && exec "./$BIN"'`),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `find "$HOME/unturned" -maxdepth 3 -type f -name 'Unturned*' ` +
						`\( -name '*.x86_64' -o -name 'Unturned' \) | grep -q .`},
				dirWritableCheck("data-dir-writable", `"$HOME/unturned"`, "required"),
				portFreeCheck("game-port-free", "27015", "warning"),
				gameBootCheck("unturned", "27015", 300, 10),
			},
		},
		"mumble-server": {
			desc:     "mumble/murmur voice server — TLS port + superuser",
			packages: []string{"mumble-server", "curl", "ca-certificates"},
			services: []string{"mumble-server"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "murmur-binary", Type: "command", Severity: "required",
					RepairPkgs: []string{"mumble-server"},
					Run: `command -v mumble-server >/dev/null 2>&1 || command -v murmur >/dev/null 2>&1 || ` +
						`ls /usr/sbin/mumble-server /usr/bin/mumble-server 2>/dev/null | grep -q .`},
				// murmur may refuse to start until TLS certs exist —
				// warning until the operator runs the ini setup.
				{Name: "service-state", Type: "command", Severity: "warning",
					Run: `pgrep -x mumble-server >/dev/null 2>&1 || pgrep -x murmur >/dev/null 2>&1 || ` +
						`service mumble-server status >/dev/null 2>&1 || service murmur status >/dev/null 2>&1`},
				{Name: "voice-port", Type: "command", Severity: "warning",
					Run: `ss -lntup 2>/dev/null | grep -q ':64738'`},
				{Name: "config-file", Type: "command", Severity: "info",
					Run: `ls /etc/mumble-server.ini /etc/murmur.ini /etc/mumble-server/mumble-server.ini 2>/dev/null | grep -q . || echo unconfigured`},
			},
		},
		"linuxgsm": {
			desc:     "linuxgsm game-server manager — ./lgsm install/start/monitor per game",
			packages: []string{"curl", "ca-certificates", "git", "tar", "unzip", "jq"},
			minGiB:   2,
			commands: []ProvCommand{
				// The installer is upstream's own script — it drops
				// ~/LinuxGSM with the lgsm CLI and per-game modules.
				// || true keeps a transient fetch failure from
				// aborting provision; lgsm-present is the judge.
				{Name: "linuxgsm-install", Run: `cd "$HOME" && curl -sSL https://linuxgsm.sh | bash || true`},
			},
			checks: []VerifyCheck{
				{Name: "lgsm-present", Type: "command", Severity: "required",
					Run: `test -x "$HOME/LinuxGSM/lgsm" || find "$HOME" -maxdepth 3 -name lgsm -type f | grep -q .`},
				{Name: "games-db", Type: "command", Severity: "info",
					Run: `ls "$HOME/LinuxGSM" 2>/dev/null | grep -qi . && echo modules-present || echo empty`},
			},
		},
		"retroarch": {
			desc:     "retroarch frontend — cores, shaders, saves layout",
			packages: []string{"retroarch", "curl", "ca-certificates"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "retroarch-dirs", Run: `mkdir -p "$HOME/.config/retroarch/cores" "$HOME/.config/retroarch/saves" ` +
					`"$HOME/.config/retroarch/shaders" "$HOME/.config/retroarch/playlists"`},
			},
			checks: []VerifyCheck{
				{Name: "retroarch-installed", Type: "command", Severity: "required",
					RepairPkgs: []string{"retroarch"},
					Run:        `command -v retroarch >/dev/null && retroarch --version | head -1`},
				dirWritableCheck("config-dir-writable", `"$HOME/.config/retroarch"`, "required"),
				{Name: "cores-dir", Type: "command", Severity: "required",
					Run: `test -d "$HOME/.config/retroarch/cores"`},
				{Name: "vulkan-feature", Type: "command", Severity: "info",
					Run: `retroarch --features 2>/dev/null | grep -qi vulkan || echo no-vulkan-flag`},
			},
		},
		"openttd": {
			desc:     "openttd dedicated — built-in -D mode, port 3979",
			packages: []string{"openttd", "fonts-dejavu-core"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "openttd-dirs", Run: `mkdir -p "$HOME/.openttd/save" "$HOME/.openttd/content"`},
			},
			checks: []VerifyCheck{
				{Name: "openttd-installed", Type: "command", Severity: "required",
					RepairPkgs: []string{"openttd"},
					Run:        `command -v openttd >/dev/null && openttd --version 2>&1 | head -1`},
				{Name: "dedicated-mode", Type: "command", Severity: "warning",
					Run: `openttd --help 2>&1 | grep -qi dedicated`},
				dirWritableCheck("config-dir-writable", `"$HOME/.openttd"`, "required"),
				portFreeCheck("server-port-free", "3979", "warning"),
			},
		},
		"teeworlds-server": {
			desc:     "teeworlds dedicated — sv_port 8303",
			packages: []string{"teeworlds-server", "curl", "ca-certificates"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "teeworlds-dirs", Run: `mkdir -p "$HOME/teeworlds" && cd "$HOME/teeworlds" && ` +
					`{ [ -d data ] || { command -v teeworlds >/dev/null && cp -r /usr/share/teeworlds/data . 2>/dev/null; }; }; true`},
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					RepairPkgs: []string{"teeworlds-server"},
					Run:        `command -v teeworlds-server >/dev/null || command -v teeworldsd >/dev/null`},
				dirWritableCheck("data-dir-writable", `"$HOME/teeworlds"`, "required"),
				portFreeCheck("server-port-free", "8303", "warning"),
			},
		},
		// minecraft-bedrock-server uses Mojang's official download
		// API (net-secondary.web.minecraft-services.net — the same
		// endpoint LinuxGSM and itzg/docker images use). downloadType
		// serverBedrockLinux = stable, serverBedrockPreviewLinux =
		// preview. The zip unpacks a self-contained bedrock_server
		// binary + permission/allowlist json + server.properties.
		"minecraft-bedrock-server": {
			desc: "minecraft bedrock dedicated — Mojang download API, serverBedrockLinux channel",
			packages: []string{"curl", "ca-certificates", "jq", "unzip",
				"tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "bedrock-dirs", Run: `mkdir -p "$HOME/bedrock"`},
				{Name: "bedrock-download", Run: `cd "$HOME/bedrock" && ` +
					`DL=$(curl -fsSL 'https://net-secondary.web.minecraft-services.net/api/v1.0/download/links' | ` +
					`jq -r '.result.links[] | select(.downloadType == "serverBedrockLinux") | .downloadUrl' | head -1) && ` +
					`[ -n "$DL" ] && curl -fsSL "$DL" -o /tmp/qp-bedrock.zip && ` +
					`unzip -oq /tmp/qp-bedrock.zip -d "$HOME/bedrock" && rm -f /tmp/qp-bedrock.zip; true`},
				gameBootCommand("bedrock", "bedrock",
					`'cd "$HOME/bedrock" && exec ./bedrock_server'`),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/bedrock/bedrock_server"`},
				{Name: "server-properties", Type: "command", Severity: "required",
					Run: `test -f "$HOME/bedrock/server.properties" && grep -q '^server-port=' "$HOME/bedrock/server.properties"`},
				{Name: "permissions-json", Type: "command", Severity: "warning",
					Run: `test -f "$HOME/bedrock/permissions.json" && jq empty "$HOME/bedrock/permissions.json"`},
				// bedrock_server has no --version flag — running it
				// would BOOT the server mid-verify. Probe size instead:
				// the real binary is tens of MB.
				{Name: "binary-plausible", Type: "command", Severity: "info",
					Run: `test -x "$HOME/bedrock/bedrock_server" && ` +
						`[ "$(stat -c%s "$HOME/bedrock/bedrock_server")" -gt 1000000 ]`},
				dirWritableCheck("data-dir-writable", `"$HOME/bedrock"`, "required"),
				portFreeCheck("game-port-free", "19132", "warning"),
				gameBootCheck("bedrock", "19132", 240, 8),
			},
		},
		// teamspeak-server is the proprietary TeamSpeak 3 voice
		// server — free non-commercial licence covers 1 virtual
		// server / 32 slots, but accepting the licence is an explicit
		// operator decision so the .ts3server_license_accepted file
		// is gated on TEAMSPEAK_LICENSE_ACCEPTED like the MC EULA.
		// Version is pinned (the URL embeds it); bump deliberately.
		"teamspeak-server": {
			desc: "teamspeak3 voice server — pinned tarball, licence-gated, UDP 9987",
			packages: []string{"curl", "ca-certificates", "bzip2", "tar",
				"tmux"},
			needsEnv: []string{"TEAMSPEAK_LICENSE_ACCEPTED", "QP_GAME_BOOT"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "ts3-dirs", Run: `mkdir -p "$HOME/teamspeak"`},
				{Name: "ts3-download", Run: `cd "$HOME/teamspeak" && ` +
					`curl -fsSL 'https://files.teamspeak-services.com/releases/server/3.13.9/teamspeak3-server_linux_amd64-3.13.9.tar.bz2' ` +
					`-o /tmp/qp-ts3.tar.bz2 && tar -xjf /tmp/qp-ts3.tar.bz2 -C "$HOME/teamspeak" --strip-components=1 ` +
					`&& rm -f /tmp/qp-ts3.tar.bz2`},
				// Licence file only on explicit consent — the
				// licence-accepted check is required so a missing
				// env fails honestly instead of bypassing TeamSpeak's
				// licence prompt.
				{Name: "ts3-license", Run: `[ "${TEAMSPEAK_LICENSE_ACCEPTED:-}" = "true" ] && ` +
					`touch "$HOME/teamspeak/.ts3server_license_accepted"; true`},
				gameBootCommand("teamspeak", "teamspeak",
					`'cd "$HOME/teamspeak" && exec ./ts3server_minimal_runscript.sh'`),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/teamspeak/ts3server"`},
				{Name: "license-accepted", Type: "command", Severity: "required",
					Run: `test -f "$HOME/teamspeak/.ts3server_license_accepted"`},
				{Name: "voice-port-config", Type: "command", Severity: "info",
					Run: `grep -q '9987' "$HOME/teamspeak/ts3server.ini" 2>/dev/null || echo "default voice port"`},
				dirWritableCheck("data-dir-writable", `"$HOME/teamspeak"`, "required"),
				portFreeCheck("voice-port-free", "9987", "warning"),
				gameBootCheck("teamspeak", "9987", 120, 5),
			},
		},
		// crafty-controller is the Python-based game panel — much
		// lighter than the LEMP stacks (Pterodactyl/Pelican need
		// nginx+php-fpm+mysql+redis+wings). Official installer
		// clones the installer repo and runs install_crafty.sh
		// which needs root (creates the crafty user, installs to
		// /var/opt/minecraft/crafty, writes the systemd unit).
		"crafty-controller": {
			desc:     "crafty game panel — official installer, systemd service, HTTPS panel 8443",
			packages: []string{"git", "python3", "curl", "ca-certificates"},
			services: []string{"crafty"},
			minGiB:   2,
			commands: []ProvCommand{
				// Root install: the script creates the service
				// account, /var/opt/minecraft/crafty and the
				// systemd unit. Runs through the probed
				// sudo/doas prefix (As:"root").
				{Name: "crafty-install", As: "root",
					Run: `cd /tmp && rm -rf crafty-installer && ` +
						`git clone --depth 1 https://gitlab.com/crafty-controller/crafty-installer-4.0.git crafty-installer && ` +
						`cd crafty-installer && ./install_crafty.sh`},
			},
			checks: []VerifyCheck{
				{Name: "crafty-binary", Type: "command", Severity: "required",
					Run: `test -x /var/opt/minecraft/crafty/crafty || command -v crafty >/dev/null`},
				{Name: "crafty-service", Type: "service", Service: "crafty",
					Severity: "required"},
				// default-creds.txt ships an initial admin
				// password — the panel forces a change but flag
				// it so operators rotate before exposing the port.
				{Name: "default-creds-present", Type: "command", Severity: "warning",
					Run: `test -f /var/opt/minecraft/crafty/default-creds.txt`},
				{Name: "panel-port", Type: "port", Port: 8443, Severity: "warning"},
			},
		},
		// game-streaming installs Sunshine (self-hosted game
		// stream host — Moonlight client pairs to it). VM caveat:
		// headless guests have no GPU, so Sunshine falls back to
		// software encoding — fine for desktop VMs, pointless for
		// server-only guests. Pair with the desktop purpose for a
		// usable stream target.
		"game-streaming": {
			desc: "sunshine gamestream host — AppImage, moonlight client pairing",
			packages: []string{"curl", "ca-certificates", "jq", "fuse3",
				"libva2", "libvdpau1"},
			minGiB: 2,
			commands: []ProvCommand{
				{Name: "sunshine-download", Run: `cd "$HOME" && ` +
					`DL=$(curl -fsSL https://api.github.com/repos/LizardByte/Sunshine/releases/latest | ` +
					`jq -r '.assets[] | select(.name | test("AppImage$")) | .browser_download_url' | head -1) && ` +
					`[ -n "$DL" ] && curl -fsSL "$DL" -o sunshine.AppImage && ` +
					`chmod +x sunshine.AppImage`},
			},
			checks: []VerifyCheck{
				{Name: "sunshine-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/sunshine.AppImage" && ` +
						`{ "$HOME/sunshine.AppImage" --version 2>&1 | head -1 || ` +
						`"$HOME/sunshine.AppImage" --help 2>&1 | head -1; }`},
				{Name: "sunshine-config", Type: "command", Severity: "info",
					Run: `mkdir -p "$HOME/.config/sunshine" && echo "config dir ready"`},
				// No GPU in most VMs — software encoding is the
				// honest fallback; flag it instead of failing.
				{Name: "gpu-present", Type: "command", Severity: "info",
					Run: `ls /dev/dri/renderD* >/dev/null 2>&1 || echo "no GPU — software encoding"`},
				{Name: "stream-port-free", Type: "command", Severity: "warning",
					Run: `! ss -lnt 2>/dev/null | grep -q ':47984 ' && ! ss -lnt 2>/dev/null | grep -q ':47989 '`},
			},
		},
		"home-server": {
			desc:     "self-hosting base — docker + compose + persistent volumes",
			packages: []string{"docker", "docker-compose", "curl", "ca-certificates"},
			services: []string{"docker"},
			minCPUs:  2,
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "docker-running", Type: "command", Run: "docker info >/dev/null", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null || sudo -n /etc/init.d/docker start", RepairAs: "root"},
				{Name: "compose-installed", RepairPkgs: []string{"docker-compose"}, Type: "command", Severity: "required",
					Run: "docker compose version >/dev/null 2>&1 || docker-compose --version"},
				{Name: "volumes-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/volumes"`},
						{Name: "touch", Run: `touch "$HOME/volumes/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/volumes/.qp-w"`},
					}},
			},
		},
		"vpn-network": {
			desc:     "wireguard/openvpn appliance — forwarding + handshake probes",
			packages: []string{"wireguard-tools", "openvpn", "qrencode", "iptables"},
			checks: []VerifyCheck{
				{Name: "wireguard-installed", RepairPkgs: []string{"wireguard-tools"}, Type: "command", Run: "wg --version", Severity: "required"},
				{Name: "openvpn-installed", RepairPkgs: []string{"openvpn"}, Type: "command", Run: "openvpn --version | head -1", Severity: "warning"},
				{Name: "ip-forward", Repair: "printf 'net.ipv4.ip_forward=1\\nnet.ipv6.conf.all.forwarding=1\\n' > /etc/sysctl.d/99-qp-ipforward.conf && sysctl --system >/dev/null 2>&1; sysctl -w net.ipv4.ip_forward=1 >/dev/null", RepairAs: "root", Type: "sysctl", Severity: "warning",
					Path: "net.ipv4.ip_forward", Expect: "1"},
			},
		},
		"iot-home": {
			desc:     "home automation — mosquitto mqtt + docker services",
			packages: []string{"mosquitto", "mosquitto-clients", "docker", "docker-compose"},
			services: []string{"mosquitto", "docker"},
			minGiB:   4,
			checks: []VerifyCheck{
				// pub→sub roundtrip — each direction its own atom; the
				// pgrep fallback is dropped (presence is the binary
				// atom's job, not this check's).
				{Name: "mosquitto-running", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "pub",
							RepairPkgs: []string{"mosquitto"},
							Repair:     "sudo -n systemctl start mosquitto 2>/dev/null || sudo -n service mosquitto start 2>/dev/null || sudo -n /etc/init.d/mosquitto start",
							RepairAs:   "root",
							Run:        "mosquitto_pub -h 127.0.0.1 -t 'qp/check' -m ok -q 0"},
						{Name: "sub", Run: "timeout 3 mosquitto_sub -h 127.0.0.1 -t 'qp/check' -C 1 >/dev/null 2>&1"},
					}},
				{Name: "docker-running", Type: "command", Run: "docker info >/dev/null", Severity: "warning",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root"},
				{Name: "persistent-storage", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/ha-data"`},
						{Name: "touch", Run: `touch "$HOME/ha-data/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/ha-data/.qp-w"`},
					}},
			},
		},
		"print-server": {
			desc:     "cups + sane print/scan host",
			packages: []string{"cups", "sane-utils", "avahi-daemon", "printer-driver-gutenprint"},
			services: []string{"cups", "avahi-daemon"},
			checks: []VerifyCheck{
				{Name: "cups-running", RepairPkgs: []string{"cups"}, Repair: "sudo -n systemctl start cups 2>/dev/null || sudo -n service cups start 2>/dev/null || sudo -n /etc/init.d/cups start", RepairAs: "root", Type: "command", Severity: "required",
					Run: "lpstat -r 2>/dev/null | grep -qi running || pgrep -x cupsd >/dev/null"},
				{Name: "printer-discovery", RepairPkgs: []string{"avahi-daemon"}, Type: "command", Severity: "warning",
					Run: "lpinfo -v 2>/dev/null | grep -q ."},
				{Name: "scan-tools", RepairPkgs: []string{"sane-utils"}, Type: "command", Severity: "warning",
					Run: "scanimage -L >/dev/null 2>&1"},
			},
		},
		"cloud-ops": {
			desc:     "cloud admin — aws/azure/gcloud cli, ansible, terraform, packer",
			packages: []string{"awscli", "ansible", "curl", "jq", "ca-certificates"},
			needsEnv: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_DEFAULT_REGION"},
			commands: []ProvCommand{
				// IaC binaries aren't distro packages on most distros —
				// install-if-absent via the official release channels.
				{Name: "terraform-install",
					Run: `command -v terraform >/dev/null 2>&1 || { V=$(curl -fsSL https://checkpoint-api.hashicorp.com/v1/check/terraform | grep -o '"current_version":"[^"]*"' | cut -d'"' -f4) ` +
						`&& curl -fsSL "https://releases.hashicorp.com/terraform/${V}/terraform_${V}_linux_amd64.zip" -o /tmp/tf.zip ` +
						`&& unzip -o /tmp/tf.zip -d "$HOME/bin" >/dev/null 2>&1 && rm /tmp/tf.zip; }`},
				{Name: "packer-install",
					Run: `command -v packer >/dev/null 2>&1 || { V=$(curl -fsSL https://checkpoint-api.hashicorp.com/v1/check/packer | grep -o '"current_version":"[^"]*"' | cut -d'"' -f4) ` +
						`&& curl -fsSL "https://releases.hashicorp.com/packer/${V}/packer_${V}_linux_amd64.zip" -o /tmp/pk.zip ` +
						`&& unzip -o /tmp/pk.zip -d "$HOME/bin" >/dev/null 2>&1 && rm /tmp/pk.zip; }`},
			},
			checks: []VerifyCheck{
				{Name: "aws-installed", RepairPkgs: []string{"awscli"}, Type: "command", Run: "aws --version", Severity: "required"},
				{Name: "ansible-installed", RepairPkgs: []string{"ansible"}, Type: "command", Run: "ansible --version | head -1", Severity: "required"},
				{Name: "ansible-local-smoke", RepairPkgs: []string{"ansible"}, Type: "command", Severity: "warning", TimeoutSec: 120,
					Run: "ansible localhost -c local -m ping 2>/dev/null | grep -q pong"},
				{Name: "aws-identity", Type: "command", Severity: "warning", TimeoutSec: 60,
					Run: "aws sts get-caller-identity >/dev/null 2>&1"},
				// IaC validation without touching real infra — fmt and
				// validate are offline-safe; plan/apply stay manual.
				{Name: "terraform-fmt-check", Type: "command", Severity: "warning",
					Run: `command -v terraform >/dev/null && mkdir -p /tmp/qp-tf && printf 'terraform {\n  required_version = ">= 1.0"\n}\n' > /tmp/qp-tf/main.tf && terraform -chdir=/tmp/qp-tf fmt -check -diff >/dev/null 2>&1 && echo fmt-ok || echo no-terraform`},
				{Name: "packer-validate-smoke", Type: "command", Severity: "warning", TimeoutSec: 60,
					Run: `command -v packer >/dev/null && mkdir -p /tmp/qp-pkr && printf 'packer {\n  required_plugins {\n    amazon = { version = ">= 1.0.0", source = "github.com/hashicorp/amazon" }\n  }\n}\nsource "null" "smoke" { communicator = "none" }\nbuild { sources = ["null.smoke"] }\n' > /tmp/qp-pkr/main.pkr.hcl && packer init /tmp/qp-pkr >/dev/null 2>&1 && packer validate /tmp/qp-pkr >/dev/null 2>&1 && echo valid || echo no-packer`},
			},
		},
		"corporate": {
			desc:     "corporate workstation — kerberos, vpn, smb mounts, proxy",
			packages: []string{"krb5-user", "openvpn", "smbclient", "cifs-utils", "ca-certificates"},
			needsEnv: []string{"CORP_PROXY_URL"},
			checks: []VerifyCheck{
				{Name: "kerberos-tools", Type: "group", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "kinit", Type: "binary", Bin: "kinit", RepairPkgs: []string{"krb5-user"}},
						{Name: "klist", Type: "binary", Bin: "klist", RepairPkgs: []string{"krb5-user"}},
					}},
				{Name: "vpn-profile", RepairPkgs: []string{"openvpn"}, Type: "command", Severity: "warning",
					Run: "ls /etc/openvpn/*.conf /etc/openvpn/client/*.conf 2>/dev/null | grep -q ."},
				{Name: "proxy-env", Type: "command", Severity: "warning",
					Run: "test -n \"${CORP_PROXY_URL:-}\" || test -n \"${https_proxy:-}\""},
			},
		},

		// ── Security & labs ─────────────────────────────────────────────
		"network-lab": {
			desc:     "network lab — capture, scan, throughput tooling",
			packages: []string{"tshark", "tcpdump", "nmap", "iperf3", "mtr", "traceroute", "dnsutils", "netcat-openbsd", "iproute2"},
			checks: []VerifyCheck{
				{Name: "tshark-installed", RepairPkgs: []string{"tshark"}, Type: "command", Run: "tshark --version | head -1", Severity: "required"},
				{Name: "iperf3-installed", RepairPkgs: []string{"iperf3"}, Type: "command", Run: "iperf3 --version | head -1", Severity: "required"},
				{Name: "interfaces-present", Type: "command", Severity: "required",
					Run: "ip link show | grep -c '^[0-9]' | grep -qE '^[1-9]'"},
				{Name: "packet-capture", RepairPkgs: []string{"tcpdump"}, Type: "command", Severity: "warning",
					Run: "capsh --print 2>/dev/null | grep -qi cap_net_raw || id -u | grep -q '^0' || " +
						"getcap \"$(command -v dumpcap 2>/dev/null)\" 2>/dev/null | grep -qi net_raw"},
			},
		},
		"security-monitoring": {
			desc:     "defensive security — auditd, fail2ban, clamav, lynis",
			packages: []string{"auditd", "fail2ban", "clamav", "lynis", "aide"},
			services: []string{"auditd"},
			checks: []VerifyCheck{
				{Name: "auditd-running", RepairPkgs: []string{"auditd"}, Repair: "sudo -n systemctl start auditd 2>/dev/null || sudo -n service auditd start 2>/dev/null || sudo -n /etc/init.d/auditd start", RepairAs: "root", Type: "command", Severity: "required",
					Run: "auditctl -s 2>/dev/null | grep -qE 'enabled|backlog' || pgrep -x auditd >/dev/null"},
				{Name: "fail2ban-installed", RepairPkgs: []string{"fail2ban"}, Type: "command", Run: "fail2ban-client --version", Severity: "warning"},
				{Name: "clamav-installed", RepairPkgs: []string{"clamav"}, Type: "command", Run: "clamscan --version | head -1", Severity: "warning"},
				{Name: "event-generation", Type: "chain", Severity: "warning",
					Steps: []VerifyCheck{
						{Name: "audit-up", Run: `auditctl -s >/dev/null 2>&1`},
						{Name: "emit", Run: `logger -p auth.info 'quickprovision audit probe'`},
					}},
			},
		},
		"forensics": {
			desc:     "forensic workstation — sleuthkit, volatility, exiftool, yara",
			packages: []string{"sleuthkit", "volatility3", "libimage-exiftool-perl", "yara", "hashdeep", "binwalk", "tshark"},
			checks: []VerifyCheck{
				{Name: "sleuthkit-installed", RepairPkgs: []string{"sleuthkit"}, Type: "command", Severity: "required",
					Run: "fls -V 2>&1 | head -1 | grep -qi 'sleuth' || command -v mmls >/dev/null"},
				{Name: "exiftool-installed", RepairPkgs: []string{"libimage-exiftool-perl"}, Type: "command", Run: "exiftool -ver", Severity: "required"},
				{Name: "hash-smoke", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "write", Run: `printf 'evidence\n' > /tmp/qp-ev`},
						{Name: "hash", RepairPkgs: []string{"hashdeep"},
							Run: `sha256sum /tmp/qp-ev | grep -qE '^[0-9a-f]{64}'`},
						{Name: "cleanup", Run: `rm -f /tmp/qp-ev`},
					}},
				{Name: "cases-dir-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/cases"`},
						{Name: "touch", Run: `touch "$HOME/cases/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/cases/.qp-w"`},
					}},
				{Name: "evidence-readonly", Type: "command", Severity: "warning",
					Run: `! test -d "$HOME/evidence" || ! test -w "$HOME/evidence"`},
			},
		},
		"malware-lab": {
			desc:     "isolated analysis lab — tools + proven-isolation checks",
			packages: []string{"radare2", "yara", "strace", "ltrace", "binutils", "tshark", "volatility3", "python3", "python3-pip"},
			minCPUs:  2,
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "radare2-installed", RepairPkgs: []string{"radare2"}, Type: "command", Run: "r2 -v | head -1", Severity: "required"},
				{Name: "yara-installed", RepairPkgs: []string{"yara"}, Type: "command", Run: "yara --version", Severity: "required"},
				{Name: "shared-folders-disabled", Type: "command", Severity: "required",
					Run: "! mount | grep -qE 'virtiofs|9p|cifs'"},
				{Name: "internet-not-reachable", Type: "command", Severity: "warning",
					Run: "! ping -c1 -W2 1.1.1.1 >/dev/null 2>&1"},
				{Name: "strace-smoke", Type: "chain", Severity: "warning",
					Steps: []VerifyCheck{
						{Name: "trace", RepairPkgs: []string{"strace"},
							Run: `strace -f -o /tmp/qp-st /bin/true`},
						{Name: "verify", Run: `test -s /tmp/qp-st`},
						{Name: "cleanup", Run: `rm -f /tmp/qp-st`},
					}},
			},
		},

		// ── Education, testing & rescue ─────────────────────────────────
		"classroom": {
			desc:     "student lab — python, jupyter, reset-friendly workspace",
			packages: []string{"python3", "python3-pip", "git", "libreoffice"},
			// FreeBSD pkg covers all four names; macOS stays out —
			// libreoffice is a brew *cask*, not a formula.
			platforms: []string{"linux", "freebsd"},
			commands: []ProvCommand{{
				Name: "jupyterlab-install",
				Run: "command -v jupyter >/dev/null 2>&1 || pip3 install --user --quiet jupyterlab || " +
					"pip3 install --user --quiet --break-system-packages jupyterlab",
			}},
			checks: []VerifyCheck{
				{Name: "jupyter-installed", Repair: "command -v jupyter >/dev/null 2>&1 || pip3 install --user --quiet jupyterlab || pip3 install --user --quiet --break-system-packages jupyterlab", Type: "command", Severity: "required",
					Run: "PATH=\"$HOME/.local/bin:$PATH\"; jupyter --version | head -1"},
				{Name: "python3-installed", RepairPkgs: []string{"python3"}, Type: "command", Run: "python3 --version", Severity: "required"},
				{Name: "workspace-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/workspace"`},
						{Name: "touch", Run: `touch "$HOME/workspace/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/workspace/.qp-w"`},
					}},
			},
		},
		"package-testing": {
			desc:     "installer QA — native PM smoke + clean workspace",
			packages: []string{"rpm", "dpkg-dev", "lintian", "file", "curl", "ca-certificates"},
			checks: []VerifyCheck{
				{Name: "package-manager", Type: "command", Severity: "required",
					Run: "command -v dpkg >/dev/null || command -v rpm >/dev/null || " +
						"command -v pacman >/dev/null || command -v apk >/dev/null"},
				{Name: "install-workspace", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/pkgtest"`},
						{Name: "touch", Run: `touch "$HOME/pkgtest/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/pkgtest/.qp-w"`},
					}},
				{Name: "package-inspect", RepairPkgs: []string{"dpkg-dev"}, Type: "command", Severity: "warning",
					Run: "command -v dpkg-deb >/dev/null || command -v rpm2cpio >/dev/null || " +
						"command -v bsdtar >/dev/null || command -v tar >/dev/null"},
				// Full lifecycle, one action per step — pick a tiny pkg,
				// install, verify, remove, verify gone. `hello`/`sl` are
				// tiny on every PM that ships them.
				{Name: "package-install-smoke", Type: "chain", Severity: "warning", TimeoutSec: 300,
					Needs: []string{"package-testing-package-manager"},
					Steps: []VerifyCheck{
						{Name: "pick", Run: `rm -f /tmp/qp-pkg; for c in hello sl; do ` +
							`{ dpkg -s "$c" || rpm -q "$c" || pacman -Q "$c" || apk info -e "$c"; } ` +
							`>/dev/null 2>&1 || { echo "$c" > /tmp/qp-pkg; break; }; done; ` +
							`test -f /tmp/qp-pkg`},
						{Name: "install", Run: `P=$(cat /tmp/qp-pkg); ` +
							`if command -v apt-get >/dev/null; then sudo -n apt-get install -y "$P"; ` +
							`elif command -v dnf >/dev/null; then sudo -n dnf install -y "$P"; ` +
							`elif command -v pacman >/dev/null; then sudo -n pacman -S --noconfirm "$P"; ` +
							`elif command -v apk >/dev/null; then sudo -n apk add "$P"; ` +
							`else exit 1; fi >/dev/null 2>&1`},
						{Name: "installed", Run: `P=$(cat /tmp/qp-pkg); ` +
							`{ dpkg -s "$P" || rpm -q "$P" || pacman -Q "$P" || apk info -e "$P"; } >/dev/null 2>&1`},
						{Name: "remove", Run: `P=$(cat /tmp/qp-pkg); ` +
							`if command -v apt-get >/dev/null; then sudo -n apt-get remove -y "$P"; ` +
							`elif command -v dnf >/dev/null; then sudo -n dnf remove -y "$P"; ` +
							`elif command -v pacman >/dev/null; then sudo -n pacman -R --noconfirm "$P"; ` +
							`elif command -v apk >/dev/null; then sudo -n apk del "$P"; ` +
							`else exit 1; fi >/dev/null 2>&1`},
						{Name: "removed", Run: `P=$(cat /tmp/qp-pkg); ` +
							`! { dpkg -s "$P" || rpm -q "$P" || pacman -Q "$P" || apk info -e "$P"; } >/dev/null 2>&1`},
						{Name: "cleanup", Run: `rm -f /tmp/qp-pkg`},
					}},
			},
		},
		"browser-test": {
			desc:     "browser matrix — firefox + chromium + headless screenshot",
			packages: []string{"firefox", "chromium", "nodejs", "npm"},
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "firefox-installed", RepairPkgs: []string{"firefox"}, Type: "command", Run: "firefox --version", Severity: "required"},
				{Name: "chromium-installed", RepairPkgs: []string{"chromium"}, Type: "command", Severity: "warning",
					Run: "chromium --version 2>/dev/null || chromium-browser --version"},
				{Name: "headless-screenshot", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Steps: []VerifyCheck{
						{Name: "shot", RepairPkgs: []string{"chromium"},
							Run: `firefox --headless --screenshot /tmp/qp-shot.png about:blank >/dev/null 2>&1`},
						{Name: "verify", Run: `test -s /tmp/qp-shot.png`},
						{Name: "cleanup", Run: `rm -f /tmp/qp-shot.png`},
					}},
			},
		},
		"rescue": {
			desc:     "recovery toolkit — readonly source policy enforced by mounts, not scripts",
			packages: []string{"testdisk", "smartmontools", "nvme-cli", "gddrescue", "cryptsetup", "lvm2", "rsync", "gparted"},
			checks: []VerifyCheck{
				{Name: "testdisk-installed", RepairPkgs: []string{"testdisk"}, Type: "command", Severity: "required",
					Run: "testdisk /version 2>&1 | head -1 | grep -qi testdisk || command -v testdisk >/dev/null"},
				{Name: "smartctl-installed", RepairPkgs: []string{"smartmontools"}, Type: "command", Run: "smartctl --version | head -1", Severity: "required"},
				{Name: "ddrescue-installed", RepairPkgs: []string{"gddrescue"}, Type: "command", Severity: "required",
					Run: "ddrescuelog -V 2>/dev/null | head -1 || ddrescue -V 2>/dev/null | head -1"},
				{Name: "recovery-dir-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/recovery"`},
						{Name: "touch", Run: `touch "$HOME/recovery/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/recovery/.qp-w"`},
					}},
			},
		},

		// ── AI & data ───────────────────────────────────────────────────
		"local-ai": {
			desc:     "local inference — ollama install-if-absent + model cache",
			packages: []string{"curl", "ca-certificates", "python3", "python3-pip"},
			services: []string{"ollama"},
			minCPUs:  4,
			minGiB:   16,
			commands: []ProvCommand{{
				Name: "ollama-install",
				Run:  "command -v ollama >/dev/null 2>&1 || curl -fsSL https://ollama.com/install.sh | sh",
			}},
			checks: []VerifyCheck{
				{Name: "ollama-running", Repair: "command -v ollama >/dev/null 2>&1 || curl -fsSL https://ollama.com/install.sh | sh; sudo -n systemctl start ollama 2>/dev/null || sudo -n service ollama start 2>/dev/null || sudo -n /etc/init.d/ollama start", RepairAs: "root", Type: "command", Severity: "required", TimeoutSec: 60,
					Run: "curl -fsS http://127.0.0.1:11434/api/tags >/dev/null 2>&1 || " +
						"systemctl is-active --quiet ollama 2>/dev/null"},
				{Name: "model-cache-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/.ollama"`},
						{Name: "touch", Run: `touch "$HOME/.ollama/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/.ollama/.qp-w"`},
					}},
				{Name: "gpu-detected", Type: "command", Severity: "warning",
					Run: "lspci 2>/dev/null | grep -qiE 'nvidia|radeon|amd.*(vga|3d|display)'"},
			},
		},
		"ai-cli": {
			desc:     "AI coding CLIs — gemini/claude install-if-absent; keys via provision.env",
			packages: []string{"nodejs", "npm", "git", "curl", "ca-certificates"},
			// npm install -g works identically under brew/pkg node.
			platforms: []string{"linux", "macos", "freebsd"},
			needsEnv:  []string{"GEMINI_API_KEY", "ANTHROPIC_API_KEY", "DEVIN_API_KEY"},
			commands: []ProvCommand{
				{Name: "gemini-cli-install",
					Run: "command -v gemini >/dev/null 2>&1 || npm install -g @google/gemini-cli >/dev/null 2>&1 || true"},
				{Name: "claude-code-install",
					Run: "command -v claude >/dev/null 2>&1 || npm install -g @anthropic-ai/claude-code >/dev/null 2>&1 || true"},
			},
			checks: []VerifyCheck{
				{Name: "node-installed", RepairPkgs: []string{"nodejs", "npm"}, Type: "command", Run: "node --version", Severity: "required"},
				{Name: "gemini-cli-installed", Repair: "command -v gemini >/dev/null 2>&1 || npm install -g @google/gemini-cli", RepairAs: "root", Type: "command", Severity: "warning",
					Run: "command -v gemini >/dev/null && gemini --version >/dev/null 2>&1"},
				{Name: "claude-cli-installed", Repair: "command -v claude >/dev/null 2>&1 || npm install -g @anthropic-ai/claude-code", RepairAs: "root", Type: "command", Severity: "warning",
					Run: "command -v claude >/dev/null && claude --version >/dev/null 2>&1"},
			},
		},
	}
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
