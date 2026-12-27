package main

import (
	"fmt"
	"os"
	"strings"
)

// winTimeZoneIANA maps the common IANA zone names to their Windows
// time-zone ids (CLDR windowsZones canonical mappings). Windows setup
// applies unattend TimeZone values verbatim, and evaluation media
// default to Pacific Time — with qemu's `-rtc base=localtime` the wall
// clock then reads correctly but every UTC derivation (TLS validity
// windows, Kerberos, event timestamps) lands hours off true UTC.
// Probe-verified on the win10 eval sweep run: clockSkewSec 32398 (the
// exact CET-vs-Pacific 9h gap) and curl.exe aborting TLS handshakes
// with rc 35. Only zones whose Windows counterpart genuinely exists
// ship here; unknown hosts simply omit the element (media default —
// never worse than the pre-fix behaviour).
var winTimeZoneIANA = map[string]string{
	"UTC":                            "UTC",
	"Etc/UTC":                        "UTC",
	"Etc/Universal":                  "UTC",
	"Europe/London":                  "GMT Standard Time",
	"Europe/Dublin":                  "GMT Standard Time",
	"Europe/Lisbon":                  "GMT Standard Time",
	"Europe/Madrid":                  "Romance Standard Time",
	"Europe/Paris":                   "Romance Standard Time",
	"Europe/Brussels":                "Romance Standard Time",
	"Europe/Berlin":                  "W. Europe Standard Time",
	"Europe/Amsterdam":               "W. Europe Standard Time",
	"Europe/Rome":                    "W. Europe Standard Time",
	"Europe/Stockholm":               "W. Europe Standard Time",
	"Europe/Vienna":                  "W. Europe Standard Time",
	"Europe/Oslo":                    "W. Europe Standard Time",
	"Europe/Copenhagen":              "Romance Standard Time",
	"Europe/Warsaw":                  "Central European Standard Time",
	"Europe/Prague":                  "Central Europe Standard Time",
	"Europe/Budapest":                "Central Europe Standard Time",
	"Europe/Athens":                  "GTB Standard Time",
	"Europe/Bucharest":               "GTB Standard Time",
	"Europe/Helsinki":                "FLE Standard Time",
	"Europe/Kyiv":                    "FLE Standard Time",
	"Europe/Istanbul":                "Turkey Standard Time",
	"Europe/Moscow":                  "Russian Standard Time",
	"America/New_York":               "Eastern Standard Time",
	"America/Toronto":                "Eastern Standard Time",
	"America/Chicago":                "Central Standard Time",
	"America/Denver":                 "Mountain Standard Time",
	"America/Phoenix":                "US Mountain Standard Time",
	"America/Los_Angeles":            "Pacific Standard Time",
	"America/Vancouver":              "Pacific Standard Time",
	"America/Anchorage":              "Alaskan Standard Time",
	"Pacific/Honolulu":               "Hawaiian Standard Time",
	"America/Halifax":                "Atlantic Standard Time",
	"America/St_Johns":               "Newfoundland Standard Time",
	"America/Mexico_City":            "Central Standard Time (Mexico)",
	"America/Bogota":                 "SA Pacific Standard Time",
	"America/Lima":                   "SA Pacific Standard Time",
	"America/Santiago":               "Pacific SA Standard Time",
	"America/Caracas":                "Venezuela Standard Time",
	"America/Sao_Paulo":              "E. South America Standard Time",
	"America/Argentina/Buenos_Aires": "Argentina Standard Time",
	"Asia/Dubai":                     "Arabian Standard Time",
	"Asia/Jerusalem":                 "Israel Standard Time",
	"Asia/Kolkata":                   "India Standard Time",
	"Asia/Bangkok":                   "SE Asia Standard Time",
	"Asia/Shanghai":                  "China Standard Time",
	"Asia/Hong_Kong":                 "Hong Kong Standard Time",
	"Asia/Singapore":                 "Singapore Standard Time",
	"Asia/Tokyo":                     "Tokyo Standard Time",
	"Asia/Seoul":                     "Korea Standard Time",
	"Australia/Perth":                "W. Australia Standard Time",
	"Australia/Brisbane":             "E. Australia Standard Time",
	"Australia/Sydney":               "AUS Eastern Standard Time",
	"Australia/Melbourne":            "AUS Eastern Standard Time",
	"Pacific/Auckland":               "New Zealand Standard Time",
	"Africa/Cairo":                   "Egypt Standard Time",
	"Africa/Lagos":                   "W. Central Africa Standard Time",
	"Africa/Johannesburg":            "South Africa Standard Time",
}

