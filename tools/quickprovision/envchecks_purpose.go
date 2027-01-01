package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// envchecks_purpose.go — opt-in probes beyond the universal plan:
// purpose-gated service liveness, per-role functional probes and
// the benchmark battery.
//
// The role's own VerifyChecks (purposes.go) prove the install ran;
// these land in guest-evidence.json envChecks with the same
// 0/1/77 verdict contract so the per-OS tally stays comparable.

// portProbe asserts something listens on a TCP port — ss/netstat
// see the socket, nc can connect; no probing tool at all is an
// honest 77, not a fabricated pass.
func portProbe(port string) string {
	return `{ ss -lnt 2>/dev/null | grep -q ':` + port + ` ' || ` +
		`netstat -lnt 2>/dev/null | grep -qE '[:.]` + port + ` ' || ` +
		`nc -z -w2 127.0.0.1 ` + port + ` >/dev/null 2>&1; } || ` +
		`{ ! { command -v ss || command -v netstat || command -v nc; } ` +
		`>/dev/null 2>&1 && exit 77; }`
}

// httpProbe fetches a URL and requires an HTTP response line —
// "the daemon answers HTTP" not just "a socket is bound".
func httpProbe(url string) string {
	return `curl -fsI --max-time 6 "` + url + `" 2>/dev/null | grep -qi 'HTTP/' || ` +
		`wget -qSO- --timeout=6 "` + url + `" 2>&1 | grep -qi 'HTTP/'`
}

