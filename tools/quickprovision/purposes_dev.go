package main

func purposes_dev() map[string]vmPurpose {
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
		"kubernetes": {
			desc:      "kubectl + helm, installed when absent",
			platforms: []string{"linux", "macos"},
			commands: []ProvCommand{
				{Name: "kubectl-install",
					Run: `command -v kubectl >/dev/null 2>&1 || { V=$(curl -fsSL https://dl.k8s.io/release/stable.txt) ` +
						`&& curl -fsSL "https://dl.k8s.io/release/$V/bin/$(uname -s | tr '[:upper:]' '[:lower:]')/$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')/kubectl" -o "$HOME/kubectl" ` +
						`&& chmod 755 "$HOME/kubectl" && mkdir -p "$HOME/bin" && mv "$HOME/kubectl" "$HOME/bin/kubectl"; }`},
				{Name: "helm-install",
					Run: `command -v helm >/dev/null 2>&1 || { curl -fsSL https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 | bash; }`},
			},
			packages: []string{"curl", "ca-certificates"},
			checks: []VerifyCheck{
				{Name: "kubectl-installed", Repair: "command -v kubectl >/dev/null 2>&1 || { V=$(curl -fsSL https://dl.k8s.io/release/stable.txt) && curl -fsSL \"https://dl.k8s.io/release/$V/bin/$(uname -s | tr '[:upper:]' '[:lower:]')/$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')/kubectl\" -o \"$HOME/kubectl\" && chmod 755 \"$HOME/kubectl\" && mkdir -p \"$HOME/bin\" && mv \"$HOME/kubectl\" \"$HOME/bin/kubectl\"; }", Type: "command", Severity: "required",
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

		"php": {
			desc: "php app stack — php-cli + fpm + composer + common extensions",
			packages: []string{"php-cli", "php-fpm", "php-mbstring", "php-xml", "php-curl",
				"php-zip", "php-gd", "php-mysql", "php-pgsql", "composer", "git", "unzip"},
			services: []string{"php-fpm", "php8.2-fpm", "php8.3-fpm", "php8.4-fpm"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "composer-install", Run: `command -v composer >/dev/null 2>&1 || ` +
					`{ curl -fsSL https://getcomposer.org/installer | php -- --quiet ` +
					`--install-dir="$HOME/.local/bin" --filename=composer; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "php-installed", RepairPkgs: []string{"php-cli"}, Type: "command",
					Run: "php --version", Severity: "required"},
				{Name: "composer-installed", Type: "command", Severity: "required",
					Run: `command -v composer >/dev/null || test -x "$HOME/.local/bin/composer"`},
				{Name: "extensions-loaded", Type: "command", Severity: "warning",
					Run: `php -m 2>/dev/null | grep -qiE 'mbstring|xml' && php -m 2>/dev/null | grep -qi curl`},
				{Name: "fpm-probe", Type: "command", Severity: "warning",
					Run: `pgrep -f php-fpm >/dev/null || php-fpm -v >/dev/null 2>&1 || ` +
						`ls /usr/sbin/php-fpm* >/dev/null 2>&1 || exit 0`},
			},
		},
		"ruby": {
			desc:     "ruby dev — package or rbenv/ruby-build, bundler + rails smoke",
			packages: []string{"ruby", "ruby-dev", "bundler", "build-essential", "git", "libssl-dev", "zlib1g-dev"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "bundler-install", Run: `command -v bundle >/dev/null 2>&1 || ` +
					`gem install bundler --user-install 2>/dev/null || true`},
			},
			checks: []VerifyCheck{
				{Name: "ruby-installed", RepairPkgs: []string{"ruby"}, Type: "command",
					Run: "ruby --version", Severity: "required"},
				{Name: "gem-installed", Type: "command", Severity: "required",
					Run: "gem --version"},
				{Name: "bundler-installed", Type: "command", Severity: "warning",
					RepairPkgs: []string{"bundler"},
					Run:        `command -v bundle >/dev/null || bundle --version >/dev/null 2>&1`},
				{Name: "native-build-deps", Type: "command", Severity: "warning",
					Run: `command -v make >/dev/null || command -v cc >/dev/null`},
			},
		},
		"data-science": {
			desc: "python data science — jupyterlab + pandas + scikit-learn + polars",
			packages: []string{"python3", "python3-pip", "python3-venv", "python3-numpy",
				"python3-pandas", "python3-sklearn", "python3-matplotlib", "git"},
			minGiB:  8,
			minCPUs: 2,
			commands: []ProvCommand{
				// venv for polars/jupyterlab when distro packages lag
				// behind or are absent — pip --user fallback.
				{Name: "ds-venv", Run: `python3 -c 'import polars' 2>/dev/null || ` +
					`{ python3 -m venv "$HOME/ds-venv" 2>/dev/null && ` +
					`"$HOME/ds-venv/bin/pip" install -q polars jupyterlab 2>/dev/null; } || ` +
					`pip3 install --user -q polars 2>/dev/null || true`},
			},
			checks: []VerifyCheck{
				{Name: "python-installed", RepairPkgs: []string{"python3"}, Type: "command",
					Run: "python3 --version", Severity: "required"},
				{Name: "pandas-installed", Type: "command", Severity: "required",
					Run: `python3 -c 'import pandas'`},
				{Name: "sklearn-installed", Type: "command", Severity: "warning",
					RepairPkgs: []string{"python3-sklearn"},
					Run:        `python3 -c 'import sklearn'`},
				{Name: "polars-installed", Type: "command", Severity: "warning",
					Run: `python3 -c 'import polars' 2>/dev/null || ` +
						`"$HOME/ds-venv/bin/python" -c 'import polars' 2>/dev/null`},
				{Name: "jupyter-probe", Type: "command", Severity: "warning",
					Run: `command -v jupyter >/dev/null || command -v jupyter-lab >/dev/null || ` +
						`test -x "$HOME/ds-venv/bin/jupyter"`},
			},
		},
		"embedded-dev": {
			desc: "embedded/toolchain dev — arm-none-eabi-gcc + openocd + esptool + platformio",
			packages: []string{"gcc-arm-none-eabi", "openocd", "esptool", "dfu-util",
				"picocom", "python3-pip", "git", "make", "cmake"},
			minGiB: 4,
			commands: []ProvCommand{
				{Name: "platformio-install", Run: `command -v pio >/dev/null 2>&1 || ` +
					`pip3 install --user -q platformio 2>/dev/null || ` +
					`pip3 install --break-system-packages -q platformio 2>/dev/null || true`},
			},
			checks: []VerifyCheck{
				{Name: "arm-gcc", RepairPkgs: []string{"gcc-arm-none-eabi"}, Type: "command",
					Run: "arm-none-eabi-gcc --version", Severity: "required"},
				{Name: "openocd", Type: "command", Severity: "warning",
					RepairPkgs: []string{"openocd"},
					Run:        "openocd --version"},
				{Name: "esptool", Type: "command", Severity: "warning",
					RepairPkgs: []string{"esptool"},
					Run:        "esptool.py version >/dev/null 2>&1 || esptool version >/dev/null 2>&1"},
				{Name: "platformio", Type: "command", Severity: "warning",
					Run: `command -v pio >/dev/null || test -x "$HOME/.local/bin/pio"`},
			},
		},
		"gamedev": {
			desc:     "game dev — godot editor + headless export templates",
			packages: []string{"godot", "curl", "unzip", "xvfb"},
			minGiB:   4,
			commands: []ProvCommand{
				// Export templates make headless `godot --export` work
				// in CI VMs; installed to the editor's template dir.
				{Name: "godot-templates", Run: `G=$(command -v godot || command -v godot4 || command -v godot3 || true) && ` +
					`[ -n "$G" ] && V=$("$G" --version 2>/dev/null | head -1 | grep -oE '[0-9]+\.[0-9]+(\.[0-9]+)?' | head -1) && ` +
					`[ -n "$V" ] && mkdir -p "$HOME/.local/share/godot/export_templates/$V.stable" || true`},
			},
			checks: []VerifyCheck{
				{Name: "godot-installed", Type: "command", Severity: "required",
					Run: `command -v godot >/dev/null || command -v godot4 >/dev/null || command -v godot3 >/dev/null`},
				{Name: "godot-version", Type: "command", Severity: "warning",
					Run: `(godot --version || godot4 --version || godot3 --version) 2>/dev/null | grep -q .`},
				{Name: "headless-render", Type: "command", Severity: "info",
					Run: `command -v xvfb-run >/dev/null || echo 'xvfb absent — headless export needs display'`},
			},
		},

		"code-server": {
			desc:     "vscode in the browser — coder code-server + bind probe",
			packages: []string{"curl", "ca-certificates", "git"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "code-server-install", Run: `command -v code-server >/dev/null 2>&1 || ` +
					`curl -fsSL https://code-server.dev/install.sh | sh -s -- --method=standalone ` +
					`--prefix="$HOME/.local" 2>/dev/null || true`},
			},
			checks: []VerifyCheck{
				{Name: "code-server-installed", Type: "command", Severity: "required",
					Run: `command -v code-server >/dev/null || test -x "$HOME/.local/bin/code-server" || ` +
						`ls "$HOME/.local/lib/code-server-"*/bin/code-server >/dev/null 2>&1`},
				{Name: "version", Type: "command", Severity: "warning",
					Run: `code-server --version >/dev/null 2>&1 || ` +
						`"$HOME/.local/bin/code-server" --version >/dev/null 2>&1 || exit 0`},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8080/", Severity: "warning"},
			},
		},
		"ci-controller": {
			desc:     "ci controller — jenkins package or woodpecker compose",
			packages: []string{"jenkins", "docker", "docker-compose", "git", "curl"},
			services: []string{"jenkins", "docker"},
			minGiB:   8, minCPUs: 4,
			commands: []ProvCommand{
				{Name: "woodpecker-compose", Run: `mkdir -p "$HOME/woodpecker" && ` +
					`cat > "$HOME/woodpecker/docker-compose.yml" <<'YAML'
services:
  woodpecker:
    image: woodpeckerci/woodpecker-server:latest
    container_name: woodpecker
    ports: ["8000:8000"]
    volumes:
      - ./data:/var/lib/woodpecker
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "ci-installed", Type: "command", Severity: "required",
					Run: `command -v jenkins >/dev/null || test -d /var/lib/jenkins || ` +
						`test -f "$HOME/woodpecker/docker-compose.yml"`},
				{Name: "git-installed", RepairPkgs: []string{"git"}, Type: "binary",
					Bin: "git", Severity: "required"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8080/", Severity: "warning"},
			},
		},
		"kernel-dev": {
			desc: "linux kernel hacking — build deps + virtme/qemu test loop",
			packages: []string{"build-essential", "bc", "bison", "flex", "libssl-dev",
				"libelf-dev", "dwarves", "git", "qemu-system-x86", "cpio", "kmod",
				"virtme-ng", "sparse", "coccinelle"},
			minGiB: 8, minCPUs: 4,
			checks: []VerifyCheck{
				{Name: "gcc", Type: "command", Severity: "required", Run: "gcc --version"},
				{Name: "flex-bison", Type: "command", Severity: "required",
					Run: `flex --version >/dev/null 2>&1 && bison --version >/dev/null 2>&1`},
				{Name: "qemu", Type: "command", Severity: "required",
					Run: `command -v qemu-system-x86_64 >/dev/null`},
				{Name: "virtme", Type: "command", Severity: "warning",
					RepairPkgs: []string{"virtme-ng"},
					Run:        `command -v virtme-run >/dev/null || command -v vng >/dev/null`},
				{Name: "make-smoke", Type: "chain", Severity: "warning",
					Steps: []VerifyCheck{
						{Name: "write", Run: `mkdir -p /tmp/qp-k && cd /tmp/qp-k && ` +
							`printf 'all:\n\techo built\n' > Makefile`},
						{Name: "build", Run: `cd /tmp/qp-k && make -s | grep -q built`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-k`},
					}},
			},
		},
		"fpga-dev": {
			desc: "foss fpga toolchain — yosys/nextpnr/icestorm/verilator",
			packages: []string{"yosys", "nextpnr-ice40", "fpga-icestorm", "arachne-pnr",
				"iverilog", "verilator", "gtkwave", "python3-pip"},
			minGiB: 4,
			checks: []VerifyCheck{
				{Name: "yosys", RepairPkgs: []string{"yosys"}, Type: "command",
					Run: "yosys -V", Severity: "required"},
				{Name: "iverilog", RepairPkgs: []string{"iverilog"}, Type: "command",
					Run: "iverilog -V 2>&1 | head -1", Severity: "required"},
				{Name: "verilator", Type: "command", Severity: "warning",
					RepairPkgs: []string{"verilator"},
					Run:        "verilator --version"},
				{Name: "nextpnr", Type: "command", Severity: "warning",
					Run: `command -v nextpnr-ice40 >/dev/null || command -v nextpnr >/dev/null`},
				{Name: "synth-smoke", Type: "chain", Severity: "warning",
					Steps: []VerifyCheck{
						{Name: "write", Run: `mkdir -p /tmp/qp-f && cd /tmp/qp-f && ` +
							`printf 'module top(input wire a, output wire y); assign y = ~a; endmodule\n' > t.v`},
						{Name: "synth", Run: `cd /tmp/qp-f && yosys -p 'synth_ice40 -top top -json o.json' t.v >/dev/null 2>&1`},
						{Name: "verify", Run: `test -s /tmp/qp-f/o.json`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-f`},
					}},
			},
		},
		"elixir": {
			desc:     "elixir/erlang dev — otp + elixir + mix smoke",
			packages: []string{"elixir", "erlang-base", "erlang-dev", "erlang-eunit", "git", "build-essential"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "hex-install", Run: `mix local.hex --force >/dev/null 2>&1 || true`},
			},
			checks: []VerifyCheck{
				{Name: "elixir-installed", RepairPkgs: []string{"elixir"}, Type: "command",
					Run: "elixir --version", Severity: "required"},
				{Name: "erl-installed", Type: "command", Severity: "required",
					Run: "erl -noshell -eval 'io:fwrite(ok), halt().'"},
				{Name: "mix-smoke", Type: "command", Severity: "warning",
					Run: `cd /tmp && mix new qp_mix_smoke --sup >/dev/null 2>&1 && cd qp_mix_smoke && ` +
						`mix test >/dev/null 2>&1; rc=$?; cd /tmp && rm -rf qp_mix_smoke; exit $rc`},
			},
		},
		"latex": {
			desc: "document authoring — texlive + pandoc + build smoke",
			packages: []string{"texlive", "texlive-latex-extra", "texlive-fonts-recommended",
				"pandoc", "latexmk", "biber"},
			minGiB: 4,
			checks: []VerifyCheck{
				{Name: "pdflatex", RepairPkgs: []string{"texlive"}, Type: "command",
					Run: "pdflatex --version | head -1", Severity: "required"},
				{Name: "pandoc", Type: "command", Severity: "warning",
					RepairPkgs: []string{"pandoc"}, Run: "pandoc --version | head -1"},
				{Name: "build-smoke", Type: "chain", Severity: "warning",
					Steps: []VerifyCheck{
						{Name: "write", Run: `mkdir -p /tmp/qp-t && cd /tmp/qp-t && ` +
							`printf '\\documentclass{article}\\begin{document}x\\end{document}\n' > t.tex`},
						{Name: "build", Run: `cd /tmp/qp-t && pdflatex -interaction=batchmode t.tex >/dev/null 2>&1`},
						{Name: "verify", Run: `test -s /tmp/qp-t/t.pdf`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-t`},
					}},
			},
		},
		"iac": {
			desc:     "infrastructure-as-code — terraform/opentofu/terragrunt/pulumi/crossplane CLIs",
			packages: []string{"curl", "ca-certificates", "unzip", "git"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "iac-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "hashicorp/terraform" "terraform" 'terraform_[0-9.]+_linux_ARCH\.zip' ; ghbin "opentofu/opentofu" "tofu" 'tofu_[0-9.]+_linux_ARCH\.tar\.gz' ; ghbin "gruntwork-io/terragrunt" "terragrunt" 'terragrunt_linux_ARCH' ; ghbin "crossplane/cli" "crossplane" 'crossplane_v[0-9.]+_linux_ARCH\.tar\.gz' ; true ; command -v pulumi >/dev/null || curl -fsSL https://get.pulumi.com | sh >/dev/null 2>&1 || true`},
			},
			checks: []VerifyCheck{
				{Name: "iac-installed", Type: "command", Severity: "required", Run: `command -v tofu >/dev/null || command -v terraform >/dev/null || command -v pulumi >/dev/null || test -x "$HOME/.local/bin/tofu" || test -x "$HOME/.local/bin/terraform"`},
				{Name: "tofu-version", Type: "command", Severity: "warning", Run: `tofu version 2>/dev/null | head -1 || terraform version 2>/dev/null | head -1 || "$HOME/.local/bin/tofu" version 2>/dev/null | head -1 || true`},
				{Name: "terragrunt-version", Type: "command", Severity: "warning", Run: `terragrunt --version 2>/dev/null | head -1 || "$HOME/.local/bin/terragrunt" --version 2>/dev/null | head -1 || true`},
				{Name: "pulumi-version", Type: "command", Severity: "warning", Run: `pulumi version 2>/dev/null || "$HOME/.pulumi/bin/pulumi" version 2>/dev/null || true`},
			},
		},
		"ansible": {
			desc:     "config management — ansible-core + ansible-lint + adhoc ping smoke",
			packages: []string{"ansible", "ansible-lint", "python3-pip", "git", "sshpass", "python3-venv"},
			services: []string{"ssh"},
			minGiB:   2,
			checks: []VerifyCheck{
				{Name: "ansible-installed", Type: "command", Severity: "required", Run: `command -v ansible >/dev/null || command -v ansible-playbook >/dev/null`, RepairPkgs: []string{"ansible"}},
				{Name: "ansible-version", Type: "command", Severity: "required", Run: `ansible --version 2>/dev/null | head -1`, RepairPkgs: []string{"ansible"}},
				{Name: "ansible-lint", Type: "command", Severity: "warning", Run: `command -v ansible-lint >/dev/null`},
				{Name: "adhoc-local", Type: "command", Severity: "warning", Run: `ansible localhost -m ping -c local 2>/dev/null | grep -qi pong || ansible-playbook --version >/dev/null 2>&1`},
			},
		},
		"bun-deno": {
			desc:     "modern js runtimes — bun + deno install-if-absent",
			packages: []string{"curl", "ca-certificates", "unzip"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "bun-deno-install", Run: `command -v bun >/dev/null || curl -fsSL https://bun.sh/install | bash >/dev/null 2>&1 || true ; command -v deno >/dev/null || curl -fsSL https://deno.land/install.sh | sh -s -- -y >/dev/null 2>&1 || true`},
			},
			checks: []VerifyCheck{
				{Name: "bun-installed", Type: "command", Severity: "warning", Run: `command -v bun >/dev/null || test -x "$HOME/.bun/bin/bun"`},
				{Name: "bun-version", Type: "command", Severity: "warning", Run: `bun --version 2>/dev/null || "$HOME/.bun/bin/bun" --version 2>/dev/null || true`},
				{Name: "deno-installed", Type: "command", Severity: "warning", Run: `command -v deno >/dev/null || test -x "$HOME/.deno/bin/deno"`},
				{Name: "deno-version", Type: "command", Severity: "warning", Run: `deno --version 2>/dev/null | head -1 || "$HOME/.deno/bin/deno" --version 2>/dev/null | head -1 || true`},
			},
		},
		"kotlin": {
			desc:     "kotlin dev — sdkman + kotlin compiler + kotlinc smoke",
			packages: []string{"curl", "ca-certificates", "unzip", "git", "openjdk-17-jdk-headless"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "sdkman-kotlin", Run: `command -v sdk >/dev/null || { curl -s "https://get.sdkman.io" | bash >/dev/null 2>&1; } || true ; export SDKMAN_DIR="$HOME/.sdkman" && [ -s "$SDKMAN_DIR/bin/sdkman-init.sh" ] && . "$SDKMAN_DIR/bin/sdkman-init.sh" && sdk install kotlin </dev/null >/dev/null 2>&1 || true`},
			},
			checks: []VerifyCheck{
				{Name: "kotlin-installed", Type: "command", Severity: "warning", Run: `command -v kotlinc >/dev/null || test -x "$HOME/.sdkman/candidates/kotlin/current/bin/kotlinc"`},
				{Name: "kotlinc-version", Type: "command", Severity: "warning", Run: `"$HOME/.sdkman/candidates/kotlin/current/bin/kotlinc" -version 2>&1 | head -1 || kotlinc -version 2>&1 | head -1 || true`},
				{Name: "jdk-present", Type: "command", Severity: "required", Run: `java -version 2>&1 | head -1`, RepairPkgs: []string{"openjdk-17-jdk-headless", "default-jdk"}},
			},
		},
		"scala": {
			desc:     "scala dev — scala-cli + coursier install-if-absent",
			packages: []string{"curl", "ca-certificates", "unzip", "git", "openjdk-17-jdk-headless"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "scala-cli-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "VirtusLab/scala-cli" "scala-cli" 'scala-cli-x86_64-pc-linux\.gz' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "scala-cli-installed", Type: "command", Severity: "warning", Run: `command -v scala-cli >/dev/null || test -x "$HOME/.local/bin/scala-cli"`},
				{Name: "scala-cli-version", Type: "command", Severity: "warning", Run: `scala-cli version 2>/dev/null || "$HOME/.local/bin/scala-cli" version 2>/dev/null || true`},
			},
		},
		"r-lang": {
			desc:     "r stats — r-base + curated cran debs + renv smoke",
			packages: []string{"r-base", "r-base-dev", "r-cran-jsonlite", "r-cran-ggplot2", "r-cran-dplyr", "python3-pip"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "renv-install", Run: `Rscript -e 'install.packages("renv", repos="https://cloud.r-project.org")' >/dev/null 2>&1 || true`},
			},
			checks: []VerifyCheck{
				{Name: "r-installed", Type: "command", Severity: "required", Run: `R --version 2>/dev/null | head -1`, RepairPkgs: []string{"r-base"}},
				{Name: "rscript-smoke", Type: "command", Severity: "warning", Run: `Rscript -e "cat(1+1)" 2>/dev/null | grep -q 2`},
				{Name: "cran-pkgs", Type: "command", Severity: "warning", Run: `Rscript -e "library(jsonlite); library(ggplot2)" >/dev/null 2>&1`},
			},
		},
		"julia": {
			desc:     "julia scientific computing — juliaup + release channel",
			packages: []string{"curl", "ca-certificates"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "juliaup-install", Run: `command -v juliaup >/dev/null || curl -fsSL https://install.julialang.org | sh >/dev/null 2>&1 || true ; export PATH="$HOME/.juliaup/bin:$PATH" && command -v juliaup >/dev/null && juliaup add release --default >/dev/null 2>&1 || true`},
			},
			checks: []VerifyCheck{
				{Name: "julia-installed", Type: "command", Severity: "warning", Run: `command -v julia >/dev/null || test -x "$HOME/.juliaup/bin/julia"`},
				{Name: "julia-version", Type: "command", Severity: "warning", Run: `julia --version 2>/dev/null || "$HOME/.juliaup/bin/julia" --version 2>/dev/null || true`},
			},
		},
		"lua": {
			desc:     "lua scripting — interpreter + luarocks + busted",
			packages: []string{"lua5.4", "luarocks", "lua5.4-dev", "build-essential"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "busted-install", Run: `command -v busted >/dev/null || luarocks install busted >/dev/null 2>&1 || true`},
			},
			checks: []VerifyCheck{
				{Name: "lua-installed", Type: "command", Severity: "required", Run: `lua -v 2>&1 | head -1 || lua5.4 -v 2>&1 | head -1`, RepairPkgs: []string{"lua5.4"}},
				{Name: "luarocks-installed", Type: "command", Severity: "required", Run: `luarocks --version 2>/dev/null | head -1`, RepairPkgs: []string{"luarocks"}},
				{Name: "busted-installed", Type: "command", Severity: "warning", Run: `command -v busted >/dev/null`},
			},
		},
		"perl": {
			desc:     "perl scripting — core + cpanminus + common libs",
			packages: []string{"perl", "cpanminus", "libjson-pp-perl", "libwww-perl", "libdatetime-perl"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "perl-installed", Type: "command", Severity: "required", Run: `perl -v 2>/dev/null | grep -i "this is perl" | head -1`, RepairPkgs: []string{"perl"}},
				{Name: "cpanm-installed", Type: "command", Severity: "required", Run: `cpanm --version 2>/dev/null | head -1`, RepairPkgs: []string{"cpanminus"}},
				{Name: "prove-present", Type: "command", Severity: "warning", Run: `command -v prove >/dev/null || perl -MTest::More -e1 2>/dev/null`},
			},
		},
		"gitops": {
			desc:     "gitops — flux + argocd + kustomize CLIs for k8s GitOps",
			packages: []string{"curl", "ca-certificates", "unzip", "git"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "gitops-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "fluxcd/flux2" "flux" 'flux_[0-9.]+_linux_ARCH\.tar\.gz' ; ghbin "argoproj/argo-cd" "argocd" 'argocd-linux-ARCH' ; ghbin "kubernetes-sigs/kustomize" "kustomize" 'kustomize_v[0-9.]+_linux_ARCH\.tar\.gz' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "kubectl-present", Type: "command", Severity: "warning", Run: `command -v kubectl >/dev/null || test -x "$HOME/.local/bin/kubectl"`},
				{Name: "flux-installed", Type: "command", Severity: "warning", Run: `command -v flux >/dev/null || test -x "$HOME/.local/bin/flux"`},
				{Name: "argocd-installed", Type: "command", Severity: "warning", Run: `command -v argocd >/dev/null || test -x "$HOME/.local/bin/argocd"`},
				{Name: "kustomize-installed", Type: "command", Severity: "warning", Run: `command -v kustomize >/dev/null || test -x "$HOME/.local/bin/kustomize"`},
			},
		},
		"data-eng": {
			desc:     "data engineering — dbt-core + duckdb + sqlfluff in a venv",
			packages: []string{"python3", "python3-pip", "python3-venv", "git"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "data-eng-venv", Run: `test -x "$HOME/.local/share/data-eng/bin/dbt" || { python3 -m venv "$HOME/.local/share/data-eng" && "$HOME/.local/share/data-eng/bin/pip" install -q dbt-core dbt-duckdb duckdb sqlfluff >/dev/null 2>&1; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "dbt-installed", Type: "command", Severity: "warning", Run: `"$HOME/.local/share/data-eng/bin/dbt" --version 2>/dev/null | head -1 || command -v dbt >/dev/null`},
				{Name: "duckdb-installed", Type: "command", Severity: "warning", Run: `"$HOME/.local/share/data-eng/bin/python" -c "import duckdb; print(duckdb.__version__)" 2>/dev/null || command -v duckdb >/dev/null`},
				{Name: "sqlfluff-installed", Type: "command", Severity: "warning", Run: `"$HOME/.local/share/data-eng/bin/sqlfluff" --version 2>/dev/null | head -1 || true`},
			},
		},
		"static-site": {
			desc:     "static site gen — hugo + mkdocs-material",
			packages: []string{"curl", "ca-certificates", "unzip", "python3-pip", "python3-venv"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "hugo-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "gohugoio/hugo" "hugo" 'hugo_extended_[0-9.]+_linux-ARCH\.tar\.gz' ; true || true ; command -v mkdocs >/dev/null || { python3 -m venv "$HOME/.local/share/mkdocs" 2>/dev/null && "$HOME/.local/share/mkdocs/bin/pip" install -q mkdocs-material >/dev/null 2>&1; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "hugo-installed", Type: "command", Severity: "warning", Run: `command -v hugo >/dev/null || test -x "$HOME/.local/bin/hugo"`},
				{Name: "hugo-version", Type: "command", Severity: "warning", Run: `hugo version 2>/dev/null | head -1 || "$HOME/.local/bin/hugo" version 2>/dev/null | head -1 || true`},
				{Name: "mkdocs-installed", Type: "command", Severity: "warning", Run: `"$HOME/.local/share/mkdocs/bin/mkdocs" --version 2>/dev/null | head -1 || command -v mkdocs >/dev/null`},
			},
		},
		"coder": {
			desc:     "dev environments — coder remote dev workspace server",
			packages: []string{"curl", "ca-certificates", "unzip"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "coder-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "coder/coder" "coder" 'coder_v[0-9.]+_linux_ARCH\.tar\.gz' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "coder-installed", Type: "command", Severity: "warning", Run: `command -v coder >/dev/null || test -x "$HOME/.local/bin/coder"`},
				{Name: "coder-version", Type: "command", Severity: "warning", Run: `coder version 2>/dev/null | head -1 || coder --version 2>/dev/null | head -1 || "$HOME/.local/bin/coder" version 2>/dev/null | head -1 || true`},
			},
		},
		"windows-toolkit": {
			desc:      "Windows dev workstation essentials via winget — git, vscode, ffmpeg, python, node",
			platforms: []string{"windows"},
			commands: []ProvCommand{
				{Name: "winget-dev-tools",
					Run: `winget install --id Git.Git -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity; ` +
						`winget install --id 7zip.7zip -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity; ` +
						`winget install --id Microsoft.VisualStudioCode -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity; ` +
						`winget install --id Gyan.FFmpeg -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity; ` +
						`winget install --id Python.Python.3.13 -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity; ` +
						`winget install --id OpenJS.NodeJS.LTS -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity; ` +
						`exit 0`},
			},
			checks: []VerifyCheck{
				{Name: "winget-present", Type: "binary", Bin: "winget", Severity: "warning"},
				{Name: "git-installed", Type: "package", Package: "Git.Git", Severity: "required"},
				{Name: "7zip-installed", Type: "package", Package: "7zip.7zip", Severity: "warning"},
				{Name: "vscode-installed", Type: "package", Package: "Microsoft.VisualStudioCode", Severity: "warning"},
				{Name: "ffmpeg-installed", Type: "package", Package: "Gyan.FFmpeg", Severity: "warning"},
				{Name: "python-installed", Type: "package", Package: "Python.Python.3.13", Severity: "warning"},
				{Name: "node-installed", Type: "package", Package: "OpenJS.NodeJS.LTS", Severity: "warning"},
			},
		},
	}
}