// winHostTimeZone resolves the provisioning host's zone to a Windows
// tz id; "" when the host zone is unknown or unmapped. Linux hosts
// expose the IANA name through the /etc/localtime symlink; TZ wins
// when exported (containers, odd distro layouts).
func winHostTimeZone() string {
	iana := strings.TrimPrefix(os.Getenv("TZ"), ":")
	if tz := winTimeZoneIANA[iana]; tz != "" {
		return tz
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if idx := strings.Index(target, "zoneinfo/"); idx >= 0 {
			iana = target[idx+len("zoneinfo/"):]
		}
	}
	return winTimeZoneIANA[iana]
}

func xmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;", "<", "&lt;", ">", "&gt;",
		`"`, "&quot;", `'`, "&apos;")
	return r.Replace(s)
}

// winNetBIOSName coerces an arbitrary hostname into the shape Windows
// setup accepts for ComputerName: at most 15 bytes, letters/digits/
// hyphens only, not all digits, no leading or trailing hyphen. Setup
// hard-fails the offlineServicing pass otherwise — a VM named e.g.
// "windows-server-2019" (19 chars) dies at first boot with "Windows
// could not apply unattend settings during pass [offlineServicing]"
// and sits on a modal dialog until the install watchdog times out.
func winNetBIOSName(host string) string {
	var b []byte
	for i := 0; i < len(host); i++ {
		c := host[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' {
			b = append(b, c)
		}
	}
	name := strings.Trim(string(b), "-")
	fallback := strings.TrimRight(name[:min(len(name), 15)], "-")
	if len(name) <= 15 {
		if name == "" || winAllDigits(name) {
			return "quickemu-vm"
		}
		return name
	}
	// Preserve a trailing digit run (release years distinguish VM
	// names) when one exists: head + '-' + digits within 15 bytes.
	digits := 0
	for i := len(name) - 1; i >= 0 && name[i] >= '0' && name[i] <= '9'; i-- {
		digits++
	}
	if digits > 0 && digits < 14 {
		head := 15 - digits - 1
		cand := strings.TrimRight(name[:head], "-") + "-" + name[len(name)-digits:]
		if len(cand) <= 15 && !winAllDigits(cand) {
			return cand
		}
	}
	if fallback == "" || winAllDigits(fallback) {
		return "quickemu-vm"
	}
	return fallback
}

func winAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// winPassword resolves the account password for the unattend file —
// Windows (and especially Server) enforces complexity, so an empty
// profile password gets a compliant default rather than a weak one
// that would make the specialize pass fail silently.
func winPassword(p *Profile) string {
	if p.Identity.Password != "" {
		return p.Identity.Password
	}
	return "Quickemu#2026"
}