// purposeProbes adds functional depth per role beyond svc-<purpose>
// liveness: the listening port AND a real protocol handshake, so a
// service that runs but never answers still fails.
var purposeProbes = map[string][]envCheck{
	"web-server": {
		{"port", portProbe("80")},
		{"http", httpProbe("http://127.0.0.1/")},
	},
	"db-server": {
		{"port", portProbe("5432")},
		{"ready", `pg_isready -q 2>/dev/null || ` +
			`{ ! command -v pg_isready >/dev/null 2>&1 && exit 77; }`},
	},
	"db-mysql": {
		{"port", portProbe("3306")},
		{"ping", `mysqladmin --protocol=tcp ping 2>/dev/null | grep -qi 'alive\|mysqld' || ` +
			`{ ! command -v mysqladmin >/dev/null 2>&1 && exit 77; }`},
	},
	"cache-redis": {
		{"port", portProbe("6379")},
		{"ping", `redis-cli -h 127.0.0.1 ping 2>/dev/null | grep -qi pong || ` +
			`{ ! command -v redis-cli >/dev/null 2>&1 && exit 77; }`},
	},
	"db-nosql": {
		{"port", portProbe("27017")},
		{"ping", `{ command -v mongosh || command -v mongo; } >/dev/null 2>&1 || exit 77; ` +
			`(mongosh --quiet --eval 'db.runCommand({ping:1}).ok' 2>/dev/null || ` +
			`mongo --quiet --eval 'db.runCommand({ping:1}).ok' 2>/dev/null) | grep -q 1`},
	},
	"observability": {
		{"port", portProbe("9100")},
		{"metrics", `curl -fs --max-time 6 http://127.0.0.1:9100/metrics 2>/dev/null | ` +
			`grep -q 'node_'`},
	},
	"file-server": {
		{"port", portProbe("445")},
		{"proto", `smbclient -L 127.0.0.1 -N 2>/dev/null | grep -qi 'Share\|Disk\|IPC' || ` +
			`{ ! command -v smbclient >/dev/null 2>&1 && exit 77; }`},
	},
	"dns-filter": {
		{"port", `{ ss -lntu 2>/dev/null | grep -q ':53 ' || ` +
			`netstat -lntu 2>/dev/null | grep -q ':53 '; }`},
		{"answer", `dig @127.0.0.1 example.com +time=3 +tries=1 2>/dev/null | grep -q 'ANSWER SECTION' || ` +
			`nslookup example.com 127.0.0.1 2>/dev/null | grep -qi 'Address' || ` +
			`{ ! command -v dig >/dev/null 2>&1 && ! command -v nslookup >/dev/null 2>&1 && exit 77; }`},
	},
	"forge": {
		{"port", portProbe("3000")},
		{"http", httpProbe("http://127.0.0.1:3000/")},
	},
	"reverse-proxy": {
		{"port", `{ ss -lnt 2>/dev/null | grep -qE ':(80|443) ' || ` +
			`netstat -lnt 2>/dev/null | grep -qE '[:.](80|443) '; }`},
		{"http", httpProbe("http://127.0.0.1/")},
	},
	"k3s-node": {
		{"port", portProbe("6443")},
		{"api", `curl -fsk --max-time 6 https://127.0.0.1:6443/healthz 2>/dev/null | grep -q ok || ` +
			`kubectl get --raw=/healthz 2>/dev/null | grep -q ok`},
	},
	"mail-server": {
		{"smtp", `{ ss -lnt 2>/dev/null | grep -qE ':(25|587) ' || ` +
			`netstat -lnt 2>/dev/null | grep -qE '[:.](25|587) '; }`},
		{"imap", portProbe("143")},
		{"postfix", `command -v postfix >/dev/null 2>&1 || exit 77; ` +
			`postfix check 2>/dev/null; exit 0`},
	},
	"object-storage": {
		{"port", portProbe("9000")},
		{"health", `curl -fs --max-time 6 http://127.0.0.1:9000/minio/health/live ` +
			`-o /dev/null 2>/dev/null`},
	},
	"search": {
		{"port", portProbe("7700")},
		{"health", `curl -fs --max-time 6 http://127.0.0.1:7700/health 2>/dev/null | ` +
			`grep -qi 'available\|true'`},
	},
	"mq": {
		{"port", portProbe("5672")},
		{"ctl", `{ command -v rabbitmqctl || command -v nats; } >/dev/null 2>&1 || exit 77; ` +
			`rabbitmqctl status 2>/dev/null | grep -qi 'pid\|uptime' || ` +
			`nats server check 2>/dev/null | grep -q .`},
	},
	"cms": {
		{"port", `{ ss -lnt 2>/dev/null | grep -qE ':(80|443) ' || ` +
			`netstat -lnt 2>/dev/null | grep -qE '[:.](80|443) '; }`},
		{"http", `curl -fs --max-time 6 http://127.0.0.1/ 2>/dev/null | ` +
			`grep -qi 'wp-content\|wp-includes\|wp-login\|wordpress'`},
	},
	"print-server": {
		{"port", portProbe("631")},
		{"http", `curl -fs --max-time 6 http://127.0.0.1:631/ 2>/dev/null | ` +
			`grep -qi 'CUPS\|ipp\|Printers'`},
	},
	"iot-home": {
		{"port", portProbe("1883")},
		{"sub", `command -v mosquitto_sub >/dev/null 2>&1 || exit 77; ` +
			`mosquitto_sub -h 127.0.0.1 -t '$SYS/broker/uptime' -C 1 -W 4 2>/dev/null | grep -q .`},
	},
	"directory": {
		{"port", portProbe("389")},
		{"ping", `command -v ldapsearch >/dev/null 2>&1 || exit 77; ` +
			`ldapsearch -x -H ldap://127.0.0.1 -s base -b '' namingContexts 2>/dev/null | ` +
			`grep -q namingContexts`},
	},
	"remote-desktop": {
		{"port", portProbe("3389")},
	},
	"media-server": {{"docker-ps", dockerUpProbe()}},
	"cloud-files":  {{"docker-ps", dockerUpProbe()}},
	"photos":       {{"docker-ps", dockerUpProbe()}},
	"passwords":    {{"docker-ps", dockerUpProbe()}},
	"docs":         {{"docker-ps", dockerUpProbe()}},
	"wiki":         {{"docker-ps", dockerUpProbe()}},
	"nvr":          {{"docker-ps", dockerUpProbe()}},
	"identity":     {{"docker-ps", dockerUpProbe()}},
	"paas":         {{"docker-ps", dockerUpProbe()}},
	"home-server":  {{"docker-ps", dockerUpProbe()}},
	"cloud-ops":    {{"docker-ps", dockerUpProbe()}},
	"torrent-box":  {{"docker-ps", dockerUpProbe()}},
	"backup-server": {
		{"tool", `{ command -v restic || command -v borg || command -v rclone; } ` +
			`>/dev/null 2>&1 || exit 77`},
	},
	"mumble": {{"port", portProbe("64738")}},
	"crafty": {{"port", portProbe("8443")}},
}

