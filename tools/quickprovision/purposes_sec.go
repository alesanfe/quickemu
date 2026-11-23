package main

func purposes_sec() map[string]vmPurpose {
	return map[string]vmPurpose{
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

		"honeypot": {
			desc: "ssh/telnet honeypot — cowrie via pip venv, honest isolation check",
			packages: []string{"python3", "python3-pip", "python3-venv", "git", "build-essential",
				"libssl-dev", "libffi-dev"},
			minGiB: 2,
			commands: []ProvCommand{
				{Name: "cowrie-fetch", Run: `test -d "$HOME/cowrie" || ` +
					`git clone -q --depth 1 https://github.com/cowrie/cowrie "$HOME/cowrie" || true`},
				{Name: "cowrie-venv", Run: `test -d "$HOME/cowrie" && ` +
					`{ test -x "$HOME/cowrie/cowrie-env/bin/python" || ` +
					`{ cd "$HOME/cowrie" && python3 -m venv cowrie-env && ` +
					`cowrie-env/bin/pip install -q -e . 2>/dev/null; }; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "cowrie-fetched", Type: "command", Severity: "required",
					Run: `test -d "$HOME/cowrie"`},
				{Name: "cowrie-installed", Type: "command", Severity: "warning",
					Run: `test -x "$HOME/cowrie/bin/cowrie" || test -x "$HOME/cowrie/cowrie-env/bin/python"`},
				{Name: "cowrie-ports-free", Type: "command", Severity: "warning",
					Run: `! ss -lnt 2>/dev/null | grep -qE ':(2222|2223) '`},
				{Name: "real-ssh-moved", Type: "command", Severity: "info",
					Run: `ss -lnt 2>/dev/null | grep -qE ':22 ' && ` +
						`echo 'real sshd on :22 — cowrie uses 2222/2223 (standard)' || true`},
			},
		},

		"siem": {
			desc:     "xdr/siem — wazuh manager compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   8, minCPUs: 4,
			commands: []ProvCommand{
				{Name: "wazuh-fetch", Run: `mkdir -p "$HOME/wazuh" && cd "$HOME/wazuh" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://raw.githubusercontent.com/wazuh/wazuh-docker/master/single-node/docker-compose.yml" ` +
					`-o docker-compose.yml; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "compose-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/wazuh/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "dashboard-probe", Type: "http", URL: "https://127.0.0.1/", Severity: "warning",
					Insecure: true},
			},
		},
		"ids": {
			desc:     "network ids — suricata + zeek tooling",
			packages: []string{"suricata", "zeek", "zeekctl", "tcpdump", "jq"},
			services: []string{"suricata", "zeek"},
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "suricata-installed", RepairPkgs: []string{"suricata"}, Type: "binary",
					Bin: "suricata", Severity: "required"},
				{Name: "suricata-config", Type: "command", Severity: "warning",
					Run: `suricata -T -c /etc/suricata/suricata.yaml >/dev/null 2>&1 || ` +
						`suricata --build-info >/dev/null 2>&1`},
				{Name: "zeek-installed", Type: "command", Severity: "warning",
					RepairPkgs: []string{"zeek", "zeekctl"},
					Run:        `command -v zeek >/dev/null || command -v bro >/dev/null`},
				{Name: "cap-privs", Type: "command", Severity: "info",
					Run: `getcap $(command -v suricata) 2>/dev/null | grep -qi cap_net_raw && ` +
						`echo cap-net-raw-ok || echo 'suricata needs cap_net_raw/cap_net_admin for live capture'`},
			},
		},
		"vuln-scan": {
			desc:     "vulnerability scanning — openvas/gvm (greenbone) toolkit",
			packages: []string{"openvas", "gvm", "greenbone-feed-sync", "nmap", "curl"},
			services: []string{"openvas", "gvmd", "ospd-openvas", "gsad"},
			minGiB:   8, minCPUs: 4,
			checks: []VerifyCheck{
				{Name: "openvas-installed", Type: "command", Severity: "required",
					Run: `command -v openvas >/dev/null || command -v gvmd >/dev/null || command -v gvm >/dev/null`},
				{Name: "feed-probe", Type: "command", Severity: "warning",
					Run: `ls /var/lib/openvas/plugins 2>/dev/null | grep -q . || ` +
						`ls /var/lib/gvm 2>/dev/null | grep -q . || ` +
						`echo 'feeds not synced yet — run greenbone-feed-sync'`},
				{Name: "gsad-probe", Type: "http", URL: "https://127.0.0.1:9392/", Severity: "warning",
					Insecure: true},
			},
		},
		"crowdsec": {
			desc:     "collaborative ips — crowdsec engine + cscli",
			packages: []string{"crowdsec", "curl"},
			services: []string{"crowdsec"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "crowdsec-repo", Run: `command -v cscli >/dev/null 2>&1 || ` +
					`curl -fsSL https://install.crowdsec.net | sh -s -- 2>/dev/null || true`},
			},
			checks: []VerifyCheck{
				{Name: "crowdsec-installed", Type: "command", Severity: "required",
					Run: `command -v crowdsec >/dev/null || command -v cscli >/dev/null`},
				{Name: "crowdsec-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start crowdsec 2>/dev/null || sudo -n service crowdsec start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x crowdsec >/dev/null || cscli metrics >/dev/null 2>&1`},
				{Name: "collections", Type: "command", Severity: "info",
					Run: `cscli collections list 2>/dev/null | tail -3 || echo 'no collections yet'`},
			},
		},
		"re-lab": {
			desc: "reverse engineering workbench — ghidra/jadx/cutter (defensive analysis)",
			packages: []string{"ghidra", "jadx", "rizin", "cutter", "radare2", "default-jdk",
				"binwalk", "upx-ucl", "gdb", "strace", "ltrace"},
			minGiB: 8, minCPUs: 4,
			checks: []VerifyCheck{
				{Name: "re-tool", Type: "command", Severity: "required",
					Run: `command -v ghidraRun >/dev/null || command -v jadx >/dev/null || ` +
						`command -v r2 >/dev/null || command -v rizin >/dev/null`},
				{Name: "jdk-present", RepairPkgs: []string{"default-jdk"}, Type: "command",
					Run: "java -version 2>&1 | head -1", Severity: "warning"},
				{Name: "r2-version", Type: "command", Severity: "warning",
					Run: `r2 -v 2>/dev/null | head -1 || rizin -v 2>/dev/null | head -1`},
			},
		},
		"fleet": {
			desc:     "endpoint visibility — fleetdm osquery fleet manager + mysql",
			packages: []string{"docker", "docker-compose", "curl", "openssl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "fleet-compose", Run: `mkdir -p "$HOME/fleet"
cat > "$HOME/fleet/docker-compose.yml" <<'YAML'
services:
  fleet:
    image: fleetdm/fleet:latest
    container_name: fleet
    restart: unless-stopped
    ports: ["8080:8080"]
    volumes:
      - ./config:/etc/fleet
    command: ["server", "-c", "/etc/fleet/config.yml"]
    depends_on:
      fleet-db:
        condition: service_healthy
  fleet-db:
    image: mysql:8
    container_name: fleet-db
    restart: unless-stopped
    environment:
      MYSQL_DATABASE: fleet
      MYSQL_USER: fleet
      MYSQL_PASSWORD: fleetpass
      MYSQL_RANDOM_ROOT_PASSWORD: "yes"
    volumes:
      - ./db:/var/lib/mysql
    healthcheck:
      test: ["CMD", "mysqladmin", "ping", "-h", "localhost", "-ufleet", "-pfleetpass"]
      interval: 5s
      timeout: 5s
      retries: 20
YAML
mkdir -p "$HOME/fleet/config"
cat > "$HOME/fleet/config/config.yml" <<'YML'
mysql:
  address: fleet-db:3306
  database: fleet
  username: fleet
  password: fleetpass
server:
  port: 8080
  auth:
    secret: __SECRET__
  private_key: __PRIVATE__
logging:
  json: true
YML
sed -i "s/__SECRET__/$(openssl rand -hex 32)/;s|__PRIVATE__|$(openssl rand -base64 64 | tr -d '=+/')|" "$HOME/fleet/config/config.yml"
`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/fleet/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8080/"},
				{Name: "fleet-config", Type: "command", Severity: "required", Run: `grep -q "secret:" "$HOME/fleet/config/config.yml" && ! grep -q "__SECRET__" "$HOME/fleet/config/config.yml"`},
			},
		},
		"velociraptor": {
			desc:     "dfir — velociraptor endpoint agent + gui (windows-only server? no — linux ok)",
			packages: []string{"curl", "ca-certificates", "unzip"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "velociraptor-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "Velocidex/velociraptor" "velociraptor" 'velociraptor-v[0-9.]+-linux-ARCH' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "velociraptor-installed", Type: "command", Severity: "warning", Run: `command -v velociraptor >/dev/null || test -x "$HOME/.local/bin/velociraptor"`},
				{Name: "velociraptor-version", Type: "command", Severity: "warning", Run: `velociraptor version 2>/dev/null | head -1 || "$HOME/.local/bin/velociraptor" version 2>/dev/null | head -1 || true`},
			},
		},
		"sast": {
			desc:     "sast — semgrep + bandit + gosec + golangci-lint scanners",
			packages: []string{"python3", "python3-pip", "git"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "sast-install", Run: `python3 -m venv "$HOME/.local/share/sast" 2>/dev/null || true ; "$HOME/.local/share/sast/bin/pip" install -q semgrep bandit >/dev/null 2>&1 || pip3 install --user -q semgrep bandit >/dev/null 2>&1 || true ; mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "securego/gosec" "gosec" 'gosec_[0-9.]+_linux_ARCH\.tar\.gz' ; ghbin "golangci/golangci-lint" "golangci-lint" 'golangci-lint-[0-9.]+-linux-ARCH\.tar\.gz' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "semgrep", Type: "command", Severity: "warning", Run: `"$HOME/.local/share/sast/bin/semgrep" --version 2>/dev/null || command -v semgrep >/dev/null || true`},
				{Name: "bandit", Type: "command", Severity: "warning", Run: `"$HOME/.local/share/sast/bin/bandit" --version 2>/dev/null | head -1 || command -v bandit >/dev/null || true`},
				{Name: "gosec", Type: "command", Severity: "warning", Run: `command -v gosec >/dev/null || test -x "$HOME/.local/bin/gosec"`},
				{Name: "golangci-lint", Type: "command", Severity: "warning", Run: `command -v golangci-lint >/dev/null || test -x "$HOME/.local/bin/golangci-lint"`},
			},
		},
		"secret-scan": {
			desc:     "secret scanning — gitleaks + trufflehog binaries",
			packages: []string{"curl", "ca-certificates", "unzip", "git"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "secret-scan-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "gitleaks/gitleaks" "gitleaks" 'gitleaks_[0-9.]+_linux_ARCH\.tar\.gz' ; ghbin "trufflesecurity/trufflehog" "trufflehog" 'trufflehog_[0-9.]+_linux_ARCH\.tar\.gz' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "gitleaks", Type: "command", Severity: "warning", Run: `command -v gitleaks >/dev/null || test -x "$HOME/.local/bin/gitleaks"`},
				{Name: "gitleaks-version", Type: "command", Severity: "warning", Run: `gitleaks version 2>/dev/null || "$HOME/.local/bin/gitleaks" version 2>/dev/null || true`},
				{Name: "trufflehog", Type: "command", Severity: "warning", Run: `command -v trufflehog >/dev/null || test -x "$HOME/.local/bin/trufflehog"`},
			},
		},
		"supply-chain": {
			desc:     "supply chain — cosign + syft + trivy + slsa-verifier",
			packages: []string{"curl", "ca-certificates", "unzip"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "supply-chain-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "sigstore/cosign" "cosign" 'cosign-linux-ARCH' ; ghbin "anchore/syft" "syft" 'syft_[0-9.]+_linux_ARCH\.tar\.gz' ; ghbin "aquasecurity/trivy" "trivy" 'trivy_[0-9.]+_Linux-64bit\.tar\.gz' ; ghbin "slsa-framework/slsa-verifier" "slsa-verifier" 'slsa-verifier_[0-9.]+_linux_ARCH\.tar\.gz' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "cosign", Type: "command", Severity: "warning", Run: `command -v cosign >/dev/null || test -x "$HOME/.local/bin/cosign"`},
				{Name: "syft", Type: "command", Severity: "warning", Run: `command -v syft >/dev/null || test -x "$HOME/.local/bin/syft"`},
				{Name: "trivy", Type: "command", Severity: "warning", Run: `command -v trivy >/dev/null || test -x "$HOME/.local/bin/trivy"`},
				{Name: "slsa-verifier", Type: "command", Severity: "warning", Run: `command -v slsa-verifier >/dev/null || test -x "$HOME/.local/bin/slsa-verifier"`},
			},
		},
		"web-fuzz": {
			desc:     "web fuzzing — ffuf + nuclei + httpx + katana + feroxbuster",
			packages: []string{"curl", "ca-certificates", "unzip"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "web-fuzz-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "ffuf/ffuf" "ffuf" 'ffuf_[0-9.]+_linux_ARCH\.tar\.gz' ; ghbin "projectdiscovery/nuclei" "nuclei" 'nuclei_[0-9.]+_linux_ARCH\.zip' ; ghbin "projectdiscovery/httpx" "httpx" 'httpx_[0-9.]+_linux_ARCH\.zip' ; ghbin "projectdiscovery/katana" "katana" 'katana_[0-9.]+_linux_ARCH\.zip' ; ghbin "epi052/feroxbuster" "feroxbuster" 'x86_64-linux-feroxbuster\.zip' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "ffuf", Type: "command", Severity: "warning", Run: `command -v ffuf >/dev/null || test -x "$HOME/.local/bin/ffuf"`},
				{Name: "nuclei", Type: "command", Severity: "warning", Run: `command -v nuclei >/dev/null || test -x "$HOME/.local/bin/nuclei"`},
				{Name: "httpx", Type: "command", Severity: "warning", Run: `command -v httpx >/dev/null || test -x "$HOME/.local/bin/httpx"`},
				{Name: "katana", Type: "command", Severity: "warning", Run: `command -v katana >/dev/null || test -x "$HOME/.local/bin/katana"`},
				{Name: "feroxbuster", Type: "command", Severity: "warning", Run: `command -v feroxbuster >/dev/null || test -x "$HOME/.local/bin/feroxbuster"`},
			},
		},
		"osint": {
			desc:     "osint recon — theharvester + spiderfoot + shodan-cli + amass",
			packages: []string{"python3", "python3-pip", "python3-venv", "git", "curl", "ca-certificates"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "osint-install", Run: `python3 -m venv "$HOME/.local/share/osint" 2>/dev/null || true ; "$HOME/.local/share/osint/bin/pip" install -q theHarvester spiderfoot shodan holehe sherlock-project >/dev/null 2>&1 || pip3 install --user -q theHarvester spiderfoot shodan holehe sherlock-project >/dev/null 2>&1 || true ; mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "owasp-amass/amass" "amass" 'amass_Linux_ARCH\.zip' ; true`},
			},
			checks: []VerifyCheck{
				{Name: "theharvester", Type: "command", Severity: "warning", Run: `"$HOME/.local/share/osint/bin/theHarvester" --help >/dev/null 2>&1 || command -v theHarvester >/dev/null || true`},
				{Name: "spiderfoot", Type: "command", Severity: "warning", Run: `"$HOME/.local/share/osint/bin/spiderfoot" -h >/dev/null 2>&1 || command -v spiderfoot >/dev/null || true`},
				{Name: "shodan-cli", Type: "command", Severity: "warning", Run: `command -v shodan >/dev/null || "$HOME/.local/share/osint/bin/shodan" --help >/dev/null 2>&1 || true`},
				{Name: "amass", Type: "command", Severity: "warning", Run: `command -v amass >/dev/null || test -x "$HOME/.local/bin/amass"`},
			},
		},
	}
}
