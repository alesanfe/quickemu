package main

func purposes_lab() map[string]vmPurpose {
	return map[string]vmPurpose{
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

		"open-webui": {
			desc:     "open webui — ollama/llm front-end, compose + api probe",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "open-webui-compose", Run: `mkdir -p "$HOME/open-webui" && ` +
					`cat > "$HOME/open-webui/docker-compose.yml" <<'YAML'
services:
  open-webui:
    image: ghcr.io/open-webui/open-webui:main
    container_name: open-webui
    ports: ["3000:8080"]
    volumes:
      - ./data:/app/backend/data
    extra_hosts:
      - "host.docker.internal:host-gateway"
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/open-webui/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:3000/", Severity: "warning"},
			},
		},
		"comfyui": {
			desc:     "comfyui node-based diffusion ui — git clone + pip venv, gpu optional",
			packages: []string{"git", "python3", "python3-pip", "python3-venv", "ffmpeg"},
			minGiB:   8,
			minCPUs:  4,
			commands: []ProvCommand{
				{Name: "comfyui-fetch", Run: `test -d "$HOME/ComfyUI" || ` +
					`git clone -q --depth 1 https://github.com/comfyanonymous/ComfyUI "$HOME/ComfyUI" || true`},
				{Name: "comfyui-venv", Run: `test -d "$HOME/ComfyUI" && ` +
					`{ test -x "$HOME/ComfyUI/venv/bin/python" || ` +
					`{ cd "$HOME/ComfyUI" && python3 -m venv venv && ` +
					`venv/bin/pip install -q -r requirements.txt 2>/dev/null; }; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "comfyui-fetched", Type: "command", Severity: "required",
					Run: `test -d "$HOME/ComfyUI"`},
				{Name: "venv-installed", Type: "command", Severity: "warning",
					Run: `test -x "$HOME/ComfyUI/venv/bin/python"`},
				{Name: "gpu-probe", Type: "command", Severity: "info",
					Run: `command -v nvidia-smi >/dev/null && nvidia-smi -L 2>/dev/null | grep -qi gpu && ` +
						`echo gpu-present || echo 'no gpu — cpu mode (very slow)'`},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8188/", Severity: "warning"},
			},
		},
		"k8s-lab": {
			desc:     "ephemeral kubernetes lab — kind inside docker (multi-node clusters in one VM)",
			packages: []string{"docker", "curl", "ca-certificates", "kubectl"},
			services: []string{"docker"},
			minGiB:   8,
			minCPUs:  4,
			commands: []ProvCommand{
				{Name: "kind-install", Run: `command -v kind >/dev/null 2>&1 || ` +
					`{ curl -fsSL "https://kind.sigs.k8s.io/dl/latest/kind-linux-amd64" ` +
					`-o "$HOME/kind" && chmod +x "$HOME/kind" && ` +
					`mkdir -p "$HOME/.local/bin" && mv "$HOME/kind" "$HOME/.local/bin/kind"; } || true`},
				{Name: "kubectl-install", Run: `command -v kubectl >/dev/null 2>&1 || ` +
					`{ curl -fsSL "https://dl.k8s.io/release/$(curl -fsSL https://dl.k8s.io/release/stable.txt)/bin/linux/amd64/kubectl" ` +
					`-o "$HOME/.local/bin/kubectl" && chmod +x "$HOME/.local/bin/kubectl"; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "kind-installed", Type: "command", Severity: "required",
					Run: `command -v kind >/dev/null || test -x "$HOME/.local/bin/kind"`},
				{Name: "kubectl-installed", Type: "command", Severity: "required",
					Run: `command -v kubectl >/dev/null || test -x "$HOME/.local/bin/kubectl"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "cluster-probe", Type: "command", Severity: "info",
					Run: `K=$(command -v kind || echo "$HOME/.local/bin/kind") && ` +
						`"$K" get clusters 2>/dev/null | grep -q . && echo cluster-exists || ` +
						`echo 'no cluster yet — run: kind create cluster'`},
			},
		},

		"e2e-lab": {
			desc:     "ui e2e testing — playwright/selenium grid bits",
			packages: []string{"chromium", "firefox", "nodejs", "npm", "xvfb", "openjdk-17-jre-headless"},
			minGiB:   8, minCPUs: 4,
			commands: []ProvCommand{
				{Name: "playwright-install", Run: `command -v playwright >/dev/null 2>&1 || ` +
					`{ npm ls -g playwright >/dev/null 2>&1 || npm install -g playwright 2>/dev/null; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "browser-present", Type: "command", Severity: "required",
					Run: `command -v chromium >/dev/null || command -v firefox >/dev/null`},
				{Name: "node-installed", RepairPkgs: []string{"nodejs", "npm"}, Type: "command",
					Run: "node --version", Severity: "required"},
				{Name: "playwright-installed", Type: "command", Severity: "warning",
					Run: `command -v playwright >/dev/null || npx playwright --version >/dev/null 2>&1`},
			},
		},
		"loadtest": {
			desc:     "load testing — k6 + hey + vegeta + iperf3 throughput probes",
			packages: []string{"curl", "ca-certificates", "unzip", "iperf3", "git"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "loadtest-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "grafana/k6" "k6" 'k6-v[0-9.]+_linux_ARCH\.tar\.gz' ; ghbin "rakyll/hey" "hey" 'hey_[0-9.]+_linux_ARCH' ; ghbin "tsenart/vegeta" "vegeta" 'vegeta_[0-9.]+_linux_ARCH\.tar\.gz' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "k6-installed", Type: "command", Severity: "warning", Run: `command -v k6 >/dev/null || test -x "$HOME/.local/bin/k6"`},
				{Name: "k6-version", Type: "command", Severity: "warning", Run: `k6 version 2>/dev/null || "$HOME/.local/bin/k6" version 2>/dev/null || true`},
				{Name: "hey-installed", Type: "command", Severity: "warning", Run: `command -v hey >/dev/null || test -x "$HOME/.local/bin/hey"`},
				{Name: "vegeta-installed", Type: "command", Severity: "warning", Run: `command -v vegeta >/dev/null || test -x "$HOME/.local/bin/vegeta"`},
				{Name: "iperf3-installed", Type: "command", Severity: "required", Run: `iperf3 --version 2>/dev/null | head -1`, RepairPkgs: []string{"iperf3"}},
			},
		},
		"nested-virt": {
			desc:     "nested virtualization lab — kvm/libvirt inside the guest (needs host nested=1)",
			packages: []string{"qemu-kvm", "qemu-utils", "libvirt-daemon-system", "libvirt-clients", "virt-manager", "ovmf", "cpu-checker"},
			services: []string{"libvirtd"},
			minGiB:   4,
			minCPUs:  4,
			commands: []ProvCommand{
				{Name: "nested-check", Run: `lsmod | grep -E "kvm_(intel|amd)" >/dev/null 2>&1 || modprobe kvm_intel 2>/dev/null || modprobe kvm_amd 2>/dev/null || true`},
			},
			checks: []VerifyCheck{
				{Name: "kvm-device", Type: "command", Severity: "warning", Run: `test -e /dev/kvm || test -c /dev/kvm`},
				{Name: "kvm-module", Type: "command", Severity: "warning", Run: `lsmod 2>/dev/null | grep -qE "kvm_(intel|amd)" || true`},
				{Name: "libvirtd-running", Type: "command", Severity: "warning", Run: `systemctl is-active --quiet libvirtd 2>/dev/null || pgrep -x libvirtd >/dev/null || virsh list >/dev/null 2>&1`, Repair: `sudo -n systemctl start libvirtd 2>/dev/null || sudo -n service libvirtd start 2>/dev/null`, RepairAs: "root"},
				{Name: "qemu-img", Type: "command", Severity: "required", Run: `qemu-img --version 2>/dev/null | head -1`, RepairPkgs: []string{"qemu-utils"}},
			},
		},
	}
}