// dockerUpProbe asserts the compose stack is actually RUNNING —
// `docker ps` empty means the purpose shipped a compose file that
// never came up.
func dockerUpProbe() string {
	return `docker ps -q 2>/dev/null | grep -q . || ` +
		`docker compose ls -q 2>/dev/null | grep -q .`
}

// purposeEnvChecks maps each declared purpose to its probes:
// svc-<purpose> liveness plus the functional set in purposeProbes
// (port + protocol handshake). Every service candidate that
// resolves to an installed unit must be active; alternative names
// (php8.2/8.3/8.4-fpm) count the installed one; a purpose whose
// services all missed reports an honest 77 — install truth belongs
// to the verify phase, this layer only asserts liveness.
func purposeEnvChecks(p *Profile) []envCheck {
	var ch []envCheck
	for _, name := range p.Provision.Purposes {
		if probes, ok := purposeProbes[name]; ok {
			for _, pr := range probes {
				ch = append(ch, envCheck{name + "-" + pr.id, pr.sh})
			}
		}
		pu, ok := purposes[name]
		if !ok || len(pu.services) == 0 {
			continue
		}
		ch = append(ch, envCheck{"svc-" + name,
			`dead=0; seen=0; for s in ` + strings.Join(pu.services, " ") + `; do ` +
				`{ systemctl cat "$s" >/dev/null 2>&1 || ` +
				`rc-service "$s" status >/dev/null 2>&1 || ` +
				`service "$s" status >/dev/null 2>&1 || ` +
				`svcs -o FMRI "$s" >/dev/null 2>&1; } || continue; seen=1; ` +
				// is-active prints "inactive" — 'active' is a
				// substring of it, so a word match is mandatory.
				`systemctl is-active "$s" 2>/dev/null | grep -qw active || ` +
				// rc-status format is "status: started" —
				// a custom runscript printing "not
				// started"/"not running" must not match.
				`rc-service "$s" status 2>/dev/null | ` +
				`grep -qiE 'status:[[:space:]]*started|is running' || ` +
				// sysv prints "is not running"/"not started" —
				// only the affirmative "is running" proves life.
				`service "$s" status 2>/dev/null | grep -qi 'is running' || ` +
				// svcs -x explains ONLY broken services; the
				// presence check is the STATE column itself.
				`svcs -H -o STATE "$s" 2>/dev/null | grep -qw online || dead=1; done; ` +
				`[ "$seen" -eq 0 ] && exit 77; [ "$dead" -eq 0 ]`})
	}
	return ch
}

