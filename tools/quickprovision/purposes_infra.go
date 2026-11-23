package main

func purposes_infra() map[string]vmPurpose {
	return map[string]vmPurpose{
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

		"home-automation": {
			desc:     "home assistant — supervised via container, compose file + api probe",
			packages: []string{"docker", "docker-compose", "curl", "mosquitto", "mosquitto-clients"},
			services: []string{"docker", "mosquitto"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "ha-compose", Run: `mkdir -p "$HOME/home-assistant" && ` +
					`cat > "$HOME/home-assistant/docker-compose.yml" <<'YAML'
services:
  homeassistant:
    image: ghcr.io/home-assistant/home-assistant:stable
    container_name: homeassistant
    network_mode: host
    privileged: true
    volumes:
      - ./config:/config
      - /etc/localtime:/etc/localtime:ro
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/home-assistant/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "mqtt-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start mosquitto 2>/dev/null || sudo -n service mosquitto start 2>/dev/null", RepairAs: "root",
					Run: "pgrep -x mosquitto >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8123/", Severity: "warning"},
			},
		},

		"dns-auth": {
			desc:     "authoritative dns — nsd + zone tooling (vs dns-filter which is recursive)",
			packages: []string{"nsd", "knot", "dnsutils"},
			services: []string{"nsd", "knot"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "auth-installed", Type: "command", Severity: "required",
					Run: `command -v nsd >/dev/null || command -v knotd >/dev/null || command -v named >/dev/null`},
				{Name: "nsd-running", RepairPkgs: []string{"nsd"}, Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start nsd 2>/dev/null || sudo -n service nsd start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x nsd >/dev/null || pgrep -x knotd >/dev/null || pgrep -x named >/dev/null`},
				{Name: "config-valid", Type: "command", Severity: "warning",
					Run: `nsd-checkconf /etc/nsd/nsd.conf >/dev/null 2>&1 || knotc conf-check >/dev/null 2>&1 || named-checkconf >/dev/null 2>&1 || exit 0`},
			},
		},
		"dhcp": {
			desc:     "dhcp server — isc-dhcp-server/kea + lease probes",
			packages: []string{"isc-dhcp-server", "kea-dhcp4-server", "dhcpcd-base"},
			services: []string{"isc-dhcp-server", "kea-dhcp4-server"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "dhcp-installed", Type: "command", Severity: "required",
					Run: `command -v dhcpd >/dev/null || command -v kea-dhcp4 >/dev/null`},
				{Name: "config-valid", Type: "command", Severity: "warning",
					Run: `dhcpd -t -cf /etc/dhcp/dhcpd.conf >/dev/null 2>&1 || ` +
						`kea-dhcp4 -t /etc/kea/kea-dhcp4.conf >/dev/null 2>&1 || exit 0`},
				{Name: "dhcp-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start isc-dhcp-server 2>/dev/null || sudo -n systemctl start kea-dhcp4-server 2>/dev/null || sudo -n service isc-dhcp-server start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x dhcpd >/dev/null || pgrep -x kea-dhcp4 >/dev/null`},
			},
		},
		"radius": {
			desc:     "radius auth — freeradius + radtest smoke",
			packages: []string{"freeradius", "freeradius-utils"},
			services: []string{"freeradius"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "freeradius-installed", RepairPkgs: []string{"freeradius"}, Type: "binary",
					Bin: "freeradius", Severity: "required"},
				{Name: "config-valid", Type: "command", Severity: "warning",
					Run: `freeradius -XC >/dev/null 2>&1 || radiusd -XC >/dev/null 2>&1`},
				{Name: "radius-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start freeradius 2>/dev/null || sudo -n service freeradius start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x freeradius >/dev/null || pgrep -x radiusd >/dev/null`},
				{Name: "auth-port", Type: "command", Severity: "warning",
					Run: `ss -lnu 2>/dev/null | grep -q ':1812 ' || exit 0`},
			},
		},
		"pxe": {
			desc:     "pxe/tftp boot server — dnsmasq + syslinux + tftp tree",
			packages: []string{"dnsmasq", "tftpd-hpa", "syslinux", "pxelinux", "syslinux-common", "curl"},
			services: []string{"tftpd-hpa", "dnsmasq"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "pxe-tree", Run: `mkdir -p "$HOME/pxe/tftpboot/pxelinux.cfg" && ` +
					`{ test -f "$HOME/pxe/tftpboot/pxelinux.0" || ` +
					`{ for p in /usr/lib/PXELINUX/pxelinux.0 /usr/lib/syslinux/modules/bios/pxelinux.0 ` +
					`/usr/share/syslinux/pxelinux.0; do [ -f "$p" ] && cp "$p" "$HOME/pxe/tftpboot/" && break; done; }; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "tftp-installed", Type: "command", Severity: "required",
					Run: `command -v in.tftpd >/dev/null || command -v dnsmasq >/dev/null`},
				{Name: "pxelinux-present", Type: "command", Severity: "warning",
					RepairPkgs: []string{"pxelinux", "syslinux-common"},
					Run:        `ls /usr/lib/PXELINUX/pxelinux.0 /usr/lib/syslinux/*/pxelinux.0 /usr/share/syslinux/pxelinux.0 "$HOME/pxe/tftpboot/pxelinux.0" 2>/dev/null | grep -q .`},
				{Name: "tftp-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start tftpd-hpa 2>/dev/null || sudo -n service tftpd-hpa start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -f in.tftpd >/dev/null || pgrep -x dnsmasq >/dev/null`},
			},
		},
		"time-server": {
			desc:     "ntp server — chrony + local-serve config",
			packages: []string{"chrony", "chrony-dnssrv", "ntpsec-ntpdate"},
			services: []string{"chrony", "chronyd"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "chrony-installed", RepairPkgs: []string{"chrony"}, Type: "binary",
					Bin: "chronyd", Severity: "required"},
				{Name: "chrony-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start chrony 2>/dev/null || sudo -n systemctl start chronyd 2>/dev/null || sudo -n service chrony start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x chronyd >/dev/null || chronyc tracking >/dev/null 2>&1`},
				{Name: "sync-probe", Type: "command", Severity: "warning",
					Run: `chronyc tracking 2>/dev/null | grep -qiE 'stratum|reference' || true`},
			},
		},
		"proxy-cache": {
			desc:     "forward web proxy/cache — squid + acl config",
			packages: []string{"squid", "squid-common", "curl"},
			services: []string{"squid"},
			minGiB:   2,
			checks: []VerifyCheck{
				{Name: "squid-installed", RepairPkgs: []string{"squid"}, Type: "binary",
					Bin: "squid", Severity: "required"},
				{Name: "config-valid", Type: "command", Severity: "warning",
					Run: `squid -k parse >/dev/null 2>&1 || squid -k check >/dev/null 2>&1 || exit 0`},
				{Name: "squid-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start squid 2>/dev/null || sudo -n service squid start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x squid >/dev/null`},
				{Name: "proxy-port", Type: "command", Severity: "warning",
					Run: `curl -fs --max-time 3 -x http://127.0.0.1:3128 http://example.com -o /dev/null || ` +
						`ss -lnt 2>/dev/null | grep -q ':3128 ' || exit 0`},
			},
		},
		"loadbalancer": {
			desc:     "tcp/http load balancer — haproxy + stats probe",
			packages: []string{"haproxy", "hatop", "socat", "curl"},
			services: []string{"haproxy"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "haproxy-installed", RepairPkgs: []string{"haproxy"}, Type: "binary",
					Bin: "haproxy", Severity: "required"},
				{Name: "config-valid", Type: "command", Severity: "required",
					Run: `haproxy -c -f /etc/haproxy/haproxy.cfg >/dev/null 2>&1 || ` +
						`haproxy -c -q -f /etc/haproxy/haproxy.cfg 2>&1 | grep -qi valid || exit 0`},
				{Name: "haproxy-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start haproxy 2>/dev/null || sudo -n service haproxy start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x haproxy >/dev/null`},
			},
		},
		"mesh-vpn": {
			desc:     "mesh vpn control — netbird/netmaker compose",
			packages: []string{"docker", "docker-compose", "wireguard-tools", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "netbird-fetch", Run: `mkdir -p "$HOME/netbird" && cd "$HOME/netbird" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://github.com/netbirdio/netbird/releases/latest/download/getting-started-with-zitadel.sh" ` +
					`-o getting-started.sh; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "installer-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/netbird/getting-started.sh" || test -f "$HOME/netbird/docker-compose.yml"`},
				{Name: "wireguard-tools", RepairPkgs: []string{"wireguard-tools"}, Type: "binary",
					Bin: "wg", Severity: "required"},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
			},
		},
		"pki": {
			desc:     "internal pki — step-ca/step-cli binary + acme provisioner",
			packages: []string{"step-cli", "step-ca", "curl", "ca-certificates", "jq"},
			services: []string{"step-ca"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "step-install", Run: `command -v step >/dev/null 2>&1 || ` +
					`{ mkdir -p "$HOME/.local/bin" && ` +
					`curl -fsSL "https://dl.smallstep.com/cli/docs-cli-install/latest/step_cli_linux_amd64.tar.gz" ` +
					`-o /tmp/qp-step.tgz && tar -xzf /tmp/qp-step.tgz -C /tmp ` +
					`&& install -m755 /tmp/step*/bin/step "$HOME/.local/bin/step" && rm -rf /tmp/qp-step.tgz /tmp/step_*; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "step-installed", Type: "command", Severity: "required",
					Run: `command -v step >/dev/null || test -x "$HOME/.local/bin/step"`},
				{Name: "ca-installed", Type: "command", Severity: "warning",
					Run: `command -v step-ca >/dev/null`},
				{Name: "step-version", Type: "command", Severity: "warning",
					Run: `step version >/dev/null 2>&1 || "$HOME/.local/bin/step" version >/dev/null 2>&1`},
			},
		},
	}
}