// winCulture maps a POSIX lang ("es_ES", "en_GB") to the
// (culture, langID) pair the unattend template wants. Falls back to
// en-US for anything unmapped.
func winCulture(lang string) (culture, langID string) {
	m := map[string][2]string{
		"en_gb": {"en-GB", "0809"}, "es_es": {"es-ES", "0c0a"},
		"es_mx": {"es-MX", "080a"}, "fr_fr": {"fr-FR", "040c"},
		"de_de": {"de-DE", "0407"}, "it_it": {"it-IT", "0410"},
		"pt_pt": {"pt-PT", "0816"}, "pt_br": {"pt-BR", "0416"},
		"nl_nl": {"nl-NL", "0413"}, "ja_jp": {"ja-JP", "0411"},
		"ko_kr": {"ko-KR", "0412"}, "zh_cn": {"zh-CN", "0804"},
	}
	k := strings.ToLower(strings.SplitN(lang, ".", 2)[0])
	if c, ok := m[k]; ok {
		return c[0], c[1]
	}
	return "en-US", "0409"
}

// winDriverDir maps the catalog os/release to the virtio-win driver
// directory flavour used in the unattend DriverPaths.
func winDriverDir(osName, release string) string {
	if osName == "windows-server" {
		// virtio-win server dirs are 2kXX (no 'w' prefix — that is the
		// client flavour w10/w11). Verified against virtio-win.iso.
		switch release {
		case "2025":
			return "2k25"
		case "2022":
			return "2k22"
		case "2019":
			return "2k19"
		default:
			return "2k16"
		}
	}
	if release == "10" {
		return "w10"
	}
	return "w11"
}

// winDriverPaths emits the DriverPaths entries. Windows assigns
// optical-drive letters by device-enumeration order, which shifts
// with the media mix (install ISO, virtio-win, unattended.iso) — a
// single hardcoded letter silently drops every virtio driver when it
// guesses wrong. Only virtio-win.iso carries these directories, so
// listing each driver under every plausible letter (D:–H:) costs a
// few KB of XML and Setup skips the paths that don't exist.
func winDriverPaths(drv string) string {
	cats := []string{"qemufwcfg", "vioinput", "vioscsi", "viostor",
		"vioserial", "viorng", "NetKVM", "viofs", "Balloon"}
	var b strings.Builder
	n := 0
	add := func(letter, cat string) {
		n++
		fmt.Fprintf(&b, `        <PathAndCredentials wcm:action="add" wcm:keyValue="%d">
          <Path>%s:\%s\%s\amd64</Path>
        </PathAndCredentials>
`, n, letter, cat, drv)
	}
	for _, c := range cats {
		for _, l := range []string{"D", "E", "F", "G", "H"} {
			add(l, c)
		}
	}
	if drv == "w10" {
		for _, l := range []string{"D", "E", "F", "G", "H"} {
			add(l, "qxldod")
		}
	}
	return b.String()
}

// renderAutounattend adapts quickget-vm's proven template: profile
// identity/locale substituted, virtio DriverPaths kept (the installer
// disk is virtio — without these the setup sees no target disk), and
// FirstLogonCommands extended to bring up OpenSSH before powering
// off — the qemu exit is the run's install-complete signal.
func renderAutounattend(p *Profile, pubkey string) string {
	return renderAutounattendVariant(p, pubkey, false)
}

// renderAutounattendBIOS is the MBR/BIOS variant — required when the
// run boots SeaBIOS (TCG Windows Server: OVMF's optical boot times
// out under emulation, a documented QEMU+OVMF bug). GPT partition
// types (EFI/MSR) are meaningless on MBR and Setup would refuse the
// disk, so the layout becomes WinRE + System Reserved + Windows.
func renderAutounattendBIOS(p *Profile, pubkey string) string {
	return renderAutounattendVariant(p, pubkey, true)
}