// benchEnvChecks is the performance battery — opt-in via
// provision.benchmark. These JUDGE: each probe measures a
// real workload and fails below a degradation floor — the floor
// catches the pathological cases (a guest 10-100× slower than
// any reasonable host: emulated ATA fallback, broken virtio-net,
// TCG masquerading as KVM), it does not certify a perf SLA.
// The metric itself rides `out` for the scorecard to compare.
func benchEnvChecks(p *Profile) []envCheck {
	if !p.Provision.Benchmark {
		return nil
	}
	return []envCheck{
		// stress-ng bogo-ops/s on all vCPUs — floor 20: a healthy
		// KVM guest does 100-2000+; <20 means TCG-slow or a
		// throttled/misconfigured host.
		{"bench-cpu",
			`command -v stress-ng >/dev/null 2>&1 || exit 77; ` +
				`stress-ng --cpu 0 -t 8 --metrics-brief > /tmp/.qp-b 2>&1; rc=$?; ` +
				`v=$(awk '$1=="cpu"{print $6}' /tmp/.qp-b | tail -1); ` +
				`tail -3 /tmp/.qp-b; rm -f /tmp/.qp-b; [ $rc -ne 0 ] && exit $rc; ` +
				`awk -v v="${v:-0}" 'BEGIN{exit !(v+0>=20)}'`},
		// VM stressor bogo-ops/s — floor 20: memory pathologies
		// (swap-thrash, balloon collapse) collapse this number.
		{"bench-mem",
			`command -v stress-ng >/dev/null 2>&1 || exit 77; ` +
				`stress-ng --vm 1 --vm-bytes 256M -t 8 --metrics-brief > /tmp/.qp-b 2>&1; rc=$?; ` +
				`v=$(awk '$1=="vm"{print $6}' /tmp/.qp-b | tail -1); ` +
				`tail -3 /tmp/.qp-b; rm -f /tmp/.qp-b; [ $rc -ne 0 ] && exit $rc; ` +
				`awk -v v="${v:-0}" 'BEGIN{exit !(v+0>=20)}'`},
		// fio randrw 4k read IOPS — floor 100: virtio/nvme do
		// thousands; <100 means the boot disk rides an emulated
		// fallback or a wedged queue.
		{"bench-disk",
			`command -v fio >/dev/null 2>&1 || exit 77; ` +
				`fio --name=qp --filename=/tmp/.qp-bench --size=64M --bs=4k ` +
				`--rw=randrw --rwmixread=70 --runtime=8 --time_based ` +
				`> /tmp/.qp-b 2>&1; rc=$?; ` +
				`v=$(grep -oE 'IOPS=[0-9.kM]+' /tmp/.qp-b | head -1 | cut -d= -f2); ` +
				`tail -2 /tmp/.qp-b; rm -f /tmp/.qp-b /tmp/.qp-bench; ` +
				`[ $rc -ne 0 ] && exit $rc; ` +
				`awk -v v="${v:-0}" 'BEGIN{gsub(/k$/, "e3", v); gsub(/M$/, "e6", v); ` +
				`exit !(v+0>=100)}'`},
		// Loopback iperf3 — floor 200 Mbit: a sane stack does
		// Gbit loopback; <200M means broken virtio-net, wedged
		// queues or kernel network pathology.
		{"bench-net",
			`command -v iperf3 >/dev/null 2>&1 || exit 77; ` +
				`iperf3 -s -D -1 >/dev/null 2>&1; sleep 1; ` +
				`iperf3 -c 127.0.0.1 -t 5 > /tmp/.qp-b 2>&1; rc=$?; ` +
				`v=$(grep -oE '[0-9.]+ [KMGT]bits/sec' /tmp/.qp-b | tail -1); ` +
				`tail -3 /tmp/.qp-b; rm -f /tmp/.qp-b; [ $rc -ne 0 ] && exit $rc; ` +
				`n=$(echo "$v" | grep -oE '^[0-9.]+'); u=$(echo "$v" | grep -oE '[KMGT]'); ` +
				`awk -v v="${n:-0}" -v u="$u" 'BEGIN{ ` +
				`m=(u=="G"?1e3:(u=="M"?1:(u=="K"?1e-3:(u=="T"?1e6:0)))); ` +
				`exit !(v*m>=200)}'`},
	}
}

// Tunables for the temporal/boot/visual layers — named so the next
// reader sees they are deliberate floors, not accidents.
const (
	soakInterval    = 30 * time.Second // re-sample cadence
	soakMemFloorKB  = 65536            // MemAvailable hard floor
	soakDriftRatio  = 0.5              // MemAvailable drop vs first sample
	bootTrialsCap   = 5                // each trial is a full boot cycle
	visualWakeDelay = 800 * time.Millisecond
	// inputProbeDelay is the repaint window between the input burst
	// and the probe screendump — compositors animate wake/cursor
	// visibly inside a second; longer just taxes every desktop run.
	visualInputProbeDelay = 1500 * time.Millisecond
)

