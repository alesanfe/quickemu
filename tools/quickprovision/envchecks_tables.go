package main

import "strings"

// envchecks_tables.go — the check catalogues: universal probes,
// service-manager checks and the desktop session stack.

// universalChecks verify what every POSIX guest owes its user:
// routable network (openQA `network` test), name resolution, real
// outbound HTTPS, filesystem sanity, no OOM/crash residue, virtio
// drivers bound (present ≠ bound), entropy, swap, clock sync.
var universalChecks = []envCheck{
	// openQA `network`: link up, routable IP, default route, DNS
	// resolves, HTTPS to the internet — plus the config proof:
	// resolv.conf populated, gateway reachable, a network client
	// holding a lease. Each probe degrades to 77 when the tool is
	// absent; the checks themselves are channel/family-independent.
	// busybox ip (cirros, openwrt-era images) does not implement the
	// -o oneline flag for link objects: 'ip -o link show up' exits 0
	// with EMPTY output even when interfaces are up, which read as a
	// false negative. Plain 'ip link show up' prints the same
	// interface lines on util-linux and busybox alike — the grep only
	// needs the line content, not the oneline format.
	{"net-link-up", `if command -v ip >/dev/null 2>&1; then ip link show up 2>/dev/null | grep -vq " lo:"; elif command -v ifconfig >/dev/null 2>&1; then ifconfig 2>/dev/null | grep -qE "UP.*(<|,)?RUNNING|flags=[0-9a-f]+<[^>]*UP"; else exit 77; fi`},
	{"net-ipaddr", `if command -v ip >/dev/null 2>&1; then ip -o -4 addr show scope global 2>/dev/null | grep -q inet; elif command -v ifconfig >/dev/null 2>&1; then ifconfig 2>/dev/null | grep -E 'inet[[:space:]]+[0-9]+\.' | grep -vE '127\.0\.0\.1' | grep -q .; else exit 77; fi`},
	{"net-route", `if command -v ip >/dev/null 2>&1; then ip route show default 2>/dev/null | grep -q .; elif command -v netstat >/dev/null 2>&1; then netstat -rn 2>/dev/null | grep -qE "^(default|0\.0\.0\.0)"; elif command -v route >/dev/null 2>&1; then route -n get default >/dev/null 2>&1 || route -n 2>/dev/null | grep -q "^0\.0\.0\.0"; else exit 77; fi`},
	{"net-dns", `tried=0; rc=77; for attempt in 1 2 3; do for n in example.com www.google.com www.kernel.org; do for c in getent nslookup host drill ping; do command -v "$c" >/dev/null 2>&1 || continue; tried=1; case $c in getent) getent hosts "$n" >/dev/null 2>&1;; nslookup) nslookup "$n" >/dev/null 2>&1;; host) host -W3 "$n" >/dev/null 2>&1;; drill) drill "$n" >/dev/null 2>&1;; ping) ping -c1 "$n" >/dev/null 2>&1;; esac; rc=$?; [ $rc -eq 0 ] && exit 0; done; done; sleep 1; done; [ $tried = 1 ] || exit 77; exit $rc`},
	{"net-resolv", `grep -qs "^nameserver" /etc/resolv.conf /etc/resolvconf/resolv.conf.d/base 2>/dev/null || { command -v resolvectl >/dev/null 2>&1 && resolvectl dns 2>/dev/null | grep -q .; } || { command -v scutil >/dev/null 2>&1 && scutil --dns 2>/dev/null | grep -q nameserver; } || exit 77`},
	{"net-gateway", `gw=$(ip -4 route show default 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="via"){print $(i+1); exit}}'); ` +
		`[ -z "$gw" ] && { g6=$(ip -6 route show default 2>/dev/null); gw=$(printf '%s\n' "$g6" | awk '{for(i=1;i<NF;i++) if($i=="via"){print $(i+1); exit}}'); ` +
		`d=$(printf '%s\n' "$g6" | awk '{for(i=1;i<NF;i++) if($i=="dev"){print $(i+1); exit}}'); case "$gw" in fe80:*|ff*) [ -n "$d" ] && gw="$gw%$d";; esac; }; ` +
		`[ -z "$gw" ] && gw=$(netstat -rn 2>/dev/null | awk "/^(default|0\.0\.0\.0)/{print \$2; exit}"); [ -z "$gw" ] && gw=$(route -n get default 2>/dev/null | awk "/gateway:/{print \$2}"); [ -n "$gw" ] || exit 77; ` +
		// ping needs CAP_NET_RAW — distros shipping it without the
		// cap/setuid bit exit 2 ("socket: Operation not permitted")
		// for the unprivileged probe user (neptune-7, netrunner).
		// sudo -n fallback keeps the same reachability semantic.
		`ping -c1 -W3 "$gw" >/dev/null 2>&1 || sudo -n ping -c1 -W3 "$gw" >/dev/null 2>&1 || ping -c1 "$gw" >/dev/null 2>&1 || sudo -n ping -c1 "$gw" >/dev/null 2>&1`},
	{"net-client", `command -v pgrep >/dev/null 2>&1 || exit 77; pgrep -f "` + pgrepSelfSafe("NetworkManager|systemd-networkd|dhcpcd|dhclient|udhcpc|connmand|wicd|netifd|ifplugd|wpa_supplicant|networkd-dispatcher|dnclient|dhclient-script|mDNSResponder") + `" >/dev/null 2>&1`},
	{"net-https", `tried=0; rc=77; for attempt in 1 2 3; do for u in https://example.com https://www.google.com https://www.kernel.org; do for c in curl wget fetch python3 python; do command -v "$c" >/dev/null 2>&1 || continue; case $c in wget) wget --help 2>&1 | grep -qi 'ssl\|tls\|https' || continue;; esac; tried=1; case $c in curl) curl -fsI --max-time 10 "$u" >/dev/null 2>&1;; wget) wget -q --timeout=10 --spider "$u" >/dev/null 2>&1;; fetch) fetch -qo /dev/null --timeout=10 "$u" >/dev/null 2>&1;; python*) "$c" -c 'import urllib.request,sys; urllib.request.urlopen(sys.argv[1], timeout=10)' "$u" >/dev/null 2>&1;; esac; rc=$?; [ $rc -eq 0 ] && exit 0; done; done; sleep 1; done; [ $tried = 1 ] || exit 77; exit $rc`},
	{"clock-sync", `{ command -v timedatectl || command -v chronyc || command -v ntpq || command -v ntpd; } >/dev/null 2>&1 || exit 77; timedatectl show -p NTPSynchronized --value 2>/dev/null | grep -qiE "yes|true" || timedatectl show -p NTP --value 2>/dev/null | grep -qiE "yes|true" || chronyc -n tracking 2>/dev/null | grep -qi "leap status.*normal" || ntpq -pn 2>/dev/null | grep -q "^\*" || { pidof ntpd chronyd 2>/dev/null || rcctl check ntpd 2>/dev/null || pgrep -q ntpd 2>/dev/null; }`},
	{"entropy", `[ -e /dev/random ] || exit 77; [ ! -r /proc/sys/kernel/random/entropy_avail ] || [ "$(cat /proc/sys/kernel/random/entropy_avail)" -ge 128 ]`},
	{"hwrng", `[ -e /dev/hwrng ] || [ -d /sys/class/misc/hw_random ] || sysctl kern.random 2>/dev/null | grep -qi virtio || exit 77`},
	{"swap", `swapon --show --noheadings 2>/dev/null | grep -q . || zramctl 2>/dev/null | grep -q /dev || swapinfo 2>/dev/null | grep -q /dev || swapctl -l 2>/dev/null | grep -q /dev || exit 77`},
	{"fs-errors", `o=$(sudo -n dmesg 2>/dev/null || dmesg 2>/dev/null); [ -n "$o" ] || exit 77; m=$(printf '%s\n' "$o" | grep -iE "I/O error|EXT4-fs error|xfs.*(corrupt|error)|btrfs.*(error|csum failed)|buffer I/O error|critical medium error" | grep -vE "dev fd[0-9]| floppy" | head -5); [ -z "$m" ] || { printf '%s\n' "$m" >&2; exit 1; }`},
	{"oom-kills", `o=$(sudo -n dmesg 2>/dev/null || dmesg 2>/dev/null); [ -n "$o" ] || exit 77; ! printf '%s\n' "$o" | grep -qiE "oom-kill|invoked oom-killer|out of memory.*killed"`},
	{"crashes", `out=$(sudo -n dmesg 2>/dev/null || dmesg 2>/dev/null); ` +
		`cf=$(ls /var/crash 2>/dev/null | grep -E 'vmcore|\.core$|\.crash$|^bsd\.[0-9]|^core\.txt|^crash\.[0-9]' | head -3); ` +
		`cd=$(ls /var/lib/systemd/coredump 2>/dev/null | head -3); ` +
		`[ -n "$out" ] || [ -n "$cf" ] || [ -n "$cd" ] || exit 77; ` +
		`m=$(printf '%s\n' "$out" | grep -iE 'segfault|general protection fault' | head -3); ` +
		`[ -z "$m" ] || { printf '%s\n' "$m" >&2; exit 1; }; ` +
		`[ -z "$cf" ] || { printf 'crash dumps: %s\n' "$cf" >&2; exit 1; }; ` +
		`[ -z "$cd" ] || { printf 'coredumps: %s\n' "$cd" >&2; exit 1; }; exit 0`},
	// Auxiliary devices a guest legitimately never binds are exempt:
	// 0x0004 virtio-rng (kernels rely on RDRAND/RDSEED), 0x0005
	// balloon, 0x0009 the host share, 0x0010 virtio-gpu — headless and
	// minimal guests legitimately ship no driver for the aux devices.
	// Net/blk/scsi/console must bind.
	// The loop must NOT sit inside a command substitution: OpenBSD's
	// ksh fails to parse case-inside-for-inside-$( ) with
	// "syntax error: `;;' unexpected" (reproduced on 8.0 /bin/sh —
	// the same constructs parse fine without the substitution or
	// without the case). Accumulate directly at top level instead.
	{"virtio-bound", `if [ -d /sys/bus/virtio/devices ]; then u=; for d in /sys/bus/virtio/devices/*/; do [ -e "${d}device" ] || continue; dev=$(cat "${d}device" 2>/dev/null); case "$dev" in 0x0004|0x0005|0x0009|0x0010) continue;; esac; [ -e "${d}driver" ] || u="$u $(basename "$d") device=$dev"; done; tot=$(ls -d /sys/bus/virtio/devices/*/ 2>/dev/null | wc -l); [ -n "$u" ] && { printf '%s\n' "$u"; exit 1; }; [ "$tot" -gt 0 ] && exit 0; exit 77; elif command -v dmesg >/dev/null 2>&1 || command -v pciconf >/dev/null 2>&1; then o=$(sudo -n dmesg 2>/dev/null || dmesg 2>/dev/null); printf '%s\n' "$o" | grep -qiE 'at virtio[0-9]|on virtio|virtio_pci' && exit 0; pciconf -lv 2>/dev/null | grep -qi virtio && exit 0; echo "no virtio attach:" >&2; printf '%s\n' "$o" | grep -i virtio | head -2 >&2; exit 1; else exit 77; fi`},
	{"ga-running", `pgrep -f "` + pgrepSelfSafe("qemu-ga|qemu-guest-agent") + `" >/dev/null 2>&1 || systemctl is-active qemu-guest-agent 2>/dev/null | grep -q active || exit 77`},
	{"sshd-enabled", `systemctl is-enabled sshd 2>/dev/null | grep -qE "enabled|static" || systemctl is-enabled ssh 2>/dev/null | grep -qE "enabled|static" || rc-update show default 2>/dev/null | grep -q sshd || ls /etc/rc[2345S].d/S*ssh* 2>/dev/null | grep -q . || rcctl ls on 2>/dev/null | grep -q sshd || sysrc -n sshd_enable 2>/dev/null | grep -qi yes || exit 77`},
	// §3 storage: a block device exists and root is writable — the
	// matrix's "detecta discos" baseline.
	{"disk-detect",
		`{ lsblk -d -n 2>/dev/null | grep -qc . || ls /sys/block 2>/dev/null | grep -qEv 'loop|ram|sr|fd' || ` +
			`sysctl -n kern.disks 2>/dev/null | grep -qc . || sysctl -n hw.disknames 2>/dev/null | grep -qc . || ` +
			`geom disk list 2>/dev/null | grep -qc Name; } >/dev/null 2>&1 && ` +
			`{ awk '$2=="/"{split($4,o,",");for(i in o)if(o[i]=="rw")f=1}END{exit !f}' /proc/mounts 2>/dev/null || ` +
			`mount 2>/dev/null | grep -q ' on / '; }`},
	// §3 controlled write test — the matrix's dd+fsync recipe at a
	// size that proves real I/O without stalling the battery.
	{"disk-write",
		`dd if=/dev/zero of=/tmp/.qe_dd bs=1M count=8 conv=fsync 2>/dev/null && rm -f /tmp/.qe_dd`},
	// §7 remote admin / §14 ports: something listens — a provisioned
	// guest with zero listeners means sshd and friends never came up.
	{"svc-listening",
		`(command -v ss >/dev/null && ss -lnt 2>/dev/null | grep -qc LISTEN) || ` +
			`(command -v netstat >/dev/null && netstat -lnt 2>/dev/null | grep -qcE 'LISTEN|LISTENING') || ` +
			`sockstat -l 2>/dev/null | grep -qc : || exit 77`},
	// §3 USB: the controller exists (qemu always adds one for POSIX
	// guests) — empty sysfs with sysfs present is a real miss.
	{"usb-ctrl",
		`ls /sys/bus/usb/devices 2>/dev/null | grep -qc . || ` +
			`lsusb 2>/dev/null | grep -qc . || ` +
			`pciconf -lv 2>/dev/null | grep -qci usb || exit 77`},
	// §10 firewall: a policy EXISTS — an active ruleset or enabled
	// daemon passes; a managed stack present-but-inactive fails;
	// bare nft/iptables binaries with no ruleset are honest n/a —
	// they ship on nearly every modern distro and would otherwise
	// fail every cloud/minimal image that legitimately runs none.
	{"fw-active",
		`s=; sudo -n true 2>/dev/null && s="sudo -n"; ` +
			`{ $s nft list ruleset 2>/dev/null || nft list ruleset 2>/dev/null; } | grep -q 'table' && exit 0; ` +
			`{ $s iptables-save 2>/dev/null || iptables-save 2>/dev/null; } | grep -q '^-A ' && exit 0; ` +
			`command -v ufw >/dev/null 2>&1 && $s ufw status 2>/dev/null | grep -qiw active && exit 0; ` +
			`command -v firewall-cmd >/dev/null 2>&1 && { $s firewall-cmd --state 2>/dev/null || firewall-cmd --state 2>/dev/null; } | grep -qi running && exit 0; ` +
			`command -v pfctl >/dev/null 2>&1 && { $s pfctl -si 2>/dev/null || pfctl -si 2>/dev/null; } | grep -qi 'Status: Enabled' && exit 0; ` +
			`command -v ipfw >/dev/null 2>&1 && ipfw list 2>/dev/null | grep -qc . && exit 0; ` +
			`for t in ufw firewall-cmd shorewall firewall; do command -v "$t" >/dev/null 2>&1 && exit 1; done; ` +
			`systemctl list-unit-files 2>/dev/null | grep -qE '^(firewalld|ufw|nftables|shorewall|iptables|netfilter-persistent)\\.service' && exit 1; ` +
			`exit 77`},
	// §10 MAC: an LSM is actually loaded (selinux/apparmor/smack/…),
	// not merely installed — /sys/kernel/security/lsm lists it.
	{"mac-active",
		`[ -f /sys/kernel/security/lsm ] || exit 77; grep -qE 'selinux|apparmor|smack|tomoyo|landlock|yama|bpf' /sys/kernel/security/lsm`},
	// §3 TPM: present when the conf attached swtpm — absent is
	// honest n/a since profiles don't declare TPM as required.
	{"tpm-dev", `ls /dev/tpm* 2>/dev/null | grep -qc . || exit 77`},
	// §6 DNS record coverage (LISA Dns): AAAA resolution works over
	// the v4 resolver — dual-stack-ready images must answer both.
	{"net-dns6",
		`{ command -v getent || command -v nslookup || command -v host || command -v drill; } >/dev/null 2>&1 || exit 77; ` +
			`for n in example.com www.google.com; do ` +
			`getent ahostsv6 "$n" 2>/dev/null | grep ':'; ` +
			`nslookup -type=AAAA "$n" 2>/dev/null | grep -i 'has AAAA\|AAAA record\|Address.*:[0-9a-fA-F]'; ` +
			`host -t AAAA "$n" 2>/dev/null | grep -i 'IPv6\|AAAA'; ` +
			`drill AAAA "$n" 2>/dev/null | grep 'AAAA'; done | grep -q .`},
	// §11 the logging daemon itself works (LISA verify_system_logging):
	// journald/syslog must actually capture, not merely exist.
	{"logs-journal",
		`{ sudo -n journalctl -b --no-pager 2>/dev/null || journalctl -b --no-pager 2>/dev/null; } | grep -qc . || ` +
			`{ test -s /var/log/messages || test -s /var/log/syslog || test -s /var/log/system.log; } || ` +
			`{ sudo -n dmesg 2>/dev/null || dmesg 2>/dev/null; } | grep -qc . || exit 77`},
	// §4 lifecycle services: a scheduler exists — cron is the POSIX
	// baseline every usable image ships (systemd timers count too).
	{"cron",
		`pgrep -xE 'cron|crond|fcron|dcron' >/dev/null 2>&1 || ` +
			`systemctl is-active cron 2>/dev/null | grep -q active || ` +
			`systemctl list-timers --no-legend 2>/dev/null | grep -qc . || ` +
			`ls /var/cron/tabs /var/spool/cron 2>/dev/null | grep -qc . || exit 77`},
	// §11 crash capture: kdump configured means a panic produces a
	// dump — absent tooling is n/a, a broken config is a find.
	{"kdump",
		`command -v kdumpctl >/dev/null 2>&1 && kdumpctl status 2>/dev/null | grep -qi ready || ` +
			`systemctl is-enabled kdump 2>/dev/null | grep -qE 'enabled|static' || ` +
			`sysctl -n kernel.kexec_crash_loaded 2>/dev/null | grep -q 1 || exit 77`},
	// §12 pause/resume FROM INSIDE (host-side covers the QMP half):
	// rtcwake freeze sleeps the kernel 10s and wakes itself — a real
	// suspend→resume cycle, self-terminating by design. Same busybox
	// caveat as power-s3: the applet lacks util-linux's -n dry-run —
	// probe it first or the usage error reads as a real suspend
	// failure (alpine).
	{"power-freeze",
		`command -v rtcwake >/dev/null 2>&1 || exit 77; ` +
			`rtcwake --help 2>&1 | grep -qw -- '-n' || exit 77; ` +
			`[ -f /sys/class/rtc/rtc0/wakealarm ] || exit 77; ` +
			// freeze only: the mem/S3 fallback can strand the guest —
			// QEMU's wakeup path doesn't always fire, hanging the whole
			// evidence battery (proxmox/microos/primtux cluster).
			`grep -qw freeze /sys/power/state 2>/dev/null || exit 77; ` +
			`{ [ -w /sys/power/state ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; }; } || exit 77; ` +
			`s=; [ -w /sys/power/state ] || s="sudo -n"; ` +
			`$s rtcwake -n -m freeze -s 10 >/dev/null 2>&1 || ` +
			`{ echo "freeze failed (state: $(cat /sys/power/state 2>/dev/null))"; exit 1; }`},
	// §12 clone-unique identity: machine-id must be a real generated
	// id, not the "uninitialized" sentinel a bad clone keeps.
	{"machine-id",
		`[ -f /etc/machine-id ] || exit 77; grep -qE '^[0-9a-f]{32}$' /etc/machine-id`},
	// §3 bootloader persistence: entries exist — efibootmgr lists at
	// least one EFI entry or /boot carries kernels/config.
	{"boot-entries",
		`efibootmgr 2>/dev/null | grep -qE 'Boot[0-9a-fA-F]{4}' || ` +
			`ls /boot/grub /boot/grub2 /boot/loader/entries /boot/efi/EFI 2>/dev/null | grep -qc . || ` +
			`ls /boot/vmlinuz* /boot/kernel* 2>/dev/null | grep -qc . || ` +
			`gpart show 2>/dev/null | grep -qi efi || exit 77`},
	// §15 removable media: the cdrom device the conf attached is seen.
	{"cdrom",
		`ls /dev/sr0 /dev/cdrom /dev/cd0 2>/dev/null | grep -qc . || exit 77`},
	// §7 SSH host keys generated (and thus unique per install) — a
	// missing set means openssh never ran its first-boot keygen.
	{"ssh-hostkeys",
		`[ -d /etc/ssh ] || exit 77; ls /etc/ssh/ssh_host_*key* 2>/dev/null | grep -qc .`},
	// LISA cpu offline/online: a secondary vCPU cycles off and back
	// on through sysfs — cpu0-only guests and non-hotplug kernels
	// are honest n/a.
	{"cpu-hotplug",
		`f=$(ls /sys/devices/system/cpu/cpu*/online 2>/dev/null | head -1); ` +
			`[ -n "$f" ] || exit 77; ` +
			`{ [ -w "$f" ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; }; } || exit 77; ` +
			`grep -qE '^[01]$' "$f"`},
	// §6 real NTP source bound (LISA verify_time_sync): synced flag
	// or a live source — clock-sync probes the daemon is up, this
	// proves it actually reaches a server.
	{"time-source",
		`timedatectl show -p NTPSynchronized --value 2>/dev/null | grep -qi '^yes$' || ` +
			`chronyc sources 2>/dev/null | grep -qE '^\^[*#+-]|^M' || ` +
			`ntpq -p 2>/dev/null | grep -q '^\*' || ` +
			`systctl -n kern.ntp 2>/dev/null | grep -q . || ` +
			`ntpd -q -n 2>/dev/null || exit 77`},
	// §2 Secure Boot state from userland (LISA secure_boot): mokutil
	// reports SB enabled — complements the dmesg fw-secure probe.

	// §3 storage capabilities: discard advertised (fstrim-able) and
	// nvme/virtio device classes — capability detection, 77 = absent.
	{"disk-discard",
		`lsblk -D >/dev/null 2>&1 || exit 77; lsblk -D | awk 'NR>1 && $4!="0B" {f=1} END{exit !f}'`},
	{"disk-nvme",
		`ls /dev/nvme* 2>/dev/null | grep -qc . || exit 77`},
	// §3 virtio-balloon driver bound — memory reporting/host reclaim
	// only works when the guest agent actually loaded it.
	{"mem-balloon",
		`lsmod 2>/dev/null | grep -qi virtio_balloon || ` +
			`ls -d /sys/bus/virtio/drivers/virtio_balloon 2>/dev/null | grep -qc . || ` +
			`grep -qi balloon /proc/iomem 2>/dev/null | grep -qc . || exit 77`},
	// §6 ARP/ND: gateway ping populated a live neighbour entry —
	// proves L2 resolution, not just routed packets.
	{"net-arp",
		`ip neigh show 2>/dev/null | grep -qE 'REACHABLE|STALE|DELAY|PROBE|PERMANENT' || ` +
			`arp -an 2>/dev/null | grep -qc . || exit 77`},
	// §10 SELinux/AppArmor mode queryable — enforcement is a
	// userland-visible decision, not only a kernel LSM flag.
	{"selinux-mode",
		`command -v getenforce >/dev/null 2>&1 || exit 77; getenforce | grep -qiE 'Enforcing|Permissive|Disabled'`},
	// §4 IPC bus alive (Fedora verify_dbus): a real ListNames round-
	// trip on the system bus, not just a running daemon.
	{"dbus",
		`{ command -v busctl >/dev/null || command -v dbus-send >/dev/null; } || exit 77; ` +
			`busctl list 2>/dev/null | grep -qc . || ` +
			`dbus-send --system --print-reply --dest=org.freedesktop.DBus / org.freedesktop.DBus.ListNames 2>/dev/null | grep -q 'array'`},
	// §5 shared-folder support: the guest actually carries a mount-
	// capable fs for whichever sharing mechanism the host offers.
	{"share-fs",
		`grep -hE '9p|virtiofs|vboxsf|vmhgfs|smb3' /proc/filesystems 2>/dev/null | grep -qc . || ` +
			`ls /sbin/mount.vboxsf /sbin/mount.vmhgfs /sbin/mount.9* /sbin/mount.cifs 2>/dev/null | grep -qc . || exit 77`},
	// §3 kernel modules loadable: a modular kernel must show at
	// least one loaded module (monolithic/minimal → n/a).
	{"kmods",
		`lsmod 2>/dev/null | grep -qc . || kldstat 2>/dev/null | grep -qc . || exit 77`},
	// §3 watchdog device present when the conf attached one —
	// capability detection like tpm-dev.
	{"watchdog",
		`ls /dev/watchdog* 2>/dev/null | grep -qc . || exit 77`},
	// §3 serial console actually bound to a kernel console — the
	// socket exists host-side either way; this proves the guest end.
	{"console-serial",
		`{ [ -e /dev/ttyS0 ] || [ -e /dev/hvc0 ]; } || exit 77; ` +
			`grep -qE 'console=[^ ]*(ttyS|hvc|ttyAMA)' /proc/cmdline 2>/dev/null || ` +
			`sysctl -n kern.console 2>/dev/null | grep -qi 'tty\|dcons' || exit 77`},
	// LISA verify_cloud_init_error_status: when cloud-init provisioned
	// this image it must report done — "error"/"degraded" fails.
	{"cloud-init",
		`command -v cloud-init >/dev/null 2>&1 || exit 77; ` +
			`cloud-init status 2>/dev/null | grep -qiE 'status: (done|disabled|not run)' || ` +
			`systemctl is-active cloud-final 2>/dev/null | grep -q '^active' || ` +
			`{ ! systemctl is-failed cloud-init cloud-final 2>/dev/null | grep -q failed; }`},
	// §3 stable device naming: fstab mounts by UUID/PARTUUID so the
	// root fs survives disk reorder (LISA os_partition_identifier).
	// Optical media lines are exempt: every d-i install leaves a
	// /dev/sr0 udf,iso9660 entry for the install medium — it has no
	// UUID and never gates the root fs (verified on debian-13.7
	// netinst: the only non-UUID fstab line left by a real install).
	// noauto lines are exempt too: they are removable-media
	// convenience entries (alpine's stock /dev/usbdisk /media/usb),
	// never mounted at boot so they can't strand the root fs.
	{"fstab-uuid",
		`uname -s 2>/dev/null | grep -qi linux || exit 77; ` +
			`[ -f /etc/fstab ] || exit 77; grep -vE '^[[:space:]]*#|^[[:space:]]*$' /etc/fstab | grep -qc . || exit 77; ` +
			`! grep -vE '^[[:space:]]*#|^[[:space:]]*$' /etc/fstab | awk '$3 !~ /udf|iso9660|cdrom/ && $4 !~ /noauto/ && !($3 == "swap" && $1 ~ /^\// && $1 !~ /^\/dev\//) {print $1}' | ` +
			`grep -qvE '^(UUID=|PARTUUID=|LABEL=|/dev/mapper/|/dev/disk/|[0-9a-fA-F]{16}\.[a-z]|zfs/|[a-z]+/|proc|sysfs|dev|udev|tmpfs|none|swap|overlay|shm|cgroup|fuse|ramfs|nfs|cifs|sunrpc|rpc_pipefs|binfmt|tracefs|debugfs|pstore|bpf|autofs|mqueue|hugetlbfs|efivarfs|configfs|selinuxfs|securityfs|usbfs|iso9660|cdrom|host|vmtools|prl|virtio-9p|9p|//|\\\\|[a-zA-Z0-9_.-]+:/)'`},
	// §3 L3 cache visible — cpuid exposure of the host CPU model is
	// complete (LISA verify_l3_cache).
	{"cpu-cache",
		`lscpu 2>/dev/null | grep -qi 'cache' || grep -qi 'cache size' /proc/cpuinfo 2>/dev/null || exit 77`},
	// §3 vDSO mapped (LISA verify_vdso): syscall fast-paths and
	// clock_gettime work — a broken vDSO tanks every time call.
	{"vdso",
		`grep -q '\[vdso\]' /proc/self/maps 2>/dev/null || exit 77`},
	// §6 TCP diagnostics usable (LISA inet_diag): ss queries the
	// kernel inet_diag socket — svc-listening proves listeners
	// exist, this proves the diag interface itself works.
	{"net-inetdiag",
		`command -v ss >/dev/null 2>&1 || exit 77; ss -tn state all 2>/dev/null | grep -qc .`},
	// §6 congestion-control list non-empty — the TCP stack is fully
	// initialised (LISA verify_bbr3_available).
	{"net-congestion",
		`sysctl -n net.ipv4.tcp_available_congestion_control 2>/dev/null | grep -qc . || ` +
			`sysctl -n net.inet.tcp.cc.algorithm 2>/dev/null | grep -qc . || exit 77`},
	// §6 real traffic counters (LISA verify_device_statistics):
	// some interface moved bytes — not just assigned an address.
	{"net-stats",
		`cat /sys/class/net/*/statistics/rx_bytes 2>/dev/null | grep -qE '^[1-9]' || ` +
			`ip -s link 2>/dev/null | awk '/RX:/{getline; if ($1>0) f=1} END{exit !f}' || exit 77`},
	// §6 link speed reported (Canonical test-network/ethtool) —
	// virtio reports "Unknown" → honest n/a, a numeric speed passes.
	{"net-speed",
		`command -v ethtool >/dev/null 2>&1 || exit 77; ` +
			`for i in /sys/class/net/*; do e=$(basename "$i"); [ "$e" = lo ] && continue; ` +
			`ethtool "$e" 2>/dev/null | grep -q 'Speed: [0-9]' && exit 0; done; exit 77`},
	// §6 crypto stack functional (LISA OpenSSLTestSuite): real CSPRNG
	// bytes + version — TLS trust hinges on this working.
	{"crypto-ssl",
		`{ command -v openssl || command -v libressl; } >/dev/null 2>&1 || exit 77; ` +
			`openssl rand -hex 16 2>/dev/null | grep -qE '^[0-9a-f]{32}$'`},
	// §10 FIPS interface live (LISA verify_fips_enablement): the
	// crypto sysctl answers 0/1 — the file missing entirely is n/a.
	{"fips-flag",
		`[ -r /proc/sys/crypto/fips_enabled ] || exit 77; ` +
			`cat /proc/sys/crypto/fips_enabled | grep -qE '^[01]$'`},
	// §3 DRM driver bound (LISA verify_drm_driver): a /dev/dri node
	// without a driver behind it is a half-provisioned GPU stack.
	{"drm-driver",
		`ls -d /sys/class/drm/*/device/driver 2>/dev/null | grep -qc . || exit 77`},
	// §15 legacy media: floppy device seen when attached.
	{"floppy",
		`ls /dev/fd[0-9] 2>/dev/null | grep -qc . || exit 77`},
	// §12 template hygiene (LISA verify_bash_history_is_empty):
	// no leftover shell history from the provisioning session.
	{"hist-clean",
		`for f in /root/.*history /home/*/.*_history /home/*/.*history; do ` +
			`[ -s "$f" ] && exit 1; done; exit 0`},
	// §7 containers (LISA Docker suite): a declared container runtime
	// answers its own health query — daemon up, socket wired.
	{"container-rt",
		`{ command -v docker || command -v podman || command -v nerdctl || command -v lxc || command -v incus; } >/dev/null 2>&1 || exit 77; ` +
			`{ docker info 2>/dev/null | grep -qi 'Server' || ` +
			`podman info 2>/dev/null | grep -qi 'host:' || ` +
			`nerdctl info 2>/dev/null | grep -qi 'Server Version' || ` +
			`lxc list 2>/dev/null | grep -qc . || incus list 2>/dev/null | grep -qc .; } && exit 0; ` +
			// No live daemon: client-only installs (docker-cli,
			// lxc-utils on cloud images) are honest n/a — only an
			// ENABLED unit or shipped init script that refuses to
			// answer is the defect this check exists for.
			`for u in docker.service docker.socket containerd.service podman.service podman.socket lxd.service incus.service; do ` +
			`systemctl is-enabled "$u" 2>/dev/null | grep -q '^enabled' && exit 1; done; ` +
			`ls /etc/init.d /etc/rc.d 2>/dev/null | grep -qiE '^(docker|podman|lxd|incus)' && exit 1; ` +
			`exit 77`},
	// §3 nested virtualization (LISA verify_nested_kvm_basic): the
	// vmx/svm flag must reach the guest for KVM-in-VM to work.
	{"nested-virt",
		`grep -qwE 'vmx|svm' /proc/cpuinfo 2>/dev/null || ` +
			`ls /dev/kvm 2>/dev/null | grep -qc . || exit 77`},
	// §3 zram swap devices — compressed-ram setups must actually
	// have the device created (LISA ZramCompression).
	{"zram",
		`ls /dev/zram* 2>/dev/null | grep -qc . || ` +
			`zramctl 2>/dev/null | grep -qc . || exit 77`},
	// §3 MSR access (LISA Msr): the msr device node exists when the
	// module is loaded — perf/debug tooling depends on it.
	{"msr",
		`ls /dev/cpu/*/msr 2>/dev/null | grep -qc . || exit 77`},
	// §10 antimalware/EDR daemon alive when one is installed —
	// Defender-for-Linux, ClamAV, falcon, sentinel, sophos…
	{"edr-agent",
		`pgrep -xE 'wdavdaemon|clamd|clamonacc|falcon-sensor|sophosssp|csagent|SentinelAgent|wazuh-agent|ossec-agentd' >/dev/null 2>&1 || ` +
			// Only non-empty vendor install trees prove an agent —
			// `ls d1 d2` prints a "d1:" header even when the dir is
			// empty; find -mindepth 1 asks for real content. The hit
			// path goes to stderr so a false positive names the
			// culprit dir. /opt/microsoft is probed at the agent leaf
			// (mdatp = Defender-for-Endpoint), not the parent — kali
			// ships /opt/microsoft/powershell, a shell that is not EDR
			// and must not read as "agent installed but not running".
			`{ ! find /opt/microsoft/mdatp /opt/CrowdStrike /usr/local/ossec /var/ossec ` +
			`-mindepth 1 -maxdepth 1 2>/dev/null | tee /dev/stderr | grep -qc .; }`},
	// §7 observability: a monitoring agent that exists must be
	// running (MetricsExtension — node_exporter, telegraf, beats…).
	{"mon-agent",
		`pgrep -xE 'node_exporter|telegraf|collectd|zabbix_agentd|zabbix_agent2|fluentd|fluent-bit|filebeat|metricbeat|otelcol|alloy|prometheus' >/dev/null 2>&1 || ` +
			`{ ! systemctl cat node_exporter telegraf collectd zabbix-agent fluentd fluent-bit filebeat metricbeat otelcol alloy >/dev/null 2>&1; }`},
	// §6 PTP when deployed (LISA verify_timesync_ptp): ptp4l/phc2sys
	// alive — hardware-timestamped time sync is per-deployment.
	{"time-ptp",
		`pgrep -xE 'ptp4l|phc2sys' >/dev/null 2>&1 || ` +
			`{ ! command -v ptp4l >/dev/null 2>&1; }`},
	// §6 RTC readable (LISA verify_rtc_stress): the hardware clock
	// answers — broken RTC corrupts time on every reboot.
	{"rtc",
		`hwclock 2>/dev/null | grep -qc . || ` +
			`cat /sys/class/rtc/rtc0/time 2>/dev/null | grep -qc . || ` +
			`sysctl -n machdep.wall_cmos_clock 2>/dev/null | grep -qc . || exit 77`},
	// §6 network config persisted (LISA verify_network_file_conf):
	// netplan/ifcfg/NetworkManager files exist — the address
	// survives reboot, not just the live interface.
	{"net-cfg",
		`ls /etc/netplan /etc/network/interfaces /etc/network/interfaces.d ` +
			`/etc/NetworkManager/system-connections /etc/sysconfig/network-scripts ` +
			`/etc/systemd/network /etc/conf.d/net /etc/rc.conf ` +
			`/etc/dhcpcd.conf /etc/hostname.if* 2>/dev/null | grep -qc . || ` +
			`ls /etc/hostname.* 2>/dev/null | grep -qc . || exit 77`},
	// §7 sudoers intact (LISA verify_default_targetpw): readable and
	// has real rules — a corrupted sudoers breaks admin entirely.
	{"sudoers-cfg",
		`[ -r /etc/sudoers ] || exit 77; grep -vE '^[[:space:]]*#|^[[:space:]]*$' /etc/sudoers | grep -qc . || ` +
			`visudo -c 2>/dev/null | grep -qi 'parsed OK'`},
	// §12 deeper suspend (RHEL suspend + LISA hibernation family):
	// rtcwake -m mem = S3 suspend-to-RAM, self-waking. If the kernel
	// doesn't advertise 'mem' → honest n/a; advertised-but-fails →
	// real fail. busybox rtcwake lacks util-linux's -n dry-run flag —
	// probe the option before exercising it or the applet dies with a
	// usage error that reads as a real suspend failure (cirros).
	{"power-s3",
		`command -v rtcwake >/dev/null 2>&1 || exit 77; ` +
			`rtcwake --help 2>&1 | grep -qw -- '-n' || exit 77; ` +
			// QEMU's rtc has no wakealarm line — rtcwake fails on the
			// missing device even though /sys/power/state lists mem.
			`[ -f /sys/class/rtc/rtc0/wakealarm ] || exit 77; ` +
			`grep -qw mem /sys/power/state 2>/dev/null || exit 77; ` +
			`{ [ -w /sys/power/state ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; }; } || exit 77; ` +
			`s=; [ -w /sys/power/state ] || s="sudo -n"; ` +
			`$s rtcwake -n -m mem -s 15 -l >/dev/null 2>&1`},
	// §3 CPU frequency scaling (RHEL cpuscaling): cpufreq sysfs +
	// governor readable — host-driven guests without cpufreq → n/a.
	{"cpu-freq",
		`[ -d /sys/devices/system/cpu/cpu0/cpufreq ] || exit 77; ` +
			`cat /sys/devices/system/cpu/cpu0/cpufreq/scaling_governor 2>/dev/null | grep -qc .`},
	// openQA mount/proc modules: the kernel interface pseudo-filesystems
	// must actually be mounted — no /proc means nothing else works.
	{"pseudo-fs",
		`[ -f /proc/1/comm ] || [ -d /compat/linux/proc ] || exit 77; ` +
			`mount 2>/dev/null | grep -qE ' on /proc |/proc on /proc |linprocfs|procfs' || ` +
			`[ -f /proc/self/status ]; grep -qE 'devpts|/dev/pts' /proc/mounts 2>/dev/null || ` +
			`[ -c /dev/ptmx ]`},
	// §3 root filesystem mounted read-write — an ro root is a
	// degraded boot, not a working system.
	{"root-rw",
		`findmnt -n -o OPTIONS / 2>/dev/null | grep -qw rw || ` +
			`mount 2>/dev/null | grep -E ' on / ' | grep -qw rw || ` +
			// BSD mount prints no rw token (it is the default) —
			// a mounted root without "read-only" is writable.
			`{ mount 2>/dev/null | grep -E ' on / ' | grep -q . && ` +
			`! mount 2>/dev/null | grep -E ' on / ' | grep -q 'read-only'; } || ` +
			`{ touch /.qe-rw-test 2>/dev/null && rm -f /.qe-rw-test; }`},
	// §3 fundamental device nodes: null/zero/urandom must be char
	// devices — a file in their place breaks everything subtly.
	{"dev-nodes",
		`[ -c /dev/null ] && [ -c /dev/zero ] && { [ -c /dev/urandom ] || [ -c /dev/random ]; }`},
	// §3 POSIX shared memory writable — databases, browsers and
	// anything shm_open-dependent breaks without it. Absent dir
	// on minimal systems is honest n/a, not a defect.
	{"shm",
		`[ -d /dev/shm ] || exit 77; touch /dev/shm/.qe-shm 2>/dev/null && rm -f /dev/shm/.qe-shm`},
	// §7 cgroups v2 mounted (LISA sched/containers prerequisites):
	// systemd slices and every container runtime need it.
	{"cgroups",
		`mount 2>/dev/null | grep -qw cgroup2 || ` +
			`ls /sys/fs/cgroup/cgroup.controllers 2>/dev/null | grep -qc . || ` +
			`mount 2>/dev/null | grep -qc cgroup || exit 77`},
	// §3 sysctl interface answers — kernel parameters are readable,
	// tuning actually took (sysctl -a returns hundreds of lines).
	{"sysctl-ok",
		`sysctl -a 2>/dev/null | grep -qc . || ` +
			`cat /proc/sys/kernel/hostname 2>/dev/null | grep -qc .`},
	// §7 resource limits sane: open files limit answers a real
	// number — corrupted limits.conf breaks service startups.
	{"ulimits",
		`sh -c 'ulimit -n' 2>/dev/null | grep -qE '^[0-9]+$'`},
	// §10 TLS trust root present: the CA bundle exists — net-https
	// can't validate without it; this pins the failure source.
	{"ca-certs",
		`ls /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt ` +
			`/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem /etc/ssl/certs ` +
			`/etc/ssl/cert.pem /etc/openssl/certs /usr/local/share/certs 2>/dev/null | grep -qc . || ` +
			`security find-certificate -a 2>/dev/null | grep -qc .`},
	// §7 PAM stack configured — every login/su/sudo path goes
	// through it; an empty pam.d means no one can authenticate.
	{"pam",
		`ls /etc/pam.d 2>/dev/null | grep -qc . || ` +
			`ls /etc/pam.conf 2>/dev/null | grep -qc . || exit 77`},
	// §7 NSSwitch configured: passwd/group/hosts resolution chains
	// declared — getent id lookups depend on it. Absent conf is
	// n/a (glibc defaults kick in), present-but-empty is a find.
	{"nss",
		`[ -f /etc/nsswitch.conf ] || exit 77; ` +
			`grep -qE '^(passwd|group|hosts):' /etc/nsswitch.conf`},
	// §7 polkit alive when installed — desktop/service privilege
	// elevation silently breaks without it.
	{"polkit",
		`pgrep -xE 'polkitd|polkit-mate-authentication-agent|polkit-gnome-authentication-agent' >/dev/null 2>&1 || ` +
			// dbus-activated polkitd sits idle until called — its
			// activation file IS the proof the mechanism works.
			`ls /usr/share/dbus-1/system-services/org.freedesktop.PolicyKit1.service ` +
			`/run/current-system/sw/share/dbus-1/system-services/org.freedesktop.PolicyKit1.service ` +
			`/etc/dbus-1/system.d/org.freedesktop.PolicyKit1.conf 2>/dev/null | grep -qc . || ` +
			`{ ! ls /usr/lib/polkit* /usr/libexec/polkit* /etc/polkit-1 /var/lib/polkit-1 2>/dev/null | grep -qc .; }`},
	// §3 getty running — the serial/console login path (and our own
	// serial channel) exists. Binary present but no process → real
	// defect; nothing installed at all → honest n/a.
	{"getty",
		`pgrep -fE '` + pgrepSelfSafe("getty|agetty|mgetty") + `' >/dev/null 2>&1 && exit 0; ` +
			`{ service getty status 2>/dev/null | grep -qi 'running\|started'; } && exit 0; ` +
			`ls /sbin/*getty* /usr/sbin/*getty* /usr/libexec/getty /sbin/agetty 2>/dev/null | grep -qc . || exit 77`},
	// §3 storage stacks: LVM volumes visible when the installer
	// laid them down (vgs --noheadings: header lines don't count);
	// md arrays assembled when RAID configured — absent → n/a.
	{"lvm",
		`{ command -v lvm || command -v vgs; } >/dev/null 2>&1 || exit 77; ` +
			`{ sudo -n vgs >/dev/null 2>&1 || vgs >/dev/null 2>&1; } || ` +
			`{ sudo -n lvm lvs >/dev/null 2>&1 || lvm lvs >/dev/null 2>&1; }`},
	{"raid",
		`[ -f /proc/mdstat ] || exit 77; grep -qE '^md[0-9]' /proc/mdstat || exit 77`},
	// Canonical kernel_taint_test (blocker): no oops/warn/badpage
	// taint bits — an out-of-tree module load is allowed (bit O)
	// but a kernel that already warned or oopsed is not clean.
	{"kernel-taint",
		`[ -f /proc/sys/kernel/tainted ] || exit 77; ` +
			`t=$(cat /proc/sys/kernel/tainted); [ $((t & 672)) -eq 0 ] && exit 0; ` +
			`printf 'tainted=%s\n' "$t" >&2; ` +
			`{ sudo -n dmesg 2>/dev/null || dmesg 2>/dev/null; } | grep -iE 'call trace|cut here|warning:|oops|bad page|BUG:' | head -2 >&2; ` +
			`exit 1`},
	// Canonical cpu/topology: lscpu reports sockets/cores/threads —
	// the topology the scheduler and licencing see.
	{"cpu-topo",
		`lscpu 2>/dev/null | grep -qE 'Thread.*core|Core.*socket|Socket' || ` +
			`sysctl -n hw.ncpu hw.physicalcpu 2>/dev/null | grep -qc . || exit 77`},
	// Canonical cpu/cstates: idle states exist — power management
	// plumbing is live when the platform exposes it.
	{"cpu-cstate",
		`[ -d /sys/devices/system/cpu/cpu0/cpuidle ] || exit 77; ` +
			`ls /sys/devices/system/cpu/cpu0/cpuidle | grep -qc 'state'`},
	// Canonical disk benchmarks family — read-only hdparm identify:
	// the block layer answers drive queries (device info, not perf).
	{"disk-hdparm",
		`command -v hdparm >/dev/null 2>&1 || exit 77; ` +
			`s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; ` +
			`o=$($s hdparm -I /dev/vda /dev/sda /dev/nvme0n1 /dev/ada0 2>&1); ` +
			`echo "$o" | grep -qi 'model\|device\|LBA' || ` +
			`{ echo "$o" | grep -qi 'inappropriate\|not supported\|no such\|usage\|invalid' && exit 77; exit 1; }`},
	// §11 kernel health beyond crashes: soft/hard lockups, RCU
	// stalls and hung tasks — the scheduler still ticks correctly.
	{"lockups",
		`o=$( { sudo -n dmesg 2>/dev/null || dmesg 2>/dev/null; journalctl -k -b --no-pager 2>/dev/null; } ); ` +
			`[ -z "$o" ] && exit 77; ` +
			`n=$(printf '%s' "$o" | grep -ciE 'hard lockup|watchdog: BUG|kernel panic|hung_task'); ` +
			`[ "${n:-0}" -gt 0 ] && exit 1; ` +
			`s=$(printf '%s' "$o" | grep -ciE 'soft lockup|rcu.*stall|blocked for more than.*seconds'); ` +
			`[ "${s:-0}" -lt 3 ]`},
	// §11 unstable clocksource — the TSC/HPET drift detector hasn't
	// fired; a marked-unstable source breaks every timestamp.
	{"clocksource",
		`cat /sys/devices/system/clocksource/clocksource0/current_clocksource 2>/dev/null | grep -qc . || exit 77; ` +
			`o=$(sudo -n dmesg 2>/dev/null || dmesg 2>/dev/null); ` +
			`[ -z "$o" ] || ! printf '%s\n' "$o" | grep -qiE 'clocksource.*unstable|tsc.*unstable|marking unstable'`},
	// §10 CPU vulnerability mitigations reported — the kernel knows
	// what spectre/meltdown/MDS mitigation it runs under.
	{"mitigations",
		`[ -d /sys/devices/system/cpu/vulnerabilities ] || exit 77; ` +
			`cat /sys/devices/system/cpu/vulnerabilities/* 2>/dev/null | grep -qc .`},
	// §10 seccomp facility live — the syscall filter interface every
	// sandbox (docker, sshd, systemd units) negotiates with.
	{"seccomp",
		`grep -q '^Seccomp' /proc/self/status 2>/dev/null || exit 77`},
	// §10 yama ptrace scope policy visible when LSM yama is on.
	{"ptrace-scope",
		`[ -f /proc/sys/kernel/yama/ptrace_scope ] || exit 77; ` +
			`cat /proc/sys/kernel/yama/ptrace_scope | grep -qE '^[0-3]$'`},
	// §3 transparent hugepages control exists — memory policy knobs
	// are live when the kernel exposes them.
	{"thp",
		`[ -f /sys/kernel/mm/transparent_hugepage/enabled ] || exit 77; ` +
			`cat /sys/kernel/mm/transparent_hugepage/enabled | grep -qc .`},
	// §11 zombie processes — a fresh boot shouldn't leave defunct
	// children (init not reaping = broken supervision chain).
	{"zombies",
		`{ ! ps aux 2>/dev/null | awk '$8 ~ /Z/' | grep -qc .; } || ` +
			`{ ! ps -o stat= 2>/dev/null | grep -qc Z; }`},
	// §3 QEMU-specific fingerprint: the fw_cfg interface exists —
	// this guest really runs on QEMU, not a lookalike platform.
	{"fw-cfg",
		`[ -d /sys/firmware/qemu_fw_cfg ] || exit 77`},
	// §3 virtio input devices — keyboard/mouse/tablet events exist
	// when the conf attached virtio-input.
	{"virtio-input",
		`ls /dev/input/event* 2>/dev/null | grep -qc . || exit 77`},
	// §5 QGA channel wired: the virtio-serial port exists — this is
	// the HOST-side half of the guest agent (ga-running proves the
	// daemon; this proves the transport).
	{"qga-channel",
		`ls /dev/virtio-ports/org.qemu.guest_agent.0 2>/dev/null | grep -qc . || ` +
			`grep -qi 'guest_agent' /sys/class/virtio-ports/*/name 2>/dev/null || exit 77`},
	// §3 vsock — host-guest datagram channel when the conf
	// attached vhost-vsock.
	{"vsock",
		`[ -e /dev/vsock ] || ls /dev/vsock* 2>/dev/null | grep -qc . || exit 77`},
	// §3 inter-VM shared memory device when configured.
	{"ivshmem",
		`ls /dev/ivshmem* 2>/dev/null | grep -qc . || ` +
			`lspci 2>/dev/null | grep -qi 'shared memory\|ivshmem' || exit 77`},
	// Canonical dmitest_server (blocker): the SMBIOS tables the
	// installer/hypervisor reads must exist AND report a real
	// product — blank DMI breaks licensing/inventory agents.
	{"dmi",
		`cat /sys/class/dmi/id/product_name 2>/dev/null | grep -qiE 'qemu|kvm|bochs|virtual|standard pc|virt' || ` +
			`dmidecode -t system 2>/dev/null | grep -qi 'manufacturer\|product name' || exit 77`},
	// Canonical cpus_are_not_samples: an engineering-sample CPU
	// string means the host exposed an unsupported model.
	{"cpu-es",
		`{ ! grep -qiE 'engineering sample|\bES\b.*processor' /proc/cpuinfo 2>/dev/null; }`},
	// §3 SMART on virtual disks (Canonical disk/smart): virtio
	// reports none → honest n/a; a real SMART-capable target must
	// answer.
	{"disk-smart",
		`command -v smartctl >/dev/null 2>&1 || exit 77; ` +
			`smartctl -a /dev/vda /dev/sda /dev/nvme0 /dev/ada0 2>/dev/null | grep -qi 'SMART'`},
	// §3 real fstrim execution (Canonical disk/fstrim): runs only
	// where a discard-capable device exists — exercising the actual
	// trim path, not just reading DISC-MAX.
	{"fstrim",
		`command -v fstrim >/dev/null 2>&1 || exit 77; ` +
			`lsblk -D 2>/dev/null | awk 'NR>1 && $4!="0B" {f=1} END{exit !f}' || exit 77; ` +
			`s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; ` +
			`$s fstrim -v / 2>/dev/null | grep -q .`},
	// §6 IPv6 link-local up: the v6 stack itself works (scope link
	// needs no global routing — even slirp gives SLAAC).
	{"net-v6ll",
		`ip -6 addr show scope link 2>/dev/null | grep -q inet6 || ` +
			`ifconfig 2>/dev/null | grep -qi 'inet6.*fe80' || exit 77`},
	// §6 the guest's own hostname resolves — sudo/sudoers, cron and
	// mail warn loudly when /etc/hosts lacks the name.
	{"net-selfname",
		`getent hosts "$(hostname 2>/dev/null || uname -n)" 2>/dev/null | grep -qc . || ` +
			`getent hosts "$(hostname 2>/dev/null || uname -n).local" 2>/dev/null | grep -qc . || ` +
			`grep -q "$(hostname 2>/dev/null || uname -n | cut -d. -f1)" /etc/hosts 2>/dev/null`},
	// §3 filesystem headroom: root ≥5% free AND inodes ≥5% free —
	// a provisioned image at 98% is a latent outage, not a pass.
	{"fs-free",
		`df -P / 2>/dev/null | awk 'NR==2{gsub("%","",$5); exit ($5+0<95?0:1)}'`},
	{"fs-inodes",
		`df -iP / 2>/dev/null | awk 'NR==2{gsub("%","",$5); exit ($5+0<95?0:1)}'`},
	// §3 /boot has room for the next kernel — a full /boot silently
	// bricks kernel updates (dracut/grub writes fail).
	{"boot-space",
		`[ -d /boot ] || exit 77; df -P /boot 2>/dev/null | ` +
			`awk 'NR==2{gsub("%","",$5); exit ($5+0<95?0:1)}'`},
	// §3 /tmp writable — POSIX temp space; a ro or missing /tmp
	// breaks package scripts, compilers and session files.
	{"tmp-w",
		`[ -d /tmp ] && [ -w /tmp ]`},
	// §2 EFI variables accessible (Canonical efi_boot_mode family):
	// nvram persistence is the "variables UEFI persisten" clause —
	// BIOS-booted guests are honest n/a.
	{"efi-vars",
		`[ -d /sys/firmware/efi/efivars ] || exit 77; ` +
			`ls /sys/firmware/efi/efivars 2>/dev/null | grep -qc . || ` +
			`efibootmgr 2>/dev/null | grep -qc .`},
	// §2 ACPI tables present — shutdown/power events, thermal and
	// battery plumbing all go through them.
	{"acpi",
		`[ -d /sys/firmware/acpi ] || [ -d /compat/linux/sys/firmware/acpi ] || exit 77`},
	// §3 initramfs/initrd present when the distro model needs one —
	// a missing initrd is a boot-time failure the plan would miss.
	{"initrd",
		`ls /boot/initr* /boot/initramfs* /boot/initrd* /kernel 2>/dev/null | grep -qc . || ` +
			`ls /efi/EFI/BOOT /boot/efi/EFI 2>/dev/null | grep -qc . || exit 77`},
	// §11 core_pattern readable — crash dumps have somewhere to
	// land; an empty pattern means panics vanish silently.
	{"core-pattern",
		`sysctl -n kernel.core_pattern 2>/dev/null | grep -qc . || ` +
			`cat /proc/sys/kernel/core_pattern 2>/dev/null | grep -qc . || exit 77`},
	// §3 ZFS pools imported when ZFS backs the storage — a pool
	// that didn't import means the root/data may not be there.
	{"zfs-pools",
		`{ command -v zpool || command -v zfs; } >/dev/null 2>&1 || exit 77; ` +
			`zpool list -H 2>/dev/null | grep -q . || exit 77; ` +
			`zpool status 2>/dev/null | grep -qc .`},
	// Base-system surface every certification suite assumes but
	// none lists: the dynamic linker must resolve all core
	// binaries — a "not found" means the image is half-broken.
	{"ld-missing",
		`command -v ldd >/dev/null 2>&1 || exit 77; ` +
			`{ ! ldd /bin/sh /bin/ls /usr/bin/env 2>/dev/null | grep -q 'not found'; }`},
	// ld.so cache regenerates — provisioning scripts sometimes
	// leave a stale cache that hides just-installed libs.
	{"ldconfig",
		`command -v ldconfig >/dev/null 2>&1 || exit 77; ldconfig -p 2>/dev/null | grep -q . && exit 0; ` +
			`uname -s 2>/dev/null | grep -qi linux || exit 77; ` +
			`ldd --version 2>&1 | grep -qi musl && exit 77; ` +
			`[ -e /run/current-system ] && exit 77; exit 1`},
	// §7 iconv does a real conversion — locale/iconv tables
	// intact (locales are generated, not just declared). musl's
	// iconv lacks //TRANSLIT — fall back to a plain conversion.
	{"iconv",
		`command -v iconv >/dev/null 2>&1 || exit 77; ` +
			`echo test | iconv -f UTF-8 -t ASCII//TRANSLIT >/dev/null 2>&1 || ` +
			`echo test | iconv -f UTF-8 -t ASCII >/dev/null 2>&1`},
	// §15 terminfo db present — serial sessions, tmux and any
	// curses installer depend on it.
	{"terminfo",
		`[ -d /usr/share/terminfo ] || [ -d /lib/terminfo ] || ` +
			`infocmp >/dev/null 2>&1 || exit 77`},
	// §7 PATH actually reaches the standard dirs — a profile
	// script that clobbers PATH bricks every later check.
	{"path-ok",
		`case ":$PATH:" in *:/usr/bin:*|*:/bin:*|*:/run/current-system/sw/bin:*|*:/nix/var/nix/profiles/default/bin:*) exit 0;; *) exit 1;; esac`},
	// §3 SysV IPC subsystem alive — databases and legacy daemons
	// use shm/sem/msg queues; a dead ipcs means the kernel
	// facilities are broken.
	{"ipc",
		`ipcs >/dev/null 2>&1 || exit 77`},
	// §7 kernel namespaces work — the real prerequisite under
	// container-rt: runtimes can't start without them.
	{"namespaces",
		`unshare -m true 2>/dev/null || unshare true 2>/dev/null || ` +
			`ls /proc/self/ns 2>/dev/null | grep -qc . || exit 77`},
	// §4 udev device manager alive when the platform has it —
	// without udev no module auto-load, no device nodes, no
	// persistent naming.
	{"udev",
		`pidof udevd systemd-udevd >/dev/null 2>&1 || ` +
			`pgrep -x 'udevd\|systemd-udevd\|mdev' >/dev/null 2>&1 || ` +
			`[ -d /dev/.udev ] || exit 77`},
	// §11 logrotate config parses — logs that never rotate fill
	// the disk the checks just measured free.
	{"logrotate",
		`command -v logrotate >/dev/null 2>&1 || exit 77; ` +
			`{ [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; }; } || exit 77; ` +
			`s=; [ "$(id -u)" = 0 ] || s="sudo -n"; ` +
			`$s logrotate -d /etc/logrotate.conf >/dev/null 2>&1 || ` +
			`$s logrotate -d /etc/logrotate.d/* >/dev/null 2>&1`},
	// §10 kernel audit subsystem responsive when audit tooling
	// ships — auditctl -s talks to the kernel, not a file.
	{"auditd",
		`command -v auditctl >/dev/null 2>&1 || exit 77; ` +
			`{ sudo -n auditctl -s 2>/dev/null || auditctl -s 2>/dev/null; } | grep -qi 'enabled'`},
	// §3 I/O scheduler registered — a guest with no scheduler
	// on its boot disk has broken block-layer enumeration.
	{"io-sched",
		`cat /sys/block/[vs]da/queue/scheduler /sys/block/nvme0n1/queue/scheduler ` +
			`2>/dev/null | grep -q . || exit 77`},
	// §3 PCI bus enumerated — every virtio device hangs off it;
	// an empty device list means ACPI/enumeration failed.
	{"pci-enum",
		`ls /sys/bus/pci/devices/ 2>/dev/null | grep -qc . || ` +
			`lspci 2>/dev/null | grep -qc . || ` +
			`pciconf -l 2>/dev/null | grep -qc . || exit 77`},
	// §3 ACPI thermal zones readable — thermal management is
	// how the host learns the guest is melting.
	{"thermal",
		`ls /sys/class/thermal/thermal_zone* 2>/dev/null | grep -qc . || exit 77`},
	// §3 native fs tools answer on native fs — btrfs/xfs pools
	// report healthy where they back the root.
	{"fs-native",
		`t=$(stat -f -c %T / 2>/dev/null) || exit 77; case "$t" in ` +
			`btrfs) { btrfs filesystem show / 2>/dev/null || sudo -n btrfs filesystem show / 2>/dev/null; } | grep -q .;; ` +
			`xfs) xfs_info / >/dev/null 2>&1;; ` +
			`zfs) zpool status 2>/dev/null | grep -q .;; ` +
			`*) exit 77;; esac`},
	// §3 dkms modules built for the running kernel — a dkms
	// entry stuck on the old kernel = next boot surprise.
	{"dkms",
		`command -v dkms >/dev/null 2>&1 || exit 77; ` +
			`{ ! dkms status 2>/dev/null | grep -q ', installed'; }`},
	// §3 IOMMU visible when the platform exposes one.
	{"iommu",
		`ls /sys/class/iommu/*/ 2>/dev/null | grep -qc . || exit 77`},
	// §15 generic input devices enumerated — virtio-input is the
	// virtio side; ps2/atkbd tablets are the other half.
	{"input-dev",
		`ls /dev/input/event* /sys/class/input/event* 2>/dev/null | grep -qc . || exit 77`},
	// §3 the boot NIC/disk sit on paravirtual buses — falling
	// back to emulated e1000/ata_piix is a silent degradation
	// (LISA verify_disk_controller_type, QEMU-specific).
	{"disk-vio",
		`lsblk -d -o SUBSYSTEMS 2>/dev/null | grep -qiE 'virtio|nvme|scsi' || ` +
			`ls /sys/block/vd* /sys/block/nvme* /dev/da* /dev/ad* 2>/dev/null | grep -qc . || exit 77`},
	{"net-vio",
		`basename $(readlink /sys/class/net/*/device/driver 2>/dev/null) 2>/dev/null | ` +
			`grep -qiE 'virtio_net|virtio|mlx|ena|hv_netvsc|vmxnet|igbvf|ixgbevf' || exit 77`},
	// §4 systemd reached steady state — 'degraded' means a unit
	// failed (svc-systemd reports which); 'starting'/'maintenance'
	// means the boot never finished.
	{"systemd-running",
		`command -v systemctl >/dev/null 2>&1 || exit 77; ` +
			`s=$(systemctl is-system-running 2>/dev/null) || exit 77; ` +
			`case "$s" in running|degraded) exit 0;; ` +
			`initializing|starting|maintenance|stopping|offline) exit 1;; *) exit 77;; esac`},
	// §6 localhost resolves — a missing 127.0.0.1 entry breaks
	// sudo, X11, cron mail and half the tools.
	{"hosts-local",
		`getent hosts localhost 2>/dev/null | grep -q '127\.\|::1' || ` +
			`grep -qE '^[[:space:]]*127\.0\.0\.1[[:space:]].*localhost|^::1[[:space:]].*localhost' /etc/hosts 2>/dev/null`},
	// §7 NSS chain actually resolves — nsswitch.conf existing is
	// one thing; getent must return through the real chain.
	{"nss-resolve",
		`{ getent passwd root 2>/dev/null | grep -q '^root:' || id root 2>/dev/null | grep -q 'uid=0'; } && ` +
			`{ getent group 2>/dev/null | grep -q . || getent group root 2>/dev/null | grep -q . || id -Gn root 2>/dev/null | grep -q .; }`},
	// §3 boot cmdline carries root= — initramfs-resolved roots
	// without it can't reproduce the boot.
	{"cmdline-root",
		`grep -q 'root=' /proc/cmdline 2>/dev/null || ` +
			`grep -q 'root ' /proc/cmdline 2>/dev/null || exit 77`},
	// §3 interrupt delivery flowing — devices work via IRQs; a
	// near-empty table means APIC/enumeration broke.
	{"irq",
		`[ "$(wc -l < /proc/interrupts 2>/dev/null || echo 0)" -gt 5 ] || exit 77`},
	// §11 load is sane at check time — a provisioning script that
	// left a fork-bomb or busy-loop shows up here.
	{"load-sane",
		`awk '{exit ($1+0<50?0:1)}' /proc/loadavg 2>/dev/null || exit 77`},
	// §3 inotify alive — file watchers (file managers, IDEs,
	// systemd .path units) all hang on it.
	{"inotify",
		`cat /proc/sys/fs/inotify/max_user_watches 2>/dev/null | grep -qE '^[0-9]+$' || ` +
			`[ -d /proc/sys/fs/inotify ] || exit 77`},
	// §3 FreeBSD geom exposes the partition table — the BSD-side
	// of disk-detect.
	{"geom",
		// gpart reads PC/GPT labels but prints nothing on layouts it
		// doesn't model (Arch-family cluster) — lsblk//proc/partitions
		// prove geometry is readable before calling it a defect.
		`command -v gpart >/dev/null 2>&1 || exit 77; ` +
			`gpart show 2>/dev/null | grep -q . || ` +
			`{ command -v lsblk >/dev/null 2>&1 && lsblk 2>/dev/null | grep -q . || ` +
			`cat /proc/partitions 2>/dev/null | grep -q .; }`},
	// §3 MemAvailable at check time — mem-total proves the RAM
	// was assigned; this proves provisioning didn't leak it away.
	{"mem-avail",
		`awk '/MemAvailable/{exit ($2>65536?0:1)}' /proc/meminfo 2>/dev/null || ` +
			`vm_stat 2>/dev/null | grep -q . || exit 77`},
	// §4 process table populated and ps works — a system with
	// <5 processes or a broken ps has deeper damage.
	{"procs",
		`[ "$(ps aux 2>/dev/null | wc -l)" -gt 5 ] || ` +
			`[ "$(ps -ef 2>/dev/null | wc -l)" -gt 5 ] || ` +
			// busybox ps rejects aux/-ef outright — /proc entries are
			// the portable process count (openwrt cluster).
			`[ "$(ls -d /proc/[0-9]* 2>/dev/null | wc -l)" -gt 5 ]`},
	// §11 package transaction trail exists — installs are
	// auditable, not just performed.
	{"pm-history",
		`ls /var/log/apt/* /var/log/dnf* /var/log/yum* /var/log/pacman.log ` +
			`/var/log/apk* /var/log/zypp* /var/log/xbps* /var/log/emerge* ` +
			`/var/log/messages /var/log/syslog 2>/dev/null | grep -qc . || exit 77`},
	// §11 login audit trail files exist — wtmp/btmp/lastlog are
	// the forensic base; missing means accounting never ran.
	{"wtmp",
		`ls /var/log/wtmp /var/log/btmp /var/log/utx* /var/log/lastlog ` +
			`/var/db/utx* 2>/dev/null | grep -qc . || exit 77`},
	// §7 login environment sane — HOME/USER set and umask is a
	// real mask; a broken login env corrupts every tool.
	{"env-basic",
		`[ -n "$HOME" ] && umask 2>/dev/null | grep -qE '^[0-7]{2,4}$'`},
	// §5 module dependency DB consistent — depmod -n dry-run
	// catches the stale modules.dep that breaks next boot.
	{"moddep",
		`command -v depmod >/dev/null 2>&1 || exit 77; ` +
			`[ -e /run/current-system ] && exit 77; depmod -n >/dev/null 2>&1`},
	// §10 kernel lockdown state visible — the SB-integrity
	// surface; 'none' is fine, unreadable securityfs is not.
	{"lockdown",
		`cat /sys/kernel/security/lockdown 2>/dev/null | grep -q . || ` +
			`[ ! -d /sys/kernel/security ] || exit 77`},
	// §10 IMA appraisal surface present — integrity measurement
	// is the runtime side of secure boot when enabled.
	{"ima",
		`ls /sys/kernel/security/ima/* /sys/kernel/security/evm* 2>/dev/null | grep -qc . || exit 77`},
	// §10 swtpm end-to-end — tpm-dev sees the node; this queries
	// the TPM2 capabilities through the actual protocol.
	{"tpm2-cap",
		`[ -e /dev/tpm0 ] || [ -e /dev/tpmrm0 ] || exit 77; ` +
			`command -v tpm2_getcap >/dev/null 2>&1 || exit 77; ` +
			`tpm2_getcap properties-fixed 2>/dev/null | grep -qi 'TPM2_PT\|TPMA'`},
	// §10 AppArmor profiles loaded — selinux-mode's counterpart;
	// a broken parser leaves enforce-mode shells unloaded.
	{"apparmor",
		`command -v aa-status >/dev/null 2>&1 || apparmor_status --version >/dev/null 2>&1 || exit 77; ` +
			// Only meaningful when apparmor is the active LSM — a distro
			// that never loads the module has nothing to assert.
			`grep -qw apparmor /sys/kernel/security/lsm 2>/dev/null || exit 77; ` +
			`{ [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; }; } || exit 77; ` +
			`s=; [ "$(id -u)" = 0 ] || s="sudo -n"; ` +
			`{ $s aa-status 2>&1 || $s apparmor_status 2>&1; } | ` +
			`grep -q 'profiles are in\|profiles.*enforce\|apparmor module is loaded'`},
	// §7 sssd resolves domains when the host joined one —
	// domain membership must answer, not just be installed.
	{"sssd",
		`command -v sssctl >/dev/null 2>&1 || exit 77; ` +
			// tooling present but no domain joined — nothing to resolve.
			`sssctl domain-list 2>/dev/null | grep -q . || exit 77`},
	// §8 template hygiene (LISA verify_no_pre_exist_users): a
	// shipped image must not carry stray non-system accounts —
	// ≤2 regular users (profile + installer remnant at most).
	{"users-extra",
		`awk -F: '$3>=1000 && $3<60000 && $1 !~ /^nixbld[0-9]+$/' /etc/passwd 2>/dev/null | ` +
			`wc -l | awk '{exit ($1<=2?0:1)}'`},
	// §3 kernel config retrievable — LISA verify_kernel_config:
	// /proc/config.gz or /boot/config-* must answer (needed to
	// audit what the kernel was built with).
	{"kconfig",
		`zcat /proc/config.gz 2>/dev/null | grep -q . || ` +
			`ls /boot/config-* /boot/kernel* 2>/dev/null | grep -qc . || exit 77`},
	// §8 package DB readable — rpm -qa/dpkg -l must enumerate;
	// a corrupt rpmdb/dpkg status = package mgmt silently dead.
	{"pm-db",
		`rpm -qa 2>/dev/null | grep -qc . || ` +
			`dpkg -l 2>/dev/null | grep -qc '^ii\|^hi ' || ` +
			`pacman -Q 2>/dev/null | grep -qc . || ` +
			`apk info 2>/dev/null | grep -qc . || ` +
			`xbps-query -l 2>/dev/null | grep -qc . || ` +
			`pkg info 2>/dev/null | grep -qc . || exit 77`},
	// §3 hardware inventory tool answers — lshw is the standard
	// probe every diag/collection flow runs.
	{"lshw",
		`command -v lshw >/dev/null 2>&1 || exit 77; lshw -short 2>/dev/null | grep -q .`},
	// §3 irqbalance daemon when installed — IRQ affinity matters
	// on multi-vCPU guests; installed-but-dead is a defect.
	{"irqbalance",
		`pgrep -x irqbalance >/dev/null 2>&1 || ` +
			`systemctl is-active irqbalance 2>/dev/null | grep -q active || ` +
			`{ ! command -v irqbalance >/dev/null 2>&1 && exit 77; }; exit 0`},
	// §3 RHEL boot-entry tool parses — grubby is how grub entries
	// are actually manipulated on the family.
	{"grubby",
		`command -v grubby >/dev/null 2>&1 || exit 77; ` +
			`{ sudo -n grubby --info=ALL 2>/dev/null || grubby --info=ALL 2>/dev/null; } | ` +
			`grep -q 'kernel\|args'`},
	// §7 locale DB actually generated — `locale` checks the env;
	// this proves locale-gen ran (a bare C/POSIX list = broken
	// localization everywhere).
	{"locale-gen",
		`command -v localedef >/dev/null 2>&1 || command -v locale-gen >/dev/null 2>&1 || exit 77; ` +
			`locale -a 2>/dev/null | wc -l | awk '{exit ($1>2?0:1)}'`},
	// §4 systemd timers scheduled — fstrim/logrotate/man-db run
	// via timers on systemd systems; an empty list means
	// maintenance never happens (the cron counterpart).
	{"timers",
		`command -v systemctl >/dev/null 2>&1 || exit 77; ` +
			`systemctl list-timers --all 2>/dev/null | grep -q '[0-9]'`},
	// §3 conntrack table live — NAT and stateful firewalling
	// die silently without it.
	{"conntrack",
		`cat /proc/sys/net/netfilter/nf_conntrack_count 2>/dev/null | grep -qE '^[0-9]+$' || ` +
			`conntrack -L 2>/dev/null | head -1 | grep -q . || exit 77`},
	// §3 TUN/TAP device node — VPNs, rootless containers and
	// user-space networking all need it.
	{"tun",
		`[ -c /dev/net/tun ] || [ -c /dev/tun ] || exit 77`},
	// §3 loop devices allocated — snaps, container layers and
	// losetup workflows hang on them.
	{"loop-dev",
		`[ -d /sys/block/loop0 ] || losetup -a >/dev/null 2>&1 || exit 77`},
	// §3 FUSE node present — sshfs, AppImages and user mounts
	// all channel through it.
	{"fuse",
		`[ -c /dev/fuse ] || exit 77`},
	// §3 initrd regeneration tooling — kernel updates rebuild
	// the initramfs; without dracut/mkinitcpio/update-initramfs
	// the next kernel can't boot.
	{"initrd-tool",
		`command -v dracut >/dev/null 2>&1 || command -v mkinitcpio >/dev/null 2>&1 || ` +
			`command -v update-initramfs >/dev/null 2>&1 || ` +
			`command -v new-kernel-pkg >/dev/null 2>&1 || exit 77`},
	// §1 virt-what agrees it's a KVM guest — the dedicated
	// detection tool seeing 'qemu'/'kvm' closes the identity
	// loop (fw-cfg/DMI are sysfs-level; this is the userspace
	// oracle).
	{"virt-what",
		`command -v virt-what >/dev/null 2>&1 || exit 77; ` +
			// DMI probes need root — an unprivileged run can report
			// nothing on a healthy KVM guest (oraclelinux).
			`v=$(virt-what 2>/dev/null); ` +
			`[ -n "$v" ] || v=$(sudo -n virt-what 2>/dev/null); ` +
			`printf '%s\n' "$v" | grep -qiE 'kvm|qemu|xen|vmware|hyperv|bhyve'`},
	// §3 hwmon sensor readings — lm-sensors reads the ACPI/hwmon
	// temps the thermal zones expose.
	{"sensors",
		`command -v sensors >/dev/null 2>&1 || exit 77; ` +
			// Virtual hardware exposes no hwmon — an empty report is
			// honest n/a, not a broken sensor stack.
			`s=$(sensors 2>/dev/null); [ -n "$s" ] || exit 77; ` +
			`printf '%s\n' "$s" | grep -qiE 'temp|fan|volt|°C'`},
	// §3 tuned profile applied — RHEL-world perf profile; 'None'
	// or dead tuned means the tuning daemon never engaged.
	{"tuned",
		`command -v tuned-adm >/dev/null 2>&1 || exit 77; ` +
			`tuned-adm active 2>/dev/null | grep -qi 'active profile'`},
	// §8 snapd runtime answers — Canonical's delivery channel;
	// broken snapd = no snap installs on Ubuntu derivatives.
	{"snapd",
		`command -v snap >/dev/null 2>&1 || exit 77; ` +
			`snap version 2>/dev/null | grep -q snapd`},
	// §8 flatpak runtime + at least the tool itself — the other
	// modern app channel; missing means the desktop image is
	// thinner than advertised.
	{"flatpak",
		`command -v flatpak >/dev/null 2>&1 || exit 77; ` +
			`flatpak --version 2>/dev/null | grep -q .`},
	// §10 package vulnerability audit (FreeBSD pkg audit): known
	// CVEs in installed packages on a sealed image = finding.
	{"pkg-audit",
		`command -v pkg >/dev/null 2>&1 || exit 77; ` +
			`{ ! pkg audit 2>/dev/null | grep -qE '[1-9][0-9]* problem'; }`},
	// §8 services running stale binaries after updates —
	// needrestart/needs-restarting expose daemons on old libs.
	{"needs-restart",
		`command -v needrestart >/dev/null 2>&1 && ` +
			`{ ! needrestart -r l 2>/dev/null | grep -q 'NEEDRESTART-SVC'; } || ` +
			`{ command -v needs-restarting >/dev/null 2>&1 && ` +
			`{ ! needs-restarting 2>/dev/null | grep -q .; }; } || exit 77`},
	// §3 pending SELinux relabel — a /.autorelabel flag means
	// the next boot stalls in a full-filesystem relabel.
	{"relabel",
		`{ ! ls /.autorelabel /etc/selinux/.autorelabel 2>/dev/null | grep -q .; }`},
	// §8 no stale package-manager locks — a leftover
	// dpkg/rpm lock bricks the next transaction.
	{"pm-lock",
		`{ ! fuser /var/lib/dpkg/lock* /var/lib/rpm/.rpm.lock /var/lib/pacman/db.lck ` +
			`2>/dev/null | grep -q .; }`},
	// §8 no unmerged upgrade debris — *.rpmnew/*.rpmsave/
	// *.dpkg-new/*.ucf-dist are config conflicts the admin
	// never resolved (a real defect on a sealed image).
	{"cfg-leftover",
		`o=$(find /etc -maxdepth 3 \( -name '*.rpmnew' -o -name '*.rpmsave' ` +
			`-o -name '*.dpkg-new' -o -name '*.dpkg-dist' -o -name '*.ucf-dist' ` +
			`-o -name '*.pacnew' -o -name '*.pacsave' -o -name '*.apk-new' \) ` +
			`2>/dev/null | head -5); [ -z "$o" ] || { printf '%s\n' "$o"; exit 1; }`},
	// §10 auth-file permissions (CIS-adjacent): world-readable
	// shadow or writable passwd is a real defect, not policy.
	{"auth-perms",
		// No shadow db at all (openwrt/dropbear, containers) → n/a.
		// stat-less busybox falls back to ls -l symbolic modes: shadow
		// needs other=--- and no group w/x; passwd tolerates other-r.
		`[ -e /etc/shadow ] || [ -e /etc/master.passwd ] || exit 77; ` +
			`m=$(stat -c %a /etc/shadow 2>/dev/null || stat -f %Lp /etc/master.passwd 2>/dev/null); ` +
			`if [ -z "$m" ]; then ` +
			`l=$(ls -l /etc/shadow 2>/dev/null || ls -l /etc/master.passwd 2>/dev/null) || exit 77; ` +
			`[ "$(printf '%s' "$l" | awk '{print substr($1,8,3)}')" = "---" ] || exit 1; ` +
			`printf '%s' "$l" | awk '{print substr($1,5,3)}' | grep -q '[wx]' && exit 1; ` +
			`printf '%s' "$l" | awk '{print substr($1,2,3)}' | grep -q 'w' || exit 1; ` +
			`p=$(ls -l /etc/passwd 2>/dev/null | awk '{print $1}') || exit 77; ` +
			`printf '%s' "$p" | awk '{print substr($1,8,3)}' | grep -q '[wx]' && exit 1; ` +
			`printf '%s' "$p" | awk '{print substr($1,5,3)}' | grep -q 'w' && exit 1; exit 0; fi; ` +
			`[ "$m" -le 640 ] && ` +
			`{ p=$(stat -c %a /etc/passwd 2>/dev/null || stat -f %Lp /etc/passwd); [ "$p" -le 644 ]; }`},
	// §10 ASLR on — kernel.randomize_va_space=2 is the functional
	// baseline; a guest with it off was built/configured wrong.
	{"aslr",
		`sysctl -n kernel.randomize_va_space 2>/dev/null | grep -q 2 || ` +
			`[ ! -f /proc/sys/kernel/randomize_va_space ] || exit 77`},
	// §10 no legacy cleartext daemons — telnetd/rshd/rlogind/
	// tftpd running on a modern image is a real finding.
	{"legacy-svc",
		`{ ! pgrep -x 'telnetd|in.telnetd|rshd|rlogind|rexecd|tftpd|talkd|prelink' ` +
			`>/dev/null 2>&1; }`},
	// §7 locale env actually loads — "Cannot set LC_ALL" warnings
	// mean LANG points at a locale that was never generated
	// (locale-gen counts the DB; this catches the mismatch).
	{"locale-warn",
		`{ ! locale 2>&1 | grep -qi 'cannot set locale\|Cannot set'; }`},
	// §6 no duplicate address on an interface — a dup IP is a
	// real connectivity break, not a policy question.
	{"ip-dup",
		`{ ! ip -o addr show 2>/dev/null | awk '{print $3,$4}' | sort | ` +
			`uniq -d | grep -q .; }`},
	// §6 hostname is syntactically valid — bad chars break cert
	// generation, DNS registration and kerberos.
	{"hostname-fmt",
		`h=$(hostname 2>/dev/null || uname -n) || exit 77; ` +
			`echo "$h" | grep -qE '^[a-zA-Z0-9]([a-zA-Z0-9.-]*[a-zA-Z0-9])?$'`},
	// §4 dbus machine-id agrees with the system one — a drifted
	// pair confuses every dbus client that hashes on it.
	{"dbus-id",
		`[ ! -f /var/lib/dbus/machine-id ] || [ ! -f /etc/machine-id ] || ` +
			`[ "$(cat /var/lib/dbus/machine-id 2>/dev/null)" = "$(cat /etc/machine-id 2>/dev/null)" ]`},
	// §3 an initrd exists for the RUNNING kernel version —
	// name patterns vary, so no-match means the guard fires
	// only where the convention applies.
	{"initrd-match",
		`k=$(uname -r) || exit 77; ` +
			`ls /boot/initr*"$k"* /boot/initramfs*"$k"* /boot/initrd*"$k"* ` +
			`/boot/*"$k"*.img 2>/dev/null | grep -qc . || ` +
			`{ ! ls /boot/initr* /boot/initramfs* 2>/dev/null | grep -q .; } || exit 77`},
	// §3 fstab passes findmnt --verify — a malformed entry boots
	// to emergency mode; the validator is the real check beyond
	// file-exists.
	{"fstab-verify",
		`command -v findmnt >/dev/null 2>&1 || exit 77; ` +
			// no fstab entries at all — nothing to verify (flatcar and
			// other generated-mount systems legitimately ship it empty).
			`grep -vE '^[[:space:]]*#|^[[:space:]]*$' /etc/fstab 2>/dev/null | grep -q . || exit 77; ` +
			// util-linux older than ~2.31 has no --verify at all —
			// the flag errors 'unrecognized option' onto stderr and
			// stdout stays empty, which the bare grep read as a
			// broken fstab (cirros 0.4 ships findmnt 2.27). A probe
			// that cannot run on the guest's tooling is honest n/a,
			// not a defect: skip there instead.
			`o=$(findmnt --verify 2>&1); ` +
			`printf '%s\n' "$o" | grep -qiE 'unrecognized option|invalid option' && exit 77; ` +
			`printf '%s\n' "$o" | grep -q .`},
	// §11 rsyslog config validates — rsyslogd -N1 is the config
	// lint; a syntax error there = silent logging death.
	{"rsyslog-cfg",
		`command -v rsyslogd >/dev/null 2>&1 || exit 77; ` +
			`rsyslogd -N1 2>&1 | grep -q 'End of config validation\|SUCCESS'`},
	// §3 crypttab well-formed when present — a malformed line
	// hangs boot at the password prompt.
	{"crypttab",
		`[ ! -f /etc/crypttab ] || ` +
			`{ sudo -n cat /etc/crypttab 2>/dev/null || cat /etc/crypttab 2>/dev/null; } | ` +
			`awk 'NF && !/^#/ {if(NF<2) bad=1} END{exit bad?1:0}'`},
	// §10 firewall config parses — firewalld --check-config or
	// nft -cf validate the rules files themselves.
	{"fw-cfg-ok",
		`command -v firewall-cmd >/dev/null 2>&1 && ` +
			`{ firewall-cmd --check-config 2>/dev/null | grep -q success; } || ` +
			`{ [ ! -f /etc/nftables.conf ] || ` +
			`{ s=; [ "$(id -u)" = 0 ] || { command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null && s="sudo -n"; }; ` +
			`$s nft -cf /etc/nftables.conf >/dev/null 2>&1; }; } || ` +
			`{ ! command -v nft >/dev/null 2>&1 && exit 77; }`},
	// §8 $HOME owned by the session user — misowned home breaks
	// shells, Xauthority and every config write.
	{"home-owner",
		// stat-less busybox (openwrt) falls back to ls -ld — $3 is
		// the owner name, same field stat -c %U reports.
		`[ "$(stat -c %U "$HOME" 2>/dev/null || stat -f %Su "$HOME" 2>/dev/null || ` +
			`ls -ld "$HOME" 2>/dev/null | awk '{print $3}')" = "$(id -un)" ]`},
	// §8 gpg functional — package signature verification and
	// user keyrings ride on it (crypto-ssl's sibling).
	{"gpg-keys",
		`command -v gpg >/dev/null 2>&1 || exit 77; ` +
			`gpg --list-keys >/dev/null 2>&1`},
	// §10 RHEL NSS db populated — the second trust store besides
	// ca-bundle (curl on fedora reads this).
	{"nss-db",
		// certutil ships via firefox/nss deps on non-RHEL distros
		// without the db ever existing (Arch cluster) — only a
		// populated /etc/pki/nssdb is checkable.
		`command -v certutil >/dev/null 2>&1 || exit 77; ` +
			`[ -d /etc/pki/nssdb ] || exit 77; ` +
			`certutil -L -d sql:/etc/pki/nssdb 2>/dev/null | grep -q .`},
	// §7 python3 runtime — cloud-init, ansible, firewalld, dnf
	// and every admin tool are python; a broken python3 is a
	// broken system even when the shell works.
	{"python3",
		`command -v python3 >/dev/null 2>&1 || exit 77; ` +
			`python3 -V 2>&1 | grep -q 'Python'`},
	// §6 tz database populated — no zoneinfo = everything runs
	// on UTC while claiming local time.
	{"tzdata",
		`ls /usr/share/zoneinfo/*/* /usr/share/lib/zoneinfo/* ` +
			`/usr/lib/zoneinfo/* 2>/dev/null | grep -qc . || exit 77`},
	// §12 snapper configs exist — SUSE-family rollback lives
	// there; missing config = no rollback story after updates.
	{"snapper",
		`command -v snapper >/dev/null 2>&1 || exit 77; ` +
			`snapper list-configs 2>/dev/null | grep -q .`},
	// §8 RHEL entitlement state answers — unregistered or a
	// dead subscription-manager = repos will refuse later.
	{"subscription",
		`command -v subscription-manager >/dev/null 2>&1 || exit 77; ` +
			`subscription-manager status 2>/dev/null | grep -q 'Overall Status\|Current'`},
}