// autounattendDiskUEFI is the GPT layout: WinRE + EFI + MSR + Windows.
const autounattendDiskUEFI = `      <DiskConfiguration>
        <Disk wcm:action="add">
          <DiskID>0</DiskID>
          <WillWipeDisk>true</WillWipeDisk>
          <CreatePartitions>
            <CreatePartition wcm:action="add">
              <Order>1</Order>
              <Type>Primary</Type>
              <Size>256</Size>
            </CreatePartition>
            <CreatePartition wcm:action="add">
              <Order>2</Order>
              <Type>EFI</Type>
              <Size>128</Size>
            </CreatePartition>
            <CreatePartition wcm:action="add">
              <Order>3</Order>
              <Type>MSR</Type>
              <Size>128</Size>
            </CreatePartition>
            <CreatePartition wcm:action="add">
              <Order>4</Order>
              <Type>Primary</Type>
              <Extend>true</Extend>
            </CreatePartition>
          </CreatePartitions>
          <ModifyPartitions>
            <ModifyPartition wcm:action="add">
              <Order>1</Order>
              <PartitionID>1</PartitionID>
              <Label>WINRE</Label>
              <Format>NTFS</Format>
              <TypeID>DE94BBA4-06D1-4D40-A16A-BFD50179D6AC</TypeID>
            </ModifyPartition>
            <ModifyPartition wcm:action="add">
              <Order>2</Order>
              <PartitionID>2</PartitionID>
              <Label>System</Label>
              <Format>FAT32</Format>
            </ModifyPartition>
            <ModifyPartition wcm:action="add">
              <Order>3</Order>
              <PartitionID>3</PartitionID>
            </ModifyPartition>
            <ModifyPartition wcm:action="add">
              <Order>4</Order>
              <PartitionID>4</PartitionID>
              <Label>Windows</Label>
              <Letter>C</Letter>
              <Format>NTFS</Format>
            </ModifyPartition>
          </ModifyPartitions>
        </Disk>
      </DiskConfiguration>`

// autounattendDiskMBR is the BIOS layout: WinRE + System Reserved +
// Windows — no EFI/MSR (GPT-only types), no TypeID GUIDs.
const autounattendDiskMBR = `      <DiskConfiguration>
        <Disk wcm:action="add">
          <DiskID>0</DiskID>
          <WillWipeDisk>true</WillWipeDisk>
          <CreatePartitions>
            <CreatePartition wcm:action="add">
              <Order>1</Order>
              <Type>Primary</Type>
              <Size>600</Size>
            </CreatePartition>
            <CreatePartition wcm:action="add">
              <Order>2</Order>
              <Type>Primary</Type>
              <Size>500</Size>
            </CreatePartition>
            <CreatePartition wcm:action="add">
              <Order>3</Order>
              <Type>Primary</Type>
              <Extend>true</Extend>
            </CreatePartition>
          </CreatePartitions>
          <ModifyPartitions>
            <ModifyPartition wcm:action="add">
              <Order>1</Order>
              <PartitionID>1</PartitionID>
              <Label>WINRE</Label>
              <Format>NTFS</Format>
            </ModifyPartition>
            <ModifyPartition wcm:action="add">
              <Order>2</Order>
              <PartitionID>2</PartitionID>
              <Label>System Reserved</Label>
              <Format>NTFS</Format>
            </ModifyPartition>
            <ModifyPartition wcm:action="add">
              <Order>3</Order>
              <PartitionID>3</PartitionID>
              <Label>Windows</Label>
              <Letter>C</Letter>
              <Format>NTFS</Format>
            </ModifyPartition>
          </ModifyPartitions>
        </Disk>
      </DiskConfiguration>`

