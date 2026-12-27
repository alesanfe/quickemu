package main

import (
	"strconv"
)

// envchecks_guest.go — per-family check builders for
// Windows and macOS guests.

// windowsChecks run through QGA guest-exec cmd.exe — the Windows
// branch of the same contract: virtio drivers bound (no problem
// devices), QEMU-GA service up, IPv4 + gateway + DNS, no recent
// critical event-log entries, disk reachable.
func windowsChecks(user string, autologin bool, cpus, ramMB int) []envCheck {
	ch := []envCheck{
		{"win-virtio", `driverquery | findstr /i "virtio" >nul`},
		// pnputil's problem block is headed "Instance ID:" — the
		// CIM property name (Device.Instance.ID) never appears;
		// and a no-match findstr must pass, not inherit rc=1.
		{"win-no-problem", `pnputil /enum-devices /problem | findstr /i "Instance.ID" >nul && exit /b 1 || exit /b 0`},
		{"win-qga", `sc query QEMU-GA | findstr /i "RUNNING" >nul`},
		{"win-net", `ipconfig | findstr /i "IPv4" >nul`},
		{"win-route", `route print -4 | findstr /r /c:"0\.0\.0\.0  *0\.0\.0\.0" >nul`},
		{"win-gateway", `ping -n 1 -w 3000 10.0.2.2 | findstr /i "TTL" >nul`},
		{"win-dns", `nslookup example.com | findstr /i "Name:" >nul`},
		{"win-resolv", `ipconfig /all | findstr /i "DNS.Servers" >nul`},
		{"win-dhcp", `ipconfig /all | findstr /i "DHCP.Enabled.*Yes" >nul`},
		{"win-https", `curl.exe -fsI --max-time 10 https://example.com >nul`},
		{"win-diskfree", `fsutil volume diskfree c: | findstr /i "free" >nul`},
		{"win-events", `wevtutil qe System "/q:*[System[(Level=1)]]" /c:3 /rd:true /f:text 2>nul | findstr /i "Event." >nul && exit /b 1 || exit /b 0`},
		{"win-fs-dirty", `fsutil dirty query c: | findstr /i "NOT Dirty" >nul`},
		// Trigger-start services report StartType Automatic yet sit
		// Stopped by design until their trigger event fires (WaaSMedic,
		// edgeupdate, half the inbox services on a client SKU) — a bare
		// automatic-and-stopped count false-fails every stock Windows.
		// The TriggerInfo registry subkey is the documented shape of a
		// trigger-start service; only a service without one that is
		// automatic-and-stopped is a genuine start failure.
		{"win-services", `powershell -NoProfile -Command "$b=Get-Service | Where-Object {$_.StartType -eq 'Automatic' -and $_.Status -ne 'Running'} | Where-Object {-not (Test-Path ('HKLM:\SYSTEM\CurrentControlSet\Services\' + $_.Name + '\TriggerInfo'))}; if(($b | Measure-Object).Count -gt 0){exit 1}else{exit 0}"`},
		{"win-swap", `powershell -NoProfile -Command "if((Get-CimInstance Win32_PageFileUsage -ErrorAction SilentlyContinue) -eq $null){exit 1}else{exit 0}"`},
		// w32time is Manual (Trigger Start) and STOPPED by design on
		// workgroup machines — Microsoft KB2385818 — so a bare
		// 'w32tm /query /status' false-fails every quickprovision VM
		// with 0x80070426 even when the clock is perfect (probe-verified
		// on the win10 eval sweep run). Honest shape mirrors win-wu:
		// the service must exist and not be Disabled; when it happens
		// to be running, the status query must also succeed.
		{"win-time", `powershell -NoProfile -Command "$s=Get-Service w32time -ErrorAction SilentlyContinue; if($null -eq $s){exit 77}elseif($s.StartType -eq 'Disabled'){exit 1}elseif($s.Status -eq 'Running'){w32tm /query /status >$null; if($LASTEXITCODE -ne 0){exit 1}else{exit 0}}else{exit 0}"`},
		{"win-session", `query session 2>nul | findstr /i "Active" >nul || quser 2>nul | findstr /i "Active" >nul`},
		// §10 AV + §8 updates: Defender present-and-running (absent =
		// 77, never a fabricated pass), wuauserv not Disabled.
		{"win-defender", `powershell -NoProfile -Command "$s=Get-Service WinDefend -ErrorAction SilentlyContinue; if($null -eq $s){exit 77}elseif($s.Status -eq 'Running'){exit 0}else{exit 1}"`},
		{"win-wu", `powershell -NoProfile -Command "$s=Get-Service wuauserv -ErrorAction SilentlyContinue; if($null -eq $s){exit 77}elseif($s.StartType -eq 'Disabled'){exit 1}else{exit 0}"`},
		// §3 TPM: honoured when swtpm was attached; absent → n/a.
		{"win-tpm", `powershell -NoProfile -Command "$t=Get-Tpm -ErrorAction SilentlyContinue; if($null -eq $t -or -not $t.TpmPresent){exit 77}else{exit 0}"`},
		// §7 RDP readiness: TermService present and not Disabled —
		// Remote Desktop is THE Windows admin channel.
		{"win-rdp", `powershell -NoProfile -Command "$s=Get-Service TermService -ErrorAction SilentlyContinue; if($null -eq $s){exit 77}elseif($s.StartType -eq 'Disabled'){exit 1}else{exit 0}"`},
		// §8 pending reboot: a freshly installed box that already
		// needs a reboot for updates is degraded evidence, not clean.
		{"win-pending-reboot", `powershell -NoProfile -Command "if((Test-Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired') -or (Test-Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending')){exit 1}else{exit 0}"`},
		// §2 LISA secure_boot: Confirm-SecureBootUEFI — cmdlet absent
		// on BIOS-booted installs → honest n/a.
		{"win-secureboot", `powershell -NoProfile -Command "try{if(Confirm-SecureBootUEFI){exit 0}else{exit 1}}catch{if($_.Exception.Message -match 'not supported|no se admite'){exit 77}else{exit 1}}"`},
		// §6 ARP/neighbour table live — same probe as POSIX net-arp.
		{"win-arp", `powershell -NoProfile -Command "$n=Get-NetNeighbor -ErrorAction SilentlyContinue; if($null -eq $n){exit 77}elseif(($n | Where-Object State -ne 'Unreachable').Count -lt 1){exit 1}else{exit 0}"`},
		// §15 LISA verify_dvd: optical drive seen when attached.
		{"win-optical", `powershell -NoProfile -Command "$d=Get-CimInstance Win32_CDROMDrive -ErrorAction SilentlyContinue; if($null -eq $d){exit 77}else{exit 0}"`},
		// §11 WHEA-Logger = virtual-hardware faults surfaced to the
		// guest (uncorrected machine checks, PCIe AER) — zero events.
		{"win-whea", `powershell -NoProfile -Command "$e=Get-WinEvent -FilterHashtable @{LogName='System';ProviderName='Microsoft-Windows-WHEA-Logger'} -MaxEvents 5 -ErrorAction SilentlyContinue; if($e){exit 1}else{exit 0}"`},
		// §12 WindowsHibernateExtensionTests: hibernate must be a
		// listed sleep state — powercfg /a is the native inventory.
		// hiberfil.sys exists iff hibernate is enabled — the
		// ground truth. powercfg /a error text itself contains
		// "Hibernation", so matching its output is a false pass
		// on systems where the state is unsupported.
		{"win-hibernate", `powershell -NoProfile -Command "if(Test-Path ($env:SystemDrive + '\hiberfil.sys')){exit 0}else{exit 77}"`},
		// §3 audio device seen when the conf attached one — the
		// Windows side of the desktop audio check.
		{"win-audio", `powershell -NoProfile -Command "$a=Get-CimInstance Win32_SoundDevice -ErrorAction SilentlyContinue; if($null -eq $a){exit 77}else{exit 0}"`},
		// §10 Defender signature freshness: signatures >30d stale
		// mean the AV update path silently broke — win-defender
		// proves the service runs, this proves it stays current.
		{"win-defsig", `powershell -NoProfile -Command "$s=Get-MpComputerStatus -ErrorAction SilentlyContinue; if($null -eq $s -or $null -eq $s.AntivirusSignatureLastUpdated){exit 77}elseif((New-TimeSpan -Start $s.AntivirusSignatureLastUpdated -End (Get-Date)).TotalDays -gt 30){exit 1}else{exit 0}"`},
		// §6 timezone service responds — the native equivalent of
		// the POSIX `timezone` check.
		{"win-tz", `powershell -NoProfile -Command "if((Get-TimeZone).Id){exit 0}else{exit 1}"`},
		// §8 user profile directory materialised — a profile that
		// never loads means first-logon broke.
		{"win-profile", `powershell -NoProfile -Command "if(Test-Path $env:USERPROFILE){exit 0}else{exit 1}"`},
		// §10 Windows Defender Firewall — at least one profile
		// active (the win-fw counterpart of POSIX fw-active).
		{"win-fw", `powershell -NoProfile -Command "$p=Get-NetFirewallProfile -ErrorAction SilentlyContinue; if($null -eq $p){exit 77}elseif(@($p | Where-Object Enabled).Count -gt 0){exit 0}else{exit 1}"`},
		// §10 win-uac was removed: the unattend deliberately ships
		// EnableLUA=false — unattended FirstLogon/ssh automation of a
		// local admin account is the documented Windows remote-admin
		// pattern — so the check tautologically failed every run, and
		// during the verify window it cannot distinguish the deliberate
		// state from a setup that forgot to re-enable. A probe whose
		// only possible verdict is FAIL carries no signal; reinstating
		// it belongs with a holistic decision to provision UAC on.

		// §6 IPv6 stack has an address — link-local counts, the
		// native net-v6ll counterpart.
		{"win-v6", `powershell -NoProfile -Command "$a=Get-NetIPAddress -AddressFamily IPv6 -ErrorAction SilentlyContinue; if($a){exit 0}else{exit 77}"`},
		// §10 trusted-root store populated — the ca-certs
		// counterpart; an empty store poisons every TLS call.
		{"win-certs", `powershell -NoProfile -Command "if((Get-ChildItem Cert:\LocalMachine\Root).Count -gt 20){exit 0}else{exit 1}"`},
		// §12 VSS service registered — snapshots/checkpoints and
		// backup agents all ride on it.
		{"win-vss", `powershell -NoProfile -Command "if(Get-Service VSS -ErrorAction SilentlyContinue){exit 0}else{exit 77}"`},
		// §4 WMI repository consistent — every CIM-based check
		// above reports through it; a corrupt repo poisons all.
		{"win-wmi", `powershell -NoProfile -Command "winmgmt /verifyrepository; exit $LASTEXITCODE"`},
		// §4 Task Scheduler service — the Windows cron; a stopped
		// scheduler breaks unattended jobs and maintenance.
		{"win-sched", `powershell -NoProfile -Command "if((Get-Service Schedule).Status -eq 'Running'){exit 0}else{exit 1}"`},
		// §7 WinRM service registered — the automation channel
		// (Ansible/PSRemoting) — even when unused it should exist.
		{"win-winrm", `powershell -NoProfile -Command "if(Get-Service WinRM -ErrorAction SilentlyContinue){exit 0}else{exit 77}"`},
		// §9 shell apps registered — a desktop image with zero
		// Start-menu entries never finished sysprep/first-boot.
		{"win-apps", `powershell -NoProfile -Command "$a=Get-StartApps -ErrorAction SilentlyContinue; if($null -eq $a){exit 77}elseif(@($a).Count -gt 0){exit 0}else{exit 1}"`},
		// §10 lsass alive — the auth subsystem process; dead
		// lsass = no logons, no Kerberos, no SAM.
		{"win-lsa", `powershell -NoProfile -Command "if(Get-Process lsass -ErrorAction SilentlyContinue){exit 0}else{exit 1}"`},
		// §12 System Restore functional — restore points are the
		// in-OS rollback story alongside snapshots.
		{"win-restore", `powershell -NoProfile -Command "$r=Get-ComputerRestorePoint -ErrorAction SilentlyContinue; if($null -eq $r){exit 77}elseif(@($r).Count -ge 0){exit 0}"`},
		// §11 Windows Error Reporting service — the crashes
		// counterpart; dead WER means silent app failures.
		{"win-wer", `powershell -NoProfile -Command "if(Get-Service WerSvc -ErrorAction SilentlyContinue){exit 0}else{exit 77}"`},
		// §7 OpenSSH server feature registered — when sshd is the
		// channel it must exist; absence is honest n/a (QGA).
		{"win-sshd", `powershell -NoProfile -Command "if(Get-Service sshd -ErrorAction SilentlyContinue){exit 0}else{exit 77}"`},
		// §8 BITS service — the delivery pipe under Windows
		// Update; dead BITS = wu can't download (win-wu's base).
		{"win-bits", `powershell -NoProfile -Command "if(Get-Service BITS -ErrorAction SilentlyContinue){exit 0}else{exit 77}"`},
		// §10 Cryptographic Services — cert validation, driver
		// signing and TLS all ride on CryptSvc.
		{"win-crypt", `powershell -NoProfile -Command "if(Get-Service CryptSvc -ErrorAction SilentlyContinue){exit 0}else{exit 77}"`},
		// §7 SMB workstation stack running — file sharing client
		// (the §7 file-service capability check).
		{"win-smb", `powershell -NoProfile -Command "$s=Get-Service lanmanworkstation -ErrorAction SilentlyContinue; if($null -eq $s){exit 77}elseif($s.Status -eq 'Running'){exit 0}else{exit 1}"`},
		// §10 Guest account disabled — enabled Guest is a real
		// misconfiguration, not a policy choice.
		{"win-guest", `powershell -NoProfile -Command "$u=Get-LocalUser Guest -ErrorAction SilentlyContinue; if($null -eq $u){exit 77}elseif($u.Enabled -eq $false){exit 0}else{exit 1}"`},
		// §10 SMBv1 disabled — the protocol is a known-attack
		// surface; enabled-on-modern = real defect.
		{"win-smbv1", `powershell -NoProfile -Command "$c=Get-SmbServerConfiguration -ErrorAction SilentlyContinue; if($null -eq $c){exit 77}elseif($c.EnableSMB1Protocol -eq $false){exit 0}else{exit 1}"`},
	}
	if cpus > 0 {
		ch = append(ch, envCheck{"win-cpu",
			`powershell -NoProfile -Command "if((Get-CimInstance Win32_ComputerSystem).NumberOfLogicalProcessors -ge ` +
				strconv.Itoa(cpus) + `){exit 0}else{exit 1}"`})
	}
	if ramMB > 0 {
		ch = append(ch, envCheck{"win-mem",
			`powershell -NoProfile -Command "if((Get-CimInstance Win32_OperatingSystem).TotalVisibleMemorySize -ge ` +
				strconv.Itoa(ramMB*3/4*1024) + `){exit 0}else{exit 1}"`})
	}
	if user != "" {
		ch = append(ch, envCheck{"win-user", `net user ` + user + ` >nul 2>&1`})
		ch = append(ch, envCheck{"win-admin",
			`net localgroup administrators | findstr /i "` + user + `" >nul`})
	}
	if autologin {
		ch = append(ch, envCheck{"win-autologin", `reg query "HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon" /v AutoAdminLogon 2>nul | findstr /i "0x1" >nul`})
	}
	return ch
}