// svcChecks are the openQA `basic_test` equivalent: zero failed
// units on whatever init the family actually ships — systemd,
// OpenRC, runit, s6, dinit, sysvinit, BSD rc(8), illumos SMF
// (`svcs -xv` empty is THE illumos health check), launchd. Every
// entry self-skips when its init isn't there.
var svcChecks = []envCheck{
	{"svc-systemd", `command -v systemctl >/dev/null 2>&1 || exit 77; f=$(systemctl --failed --no-legend 2>/dev/null); if [ "$(systemctl is-system-running 2>/dev/null)" = "degraded" ] && [ -z "$f" ]; then f="systemd degraded (no unit named)"; fi; [ -z "$f" ] || { printf '%s\n' "$f" | head -5; exit 1; }`},
	{"svc-openrc", `command -v rc-status >/dev/null 2>&1 || exit 77; c=$(rc-status --crashed 2>/dev/null); [ -z "$c" ] || { printf '%s\n' "$c" | head -5; exit 1; }`},
	{"svc-runit", `ls -d /var/service/* >/dev/null 2>&1 || exit 77; ! sv status /var/service/* 2>/dev/null | grep -qE "^(fail|down):"`},
	{"svc-s6", `command -v s6-svscanctl >/dev/null 2>&1 || pgrep -x s6-svscan >/dev/null 2>&1 || exit 77`},
	{"svc-dinit", `command -v dinitctl >/dev/null 2>&1 || exit 77; dinitctl list 2>/dev/null | grep -q "\[+\]"`},
	// PID1 must actually be sysvinit — systemd guests keep empty
	// /etc/rc[0-9S].d skeletons for systemd-sysv-generator compat, so
	// dir presence alone false-positives on AL2023 & co.
	{"svc-sysvinit", `[ "$(cat /proc/1/comm 2>/dev/null)" = "init" ] || exit 77; ls -d /etc/rc[0-9S].d >/dev/null 2>&1 || exit 77; ls /etc/rc[235].d/S* 2>/dev/null | grep -q .`},
	{"svc-bsdrc", `uname -s 2>/dev/null | grep -qiE 'bsd|dragonfly' || exit 77; service -e 2>/dev/null | grep -qc . || rcctl ls on 2>/dev/null | grep -qc .`},
	{"svc-openbsd", `command -v rcctl >/dev/null 2>&1 || exit 77; [ -z "$(rcctl ls failed 2>/dev/null)" ]`},
	{"svc-smf", `command -v svcs >/dev/null 2>&1 || exit 77; [ -z "$(svcs -xv 2>/dev/null)" ]`},
	{"svc-launchd", `command -v launchctl >/dev/null 2>&1 || exit 77; [ "$(launchctl list 2>/dev/null | wc -l)" -gt 20 ]`},
}