func renderAutounattendVariant(p *Profile, pubkey string, bios bool) string {
	culture, langID := winCulture(p.Locale.Lang)
	diskCfg, installPart := autounattendDiskUEFI, "4"
	if bios {
		diskCfg, installPart = autounattendDiskMBR, "3"
	}
	drv := winDriverDir(p.System.OS, p.System.Release)
	user := xmlEscape(p.Identity.Username)
	pass := xmlEscape(winPassword(p))
	host := xmlEscape(winNetBIOSName(p.Identity.Hostname))
	pubkey = strings.TrimSpace(pubkey)
	// Eval media is single-edition and pre-licensed — an explicit
	// product key mismatches the image and aborts setup, exactly the
	// reason server evals omit it.
	specKey := ""
	if !p.System.WindowsEval {
		specKey = `
      <ProductKey>` + winProductKey(p.System.OS, p.System.Release) + `</ProductKey>`
	}
	// Pin the guest zone to the provisioning host's: evaluation media
	// default to Pacific Time, and with qemu's localtime RTC the UTC
	// derivations then land hours off (clockSkewSec 32398 and TLS rc 35
	// in the win10 sweep run). Unknown host zones omit the element —
	// the media default is never worse than pre-fix behaviour.
	tz := ""
	if hostTZ := winHostTimeZone(); hostTZ != "" {
		tz = `
      <TimeZone>` + hostTZ + `</TimeZone>`
	}

	return `<?xml version="1.0" encoding="utf-8"?>
<unattend xmlns="urn:schemas-microsoft-com:unattend"
  xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State"
  xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <settings pass="offlineServicing">
    <component name="Microsoft-Windows-LUA-Settings" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <EnableLUA>false</EnableLUA>
    </component>
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <ComputerName>` + host + `</ComputerName>
    </component>
  </settings>
  <settings pass="generalize">
    <component name="Microsoft-Windows-PnPSysprep" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <PersistAllDeviceInstalls>true</PersistAllDeviceInstalls>
    </component>
    <component name="Microsoft-Windows-Security-SPP" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <SkipRearm>1</SkipRearm>
    </component>
  </settings>
  <settings pass="specialize">
    <component name="Microsoft-Windows-Security-SPP-UX" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <SkipAutoActivation>true</SkipAutoActivation>
    </component>
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <ComputerName>` + host + `</ComputerName>` + specKey + `
    </component>
    <component name="Microsoft-Windows-SQMApi" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <CEIPEnabled>0</CEIPEnabled>
    </component>
  </settings>
  <settings pass="windowsPE">
    <component name="Microsoft-Windows-International-Core-WinPE" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <SetupUILanguage>
        <UILanguage>` + culture + `</UILanguage>
      </SetupUILanguage>
      <InputLocale>` + langID + `:0000` + langID + `</InputLocale>
      <SystemLocale>` + culture + `</SystemLocale>
      <UILanguage>` + culture + `</UILanguage>
      <UserLocale>` + culture + `</UserLocale>
    </component>
    <component name="Microsoft-Windows-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <Diagnostics>
        <OptIn>false</OptIn>
      </Diagnostics>
` + diskCfg + `
      <DynamicUpdate>
        <Enable>true</Enable>
        <WillShowUI>Never</WillShowUI>
      </DynamicUpdate>
      <ImageInstall>
        <OSImage>` + winInstallFrom(p.System.OS) + `
          <InstallTo>
            <DiskID>0</DiskID>
            <PartitionID>` + installPart + `</PartitionID>
          </InstallTo>
          <InstallToAvailablePartition>false</InstallToAvailablePartition>
        </OSImage>
      </ImageInstall>
      <RunSynchronous>
        <RunSynchronousCommand wcm:action="add">
          <Order>1</Order>
          <Path>reg add HKLM\System\Setup\LabConfig /v BypassCPUCheck /t REG_DWORD /d 0x00000001 /f</Path>
        </RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add">
          <Order>2</Order>
          <Path>reg add HKLM\System\Setup\LabConfig /v BypassRAMCheck /t REG_DWORD /d 0x00000001 /f</Path>
        </RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add">
          <Order>3</Order>
          <Path>reg add HKLM\System\Setup\LabConfig /v BypassSecureBootCheck /t REG_DWORD /d 0x00000001 /f</Path>
        </RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add">
          <Order>4</Order>
          <Path>reg add HKLM\System\Setup\LabConfig /v BypassTPMCheck /t REG_DWORD /d 0x00000001 /f</Path>
        </RunSynchronousCommand>
      </RunSynchronous>
      <UpgradeData>
        <Upgrade>false</Upgrade>
        <WillShowUI>Never</WillShowUI>
      </UpgradeData>
      <UserData>
        <AcceptEula>true</AcceptEula>
        <FullName>` + user + `</FullName>
        <Organization>Quickemu Project</Organization>
` + winUserDataKey(p.System.OS, p.System.Release, p.System.WindowsEval) + `
      </UserData>
    </component>
    <component name="Microsoft-Windows-PnpCustomizationsWinPE" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" processorArchitecture="amd64" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <DriverPaths>
` + winDriverPaths(drv) + `      </DriverPaths>
    </component>
  </settings>
  <settings pass="oobeSystem">
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <AutoLogon>
        <Password>
          <Value>` + pass + `</Value>
          <PlainText>true</PlainText>
        </Password>
        <Enabled>true</Enabled>
        <Username>` + user + `</Username>
      </AutoLogon>
      <OOBE>
        <HideEULAPage>true</HideEULAPage>
        <HideLocalAccountScreen>true</HideLocalAccountScreen>
        <HideOEMRegistrationScreen>true</HideOEMRegistrationScreen>
        <HideOnlineAccountScreens>true</HideOnlineAccountScreens>
        <HideWirelessSetupInOOBE>true</HideWirelessSetupInOOBE>
        <NetworkLocation>Home</NetworkLocation>
        <ProtectYourPC>3</ProtectYourPC>
        <SkipUserOOBE>true</SkipUserOOBE>
        <SkipMachineOOBE>true</SkipMachineOOBE>
        <VMModeOptimizations>
          <SkipWinREInitialization>true</SkipWinREInitialization>
        </VMModeOptimizations>
      </OOBE>` + tz + `
      <UserAccounts>
        <LocalAccounts>
          <LocalAccount wcm:action="add">
            <Password>
              <Value>` + pass + `</Value>
              <PlainText>true</PlainText>
            </Password>
            <Description>` + user + `</Description>
            <DisplayName>` + user + `</DisplayName>
            <Group>Administrators</Group>
            <Name>` + user + `</Name>
          </LocalAccount>
        </LocalAccounts>
      </UserAccounts>
      <FirstLogonCommands>
        <SynchronousCommand wcm:action="add">
          <CommandLine>powershell -NoProfile -ExecutionPolicy Bypass -Command "foreach($d in 'D','E','F','G','H'){ $p=$d+':\guest-agent\qemu-ga-x86_64.msi'; if(Test-Path $p){ msiexec /i $p /quiet /passive /qn; break } }"</CommandLine>
          <Description>Install Virtio Guest Agent</Description>
          <Order>1</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>` + xmlEscape(winOpenSSHCommand(p.System.OS, p.System.Release)) + `</CommandLine>
          <Description>Install OpenSSH Server</Description>
          <Order>2</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>powershell -NoProfile -Command "New-NetFirewallRule -Name sshd -DisplayName 'OpenSSH Server (sshd)' -Enabled True -Direction Inbound -Protocol TCP -Action Allow -LocalPort 22 | Out-Null"</CommandLine>
          <Description>Allow SSH through the firewall</Description>
          <Order>3</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>powershell -NoProfile -Command "for($i=0;$i -lt 240 -and -not (Get-Service sshd -ErrorAction SilentlyContinue);$i++){Start-Sleep -Seconds 2}; Set-Service sshd -StartupType Automatic -ErrorAction SilentlyContinue; Start-Service sshd -ErrorAction SilentlyContinue"</CommandLine>
          <Description>Enable and start sshd</Description>
          <Order>4</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>reg add "HKLM\SOFTWARE\OpenSSH" /v DefaultShell /t REG_SZ /d "C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe" /f</CommandLine>
          <Description>PowerShell as the SSH default shell</Description>
          <Order>5</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>` + xmlEscape(winAuthKeysCmd(pubkey)) + `</CommandLine>
          <Description>Install the run's SSH authorized key</Description>
          <Order>6</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>cmd /c net accounts /maxpwage:unlimited</CommandLine>
          <Description>Local account passwords never expire</Description>
          <Order>7</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>shutdown /s /t 5 /f</CommandLine>
          <Description>Power off — the run's install-complete signal</Description>
          <Order>8</Order>
        </SynchronousCommand>
      </FirstLogonCommands>
    </component>
  </settings>
</unattend>
`
}