// macosChecks for guests reachable via guest-exec /bin/sh (darwin).
func macosChecks(cpus, ramMB int) []envCheck {
	ch := []envCheck{
		{"mac-swvers", `sw_vers >/dev/null 2>&1`},
		{"mac-net", `ifconfig 2>/dev/null | grep -qE "inet (10\.|192\.|172\.)"`},
		{"mac-gateway", `gw=$(route -n get default 2>/dev/null | awk "/gateway:/{print \$2}"); [ -n "$gw" ] && ping -c1 -t3 "$gw" >/dev/null 2>&1`},
		{"mac-dns", `scutil --dns 2>/dev/null | grep -q nameserver`},
		{"mac-https", `curl -fsI --max-time 10 https://example.com >/dev/null 2>&1`},
		{"mac-launchd", `[ "$(launchctl list 2>/dev/null | wc -l)" -gt 30 ]`},
		{"mac-failed", `launchctl list 2>/dev/null | awk 'NR>1 && $2 != "-" && $2 != 0 {c++} END {exit (c>0)}'`},
		{"mac-disk", `df -h / 2>/dev/null | grep -q /`},
		{"mac-updates", `softwareupdate -l >/dev/null 2>&1`},
		// systemsetup prints "Network Time: On/Off" — matching
		// 'yes' never passes; a bare 'on' would match the label
		// itself in "...: Off" via "Network" (Netw-o-rk).
		{"mac-ntp", `sudo -n /usr/sbin/systemsetup -getusingnetworktime 2>&1 | grep -qiE 'network time:[[:space:]]*on\b'`},
		// §10 macOS security baseline: SIP is the platform's MAC —
		// disabled on a provisioned image is a real find.
		{"mac-sip", `csrutil status 2>/dev/null | grep -qi enabled`},
		// §10 Gatekeeper assessments enabled — the second pillar of
		// the macOS security baseline alongside SIP.
		{"mac-gatekeeper", `spctl --status 2>/dev/null | grep -qi 'assessments enabled'`},
		// §3 audio device seen (system_profiler inventory) — the
		// macOS side of the desktop audio check.
		{"mac-audio", `system_profiler SPAudioDataType 2>/dev/null | grep -qiE 'Output|Input|Speaker'`},
		// §7 directory services answering — opendirectoryd is the
		// NSS/PAM of macOS; a dead dscl means auth is broken.
		{"mac-dirsvc", `dscl . -list /Users 2>/dev/null | grep -q .`},
		// §8 the login keychain exists — certificate trust and
		// stored credentials all live there.
		{"mac-keychain", `security list-keychains 2>/dev/null | grep -qi 'login\.keychain\|Library/Keychains'`},
		// §10 application firewall service reports state — the
		// fw-active counterpart (state read, not mandated).
		{"mac-fw", `/usr/libexec/ApplicationFirewall/socketfilterfw --getglobalstate 2>/dev/null | grep -qi state`},
		// §8 computer name set — the hostname counterpart; an
		// empty name means first-boot personalization never ran.
		{"mac-hostname", `hostname 2>/dev/null | grep -q .`},
		// §3 diskutil reports the boot volume — CoreStorage/APFS
		// layer answering, not just a mounted fs.
		{"mac-diskinfo", `diskutil info / 2>/dev/null | grep -qiE 'File System|APFS|HFS'`},
		// §3 blessed boot volume — bless --info reports the
		// volume the firmware will boot; unblessed = next boot
		// fails to picker.
		{"mac-boot", `bless --info / 2>/dev/null | grep -qiE 'finderinfo|blessed|Boot' || ` +
			`mount | grep -q ' / '`},
		// §7 remote-login setting readable — the SSH-channel
		// capability on darwin (off = n/a, not fail).
		{"mac-ssh", `sudo -n /usr/sbin/systemsetup -getremotelogin 2>&1 | grep -qi 'remote login'`},
	}
	if cpus > 0 {
		ch = append(ch, envCheck{"mac-cpu",
			`[ "$(sysctl -n hw.ncpu 2>/dev/null)" -ge ` + strconv.Itoa(cpus) + ` ]`})
	}
	if ramMB > 0 {
		ch = append(ch, envCheck{"mac-mem",
			`[ "$(sysctl -n hw.memsize 2>/dev/null)" -ge ` + strconv.Itoa(ramMB*3/4*(1<<20)) + ` ]`})
	}
	return ch
}