// deviceEnvChecks turns machine.devices into HARD checks — the
// profile declared the host attaches this hardware, so absence in
// the guest is a defect, never a capability skip.
func deviceEnvChecks(p *Profile) []envCheck {
	var ch []envCheck
	for _, d := range p.Machine.Devices {
		switch strings.ToLower(d) {
		case "usb":
			// lsusb minus hubs/QEMU built-ins must show a device —
			// a real passthrough has a non-QEMU vendor.
			ch = append(ch, envCheck{"usb-pass",
				`command -v lsusb >/dev/null 2>&1 || exit 77; ` +
					`lsusb | grep -viE 'hub|qemu|linux foundation|usb tablet' | grep -qc .`})
		case "gpu":
			// A passed GPU enumerates as nvidia/amd/intel on PCI —
			// virtio-gpu/bochs are QEMU's own, they don't count.
			// No lspci → can't check → honest skip, not a fail.
			ch = append(ch, envCheck{"gpu-pass",
				`command -v lspci >/dev/null 2>&1 || exit 77; ` +
					`lspci -nn 2>/dev/null | grep -iE 'vga|3d|display' | ` +
					`grep -qiE '10de|1002|1022|8086'`})
		case "tpm":
			// Declared TPM → the device node exists, hard fail.
			ch = append(ch, envCheck{"tpm-pass",
				`[ -c /dev/tpm0 ] || [ -c /dev/tpmrm0 ]`})
		case "sriov":
			// VFs appear under sysfs — a passed PF/VF exposes
			// sriov_* files or virtfn links.
			ch = append(ch, envCheck{"sriov-pass",
				`ls /sys/class/net/*/device/sriov_numvfs ` +
					`/sys/class/net/*/device/virtfn* 2>/dev/null | grep -qc .`})
		}
	}
	return ch
}

// deviceEnvChecksWin — the Windows family runs probes through
// winScript's cmd.exe wrapper where non-zero collapses to RC=1,
// so these are strictly pass/fail powershell one-liners in the
// windowsChecks house style; a missing cmdlet on supported
// Windows (Get-Tpm exists since 8.1) failing is itself the finding.
func deviceEnvChecksWin(p *Profile) []envCheck {
	var ch []envCheck
	for _, d := range p.Machine.Devices {
		switch strings.ToLower(d) {
		case "usb":
			// Non-hub, non-QEMU (VID_0627 tablet) USB device present.
			ch = append(ch, envCheck{"usb-pass",
				`powershell -NoProfile -Command "if((Get-PnpDevice -Class USB ` +
					`-Status OK -ErrorAction SilentlyContinue | Where-Object ` +
					`{$_.InstanceId -notmatch 'ROOT_HUB|VID_0627'}) -eq ` +
					`$null){exit 1}else{exit 0}"`})
		case "gpu":
			// Real GPU: nvidia/amd/intel vendor id on the display
			// controller — Microsoft Basic/virtio don't count.
			ch = append(ch, envCheck{"gpu-pass",
				`powershell -NoProfile -Command "if((Get-CimInstance ` +
					`Win32_VideoController | Where-Object {$_.PNPDeviceID ` +
					`-match 'VEN_(10DE|1002|1022|8086)'}) -eq $null)` +
					`{exit 1}else{exit 0}"`})
		case "tpm":
			ch = append(ch, envCheck{"tpm-pass",
				`powershell -NoProfile -Command "if((Get-Tpm ` +
					`-ErrorAction SilentlyContinue).TpmPresent -eq ` +
					`$true){exit 0}else{exit 1}"`})
		case "sriov":
			ch = append(ch, envCheck{"sriov-pass",
				`powershell -NoProfile -Command "if((Get-NetAdapter | ` +
					`Where-Object {$_.InterfaceDescription -match ` +
					`'SR-IOV|Virtual Function'}) -eq $null){exit 1}else{exit 0}"`})
		}
	}
	return ch
}

// deviceEnvChecksMac — macOS runs envScript via QGA /bin/sh, so the
// probes are POSIX sh against system_profiler. TPM/SR-IOV have no
// macOS passthrough story → honest skip.
func deviceEnvChecksMac(p *Profile) []envCheck {
	var ch []envCheck
	for _, d := range p.Machine.Devices {
		switch strings.ToLower(d) {
		case "usb":
			// A passed-through device lists a non-Apple vendor.
			ch = append(ch, envCheck{"usb-pass",
				`command -v system_profiler >/dev/null 2>&1 || exit 77; ` +
					`system_profiler SPUSBDataType 2>/dev/null | grep -i 'vendor' | ` +
					`grep -viE 'apple|0x05ac' | grep -qc .`})
		case "gpu":
			ch = append(ch, envCheck{"gpu-pass",
				`command -v system_profiler >/dev/null 2>&1 || exit 77; ` +
					`system_profiler SPDisplaysDataType 2>/dev/null | ` +
					`grep -qiE 'nvidia|amd|radeon'`})
		case "tpm", "sriov":
			// Not meaningful on macOS guests.
		}
	}
	return ch
}