// winUserDataKey emits the windowsPE UserData product-key element.
// Server eval media ships retail-eval images: a volume-channel GVLK
// filters the setup image list to zero ("No images are available"),
// while an empty <Key/> is an invalid value that aborts setup with
// "cannot find the Microsoft Software License Terms". Omit the element
// — InstallFrom selects the image and eval needs no key.
func winUserDataKey(osName, release string, eval bool) string {
	if osName == "windows-server" || eval {
		return ""
	}
	return `
        <ProductKey>
          <Key>` + winProductKey(osName, release) + `</Key>
          <WillShowUI>Never</WillShowUI>
        </ProductKey>`
}

// winOpenSSHCommand emits the FirstLogonCommands CommandLine that
// brings up sshd. Every Windows release installs the Win32-OpenSSH MSI
// from GitHub rather than the in-box OpenSSH.Server capability: the
// capability is a Feature on Demand that downloads through Windows
// Update, and the Server 2019 eval e2e proved it can fail outright —
// no C:\Program Files\OpenSSH, no sshd service, SSH dead. The MSI is a
// direct GitHub download installed synchronously via msiexec, so the
// sshd service is registered the moment the command returns (cmd4's
// Get-Service wait then finds it immediately). ssh-keygen -A generates
// the host keys the MSI does not create. QEMU user-net gives the guest
// outbound HTTPS for the download.
func winOpenSSHCommand(osName, release string) string {
	// FirstLogon races the network: the virtio NIC comes up but
	// slirp DHCP/DNS may still be converging when the command fires —
	// observed live as IWR throwing instantly and msiexec then
	// installing nothing (no C:\openssh.msi, no sshd service). Retry
	// the download for up to ~5min, verify the MSI is a real payload
	// (>1MB; it's ~7MB), and only then install + generate host keys.
	// …yet even a good download did not guarantee sshd: probe-verified
	// on windows-11 (build 26100) — C:\openssh.msi sat complete at
	// 6.1MB with no sshd service at all, while the same msiexec line
	// run interactively installed and started it cleanly. Whatever
	// transient the FirstLogon invocation hit (install timing, service
	// control manager still converging), the only robust contract is
	// self-healing: loop the whole dance until the sshd service
	// actually exists, and log every msiexec pass so the next failure
	// is diagnosable from the guest instead of silent.
	//
	// The retry budget itself proved burnable: probe-verified on the
	// windows-10 Enterprise-eval sweep run (22H2, 19045.2006) — the
	// post-OOBE NIC/NLA bring-up window outlasted all 40 passes, every
	// IWR failed fast inside it, and minutes later github.com answered
	// a manual probe with nothing left to retry (no C:\openssh.msi, no
	// sshd service, no powershell alive). A connectivity gate keeps
	// iterations from burning while the network is still converging —
	// Test-NetConnection's own timeout doubles as backoff — and the
	// wider cap covers the slowest first-boot bring-up without turning
	// truly-unreachable networks into an infinite loop.
	return `powershell -NoProfile -ExecutionPolicy Bypass -Command "` +
		`for($i=0;$i -lt 90;$i++){ if(Get-Service sshd -ErrorAction SilentlyContinue){ break }; ` +
		`if(-not (Test-NetConnection github.com -Port 443 -InformationLevel Quiet -WarningAction SilentlyContinue)){ Start-Sleep -Seconds 10; continue }; ` +
		`try{ if(-not (Test-Path C:\openssh.msi) -or (Get-Item C:\openssh.msi).Length -lt 1000000){ ` +
		`Invoke-WebRequest -Uri 'https://github.com/PowerShell/Win32-OpenSSH/releases/download/v9.8.3.0p2-Preview/OpenSSH-Win64-v9.8.3.0.msi' -OutFile C:\openssh.msi -UseBasicParsing -TimeoutSec 60 }; ` +
		`if((Get-Item C:\openssh.msi).Length -gt 1000000){ ` +
		`Start-Process msiexec -ArgumentList '/i C:\openssh.msi /qn /norestart /L*v C:\openssh-install.log' -Wait }; ` +
		`if(Test-Path 'C:\Program Files\OpenSSH\ssh-keygen.exe'){ & 'C:\Program Files\OpenSSH\ssh-keygen.exe' -A } }catch{}; ` +
		`if(-not (Get-Service sshd -ErrorAction SilentlyContinue)){ Start-Sleep -Seconds 10 } }"`
}