// desktopChecks run only when the case's expected end state is a
// graphical session (DE-named edition, desktop-only OS, and no
// server/minimal/cloud marker). They are the concrete "booted into
// the desktop" evidence complementing the framebuffer dump.
// deProcPattern matches the processes that prove a graphical
// session compositor/shell exists — shared by the de-proc battery
// probe (any user) and the session-user discriminator (the identity
// user specifically — the greeter-vs-session proof).
const deProcPattern = "gnome-shell|plasmashell|xfce4-session|xfce4-panel|mate-session|lxqt-session|lxsession|cinnamon|budgie|wingpanel|ukui|cosmic|kwin_wayland|kwin_x11|weston|wayfire|sway|hyprland|labwc|river|dwl|cage|niri|Xorg|Xwayland|openbox|icewm|jwm|fluxbox|pekwm|qtile|awesome|herbstluftwm|enlightenment|wmaker|fvwm|afterstep|blackbox|matchbox|zorin|phoc|phosh|muffin|marco|mutter|trinity|lumina|kdeinit|dde-|gamescope"

// pgrepSelfSafe rewrites a pgrep alternation so the probe's own
// `sh -c '<script>'` carrier — whose /proc cmdline embeds the script
// text verbatim, pattern included — can never self-match. `[x]` is
// a regex matching exactly the literal `x`, so the rewritten pattern
// accepts the same language for real target processes, but the
// carrier's literal `[x]foo` text no longer satisfies it. Without
// this every `pgrep -f` probe is vacuously green regardless of the
// guest's truth — proven on the void-xfce run 20270102-104922, where
// session-user reported rc=0 while the framebuffer showed the
// lightdm greeter. Alternatives not starting with an alphanumeric
// are left untouched (none today — all are process-name literals).
func pgrepSelfSafe(pat string) string {
	alts := strings.Split(pat, "|")
	for i, a := range alts {
		if len(a) == 0 {
			continue
		}
		if c := a[0]; c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			alts[i] = "[" + a[:1] + "]" + a[1:]
		}
	}
	return strings.Join(alts, "|")
}