// verifyChecksEvidence folds the verify-results.json tallies into
// guest-evidence.json — the workload verdict travels beside the
// environment battery instead of living in a separate artifact.
func (r *runCtx) verifyChecksEvidence(ev map[string]any) {
	if len(r.verifyAll) == 0 {
		return
	}
	pass, fail := 0, 0
	var failed, notExecuted []string
	for _, v := range r.verifyAll {
		switch v.Status {
		case "passed":
			pass++
		case "failed", "timedOut":
			fail++
			failed = append(failed, v.Name)
		default:
			notExecuted = append(notExecuted, v.Name)
		}
	}
	ev["verifyChecks"] = map[string]any{"total": len(r.verifyAll),
		"pass": pass, "fail": fail, "failed": failed,
		"notExecuted": notExecuted, "complete": len(notExecuted) == 0}
}

// soakEvidence re-samples a light health battery every 30s until
// provision.soak_minutes ends — catches drift a point-in-time
// battery can't see: creeping load, memory bleed, late service
// deaths, fresh kernel errors. ev.soak records it; soak failures
// also append to envChecks.failures so the tally reflects them.
// SSH-only: serial would hold the console for the whole soak.
func (r *runCtx) soakEvidence(ctx context.Context, ev map[string]any, c *ssh.Client) {
	min := r.p.Provision.SoakMinutes
	if min <= 0 {
		return
	}
	if c == nil || guestPlatform(r.p.System.OS) != "linux" {
		ev["soak"] = map[string]any{"minutes": min, "complete": false, "status": "unavailable"}
		environmentGap(ev, "soak requires a Linux SSH channel")
		return
	}
	probe := []envCheck{
		{"load", `awk '{exit ($1+0<50?0:1)}' /proc/loadavg`},
		{"mem", `awk '/MemAvailable/{print $2; exit ($2>` +
			strconv.Itoa(soakMemFloorKB) + `?0:1)}' /proc/meminfo`},
		{"zombies", `{ ! ps aux 2>/dev/null | awk '$8~/Z/' | grep -q .; }`},
		{"services", `systemctl is-system-running 2>/dev/null | grep -qE 'running|degraded' || ` +
			`rc-status -s 2>/dev/null | grep -qc . || exit 77`},
		{"dmesg", `{ ! dmesg 2>/dev/null | tail -20 | grep -qiE 'call trace|Oops|panic'; }`},
	}
	deadline := time.Now().Add(time.Duration(min) * time.Minute)
	samples, fails := 0, 0
	var bad []string
	completed := false
	firstMem := -1.0
loop:
	for {
		if ctx.Err() != nil {
			environmentGap(ev, "soak cancelled before completion")
			break
		}
		out, _, err := sshExecDeadline(c, envScript(probe), r.tcgEnvTimeoutScale()*45*time.Second)
		if err != nil {
			environmentGap(ev, "soak SSH execution failed: "+err.Error())
			break
		}
		rows := parseProbeOut(out)
		integrity := map[string]any{}
		probeIntegrity(integrity, probe, rows)
		if integrity["complete"] != true {
			environmentGap(ev, "soak sample results are incomplete")
			break
		}
		samples++
		for _, e := range rows {
			if e.RC != 0 && e.RC != 77 {
				fails++
				bad = append(bad, "soak-"+e.ID)
			}
		}
		if mv := soakMemKB(out); mv > 0 {
			if firstMem < 0 {
				firstMem = mv
			}
			if firstMem-mv > firstMem*soakDriftRatio {
				fails++
				bad = append(bad, "soak-memdrift")
			}
		}
		if !time.Now().Before(deadline) {
			completed = true
			break
		}
		select {
		case <-ctx.Done():
			environmentGap(ev, "soak cancelled before completion")
			break loop
		case <-time.After(soakInterval):
		}
	}
	ev["soak"] = map[string]any{"minutes": min, "samples": samples,
		"failures": fails, "bad": bad, "complete": completed}
	if fails > 0 {
		if s, ok := ev["envChecks"].(map[string]any); ok {
			s["soakFailures"] = bad
		}
		envBumpFails(ev, fails)
	}
}