// winAuthKeysCmd emits the FirstLogonCommands CommandLine that installs
// administrators_authorized_keys for the run's key(s). Two transport
// forms already failed on real Server media: a powershell -Command that
// assigned a $path variable lost the "$p" token through the cmd→powershell
// handoff ("=C:\ProgramData…"), and a cmd.exe "if not exist … & (echo …)>"
// group produced no file at all on the Server 2019 e2e. This form uses
// only literal paths and a @() array — no $ variables, no cmd redirect
// operators — on the powershell -Command transport the other commands
// already prove works. Every key lands as its own array element → one
// line each. The caller XML-escapes the result.
func winAuthKeysCmd(pubkey string) string {
	var vals []string
	for _, k := range strings.Split(strings.TrimSpace(pubkey), "\n") {
		if k = strings.TrimSpace(k); k != "" {
			vals = append(vals, "'"+k+"'")
		}
	}
	return `powershell -NoProfile -Command "New-Item -ItemType Directory -Force 'C:\ProgramData\ssh' | Out-Null; ` +
		`Set-Content -LiteralPath 'C:\ProgramData\ssh\administrators_authorized_keys' ` +
		`-Value @(` + strings.Join(vals, ",") + `) -Encoding ascii; ` +
		`icacls 'C:\ProgramData\ssh\administrators_authorized_keys' /inheritance:r ` +
		`/grant '*S-1-5-32-544:F' /grant '*S-1-5-18:F' | Out-Null"`
}