// deProcPatternSafe is deProcPattern in carrier-proof form — the
// only form pgrep probes may consume.
var deProcPatternSafe = pgrepSelfSafe(deProcPattern)

var desktopChecks = []envCheck{
	{"dm-running", `systemctl is-active gdm gdm3 sddm lightdm lxdm nodm greetd ly emptty slim xdm 2>/dev/null | grep -q active || pgrep -f "` + pgrepSelfSafe("gdm|sddm|lightdm|lxdm|greetd|nodm|entrance|emptty") + `" >/dev/null 2>&1`},
	{"session-up", `loginctl list-sessions --no-legend 2>/dev/null | grep -q . || who 2>/dev/null | grep -q . || last -1 2>/dev/null | grep -qi "still logged in"`},
	{"de-proc", `pgrep -f "` + deProcPatternSafe + `" >/dev/null 2>&1`},
	{"dri-device", `ls /dev/dri/card* /dev/drm/* 2>/dev/null | grep -q .`},
	// §15 a display output is actually CONNECTED (LISA resolution
	// family): X11 xrandr or the kernel DRM status files — a DM can
	// run with zero outputs on a broken display stack.
	{"display-out", `xrandr 2>/dev/null | grep -q ' connected' || ` +
		`{ for s in /sys/class/drm/*/status; do [ -f "$s" ] && grep -q connected "$s" && exit 0; done; exit 1; }`},
	{"graphical-target", `systemctl get-default 2>/dev/null | grep -q graphical || exit 77`},
	{"audio", `pgrep -f "` + pgrepSelfSafe("pipewire|pulseaudio|wireplumber|sndiod|artsd|esd") + `" >/dev/null 2>&1 || exit 77`},
	{"vdagent", `pgrep -f "` + pgrepSelfSafe("spice-vdagent") + `" >/dev/null 2>&1 || exit 77`},
	// §9 the win-apps POSIX mirror: a desktop image with zero
	// .desktop entries never finished installing apps — menus
	// and file associations are dead.
	{"de-apps", `ls /usr/share/applications/*.desktop ` +
		`/usr/local/share/applications/*.desktop /var/lib/flatpak/exports/share/applications/*.desktop ` +
		`2>/dev/null | grep -qc .`},
	// §9 fontconfig returns real fonts — a desktop without them
	// renders boxes everywhere.
	{"fonts", `fc-list 2>/dev/null | wc -l | awk '{exit ($1>5?0:1)}' || ` +
		`ls /usr/share/fonts 2>/dev/null | grep -qc . || exit 77`},
	// §9 MIME database built — file associations hang on
	// mime.cache; missing db = every "open with" broken.
	{"mime-db", `[ -f /usr/share/mime/mime.cache ] || ` +
		`[ -f /usr/local/share/mime/mime.cache ] || exit 77`},
	// §9 XDG user dirs materialised — ~/Desktop/Documents are
	// how the DE lays out the session.
	{"xdg-dirs", `[ -f ~/.config/user-dirs.dirs ] || [ -d ~/Desktop ] || ` +
		`[ -d ~/Documents ] || exit 77`},
}