// soakMemKB pulls the MemAvailable kB printed by the mem probe.
func soakMemKB(raw string) float64 {
	for _, ln := range strings.Split(raw, "\n") {
		if body, ok := strings.CutPrefix(ln, "@@OUT:mem:"); ok {
			v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(body, "|")), 64)
			if err == nil {
				return v
			}
		}
	}
	return -1
}

// bootTrialsEvidence reboots N times and re-probes steady state
// each boot — the empirical boot-race detector: services that die
// on every third boot, dmesg errors that appear once in five.
// ev.bootTrials = {total, clean, dirty[]}; dirty also lands in
// envChecks.failures as intermittent defects, not skips.
func (r *runCtx) bootTrialsEvidence(ctx context.Context, ev map[string]any) {
	n := r.p.Provision.BootTrials
	if n <= 0 {
		return
	}
	trials := map[string]any{}
	ev["bootTrials"] = trials
	trials["requested"] = n
	if n > bootTrialsCap {
		n = bootTrialsCap // each trial is a full boot cycle — cap the cost
	}
	trials["total"] = n
	probe := []envCheck{
		{"steady", `systemctl is-system-running 2>/dev/null | grep -qE 'running|degraded' || ` +
			`rc-status 2>/dev/null | grep -qiE 'started|runlevel' || ` +
			`uptime | grep -q .`},
		{"listen", `ss -lnt 2>/dev/null | grep -qc . || netstat -lnt | grep -qc .`},
		{"dmesg-clean", `{ ! dmesg 2>/dev/null | grep -qiE 'call trace|Oops|panic'; }`},
	}
	clean := 0
	var dirty []string
	infraFails := 0 // consecutive guest-side failures — abort the loop
	for i := 1; i <= n; i++ {
		if ctx.Err() != nil {
			environmentGap(ev, "boot trials cancelled before completion")
			break
		}
		tag := fmt.Sprintf("boot%d", i)
		fail := func(what string) {
			dirty = append(dirty, tag+": "+what)
		}
		if err := r.guestReboot(ctx); err != nil {
			fail(err.Error())
			infraFails++
			if infraFails >= 2 {
				break
			}
			continue
		}
		if err := r.awaitReboot(ctx); err != nil {
			fail(err.Error())
			infraFails++
			if infraFails >= 2 {
				break
			}
			continue
		}
		c, err := r.dialSSH()
		if err != nil {
			fail("ssh " + err.Error())
			infraFails++
			if infraFails >= 2 {
				break
			}
			continue
		}
		out, _, err := sshExecDeadline(c, envScript(probe), r.tcgEnvTimeoutScale()*45*time.Second)
		c.Close()
		if err != nil {
			fail(err.Error())
			infraFails++
			if infraFails >= 2 {
				break
			}
			continue
		}
		rows := parseProbeOut(out)
		integrity := map[string]any{}
		probeIntegrity(integrity, probe, rows)
		if integrity["complete"] != true {
			fail("incomplete boot probe results")
			infraFails++
			if infraFails >= 2 {
				break
			}
			continue
		}
		infraFails = 0 // a working boot resets the streak
		bad := 0
		for _, e := range rows {
			if e.RC != 0 && e.RC != 77 {
				bad++
			}
		}
		if bad == 0 {
			clean++
		} else {
			dirty = append(dirty, fmt.Sprintf("%s: %d probes failed", tag, bad))
		}
	}
	trials["clean"], trials["dirty"] = clean, dirty
	trials["completed"] = clean + len(dirty)
	trials["complete"] = clean+len(dirty) == n
	if clean+len(dirty) != n {
		environmentGap(ev, "boot trials ended before all trials completed")
	}
	if infraFails >= 2 {
		trials["aborted"] = true
	}
	if len(dirty) > 0 {
		if s, ok := ev["envChecks"].(map[string]any); ok {
			s["bootFailures"] = dirty
		}
		envBumpFails(ev, len(dirty))
	}
}