// winInstallFrom pins the image index on server eval media. Without
// it, Setup filters the edition list by the GVLK product key (volume
// channel), which matches no retail-eval image and leaves the picker
// empty ("No images are available"). Eval media order is stable:
// 1 Std Core, 2 Std Desktop, 3 DC Core, 4 DC Desktop Experience.
func winInstallFrom(osName string) string {
	if osName != "windows-server" {
		return ""
	}
	return `
          <InstallFrom>
            <MetaData wcm:action="add">
              <Key>/IMAGE/INDEX</Key>
              <Value>4</Value>
            </MetaData>
          </InstallFrom>`
}

// winProductKey picks the KMS client-setup key for the edition —
// these are Microsoft's documented GVLK keys (no activation, they
// only let setup proceed; the user activates their own licence).
func winProductKey(osName, release string) string {
	if osName == "windows-server" {
		switch release {
		case "2025", "2022":
			return "WX4NM-KYWYW-QJJR4-XV3QB-6VM33" // Server Datacenter
		case "2019":
			return "N69G4-B89J2-4G8F4-WWYCC-J464C"
		default:
			return "WC2BQ-8NRM3-FDDYY-2BFGV-KHKQY" // 2016 Standard
		}
	}
	if release == "10" {
		return "W269N-WFGWX-YVC9B-4J6C9-T83GX" // Win10 Pro KMS
	}
	return "W269N-WFGWX-YVC9B-4J6C9-T83GX" // Win11 Pro KMS
}
