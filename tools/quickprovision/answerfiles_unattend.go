package main

import (
	"strings"
)

func xmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;", "<", "&lt;", ">", "&gt;",
		`"`, "&quot;", `'`, "&apos;")
	return r.Replace(s)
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
		switch release {
		case "2025":
			return "w2k25"
		case "2022":
			return "w2k22"
		case "2019":
			return "w2k19"
		default:
			return "w2k16"
		}
	}
	if release == "10" {
		return "w10"
	}
	return "w11"
}

// renderAutounattend adapts quickget-vm's proven template: profile
// identity/locale substituted, virtio DriverPaths kept (the installer
// disk is virtio — without these the setup sees no target disk), and
// FirstLogonCommands extended to bring up OpenSSH before powering
// off — the qemu exit is the run's install-complete signal.
func renderAutounattend(p *Profile, pubkey string) string {
	culture, langID := winCulture(p.Locale.Lang)
	drv := winDriverDir(p.System.OS, p.System.Release)
	user := xmlEscape(p.Identity.Username)
	pass := xmlEscape(winPassword(p))
	host := xmlEscape(p.Identity.Hostname)
	pubkey = strings.TrimSpace(pubkey)

	qxldod := ""
	if drv == "w10" {
		qxldod = `        <PathAndCredentials wcm:action="add" wcm:keyValue="6">
          <Path>E:\qxldod\w10\amd64</Path>
        </PathAndCredentials>
`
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
      <ComputerName>` + host + `</ComputerName>
      <ProductKey>` + winProductKey(p.System.OS, p.System.Release) + `</ProductKey>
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
      <DiskConfiguration>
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
      </DiskConfiguration>
      <DynamicUpdate>
        <Enable>true</Enable>
        <WillShowUI>Never</WillShowUI>
      </DynamicUpdate>
      <ImageInstall>
        <OSImage>` + winInstallFrom(p.System.OS) + `
          <InstallTo>
            <DiskID>0</DiskID>
            <PartitionID>4</PartitionID>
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
` + winUserDataKey(p.System.OS, p.System.Release) + `
      </UserData>
    </component>
    <component name="Microsoft-Windows-PnpCustomizationsWinPE" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" processorArchitecture="amd64" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <DriverPaths>
        <PathAndCredentials wcm:action="add" wcm:keyValue="1">
          <Path>E:\qemufwcfg\` + drv + `\amd64</Path>
        </PathAndCredentials>
        <PathAndCredentials wcm:action="add" wcm:keyValue="2">
          <Path>E:\vioinput\` + drv + `\amd64</Path>
        </PathAndCredentials>
        <PathAndCredentials wcm:action="add" wcm:keyValue="3">
          <Path>E:\vioscsi\` + drv + `\amd64</Path>
        </PathAndCredentials>
        <PathAndCredentials wcm:action="add" wcm:keyValue="4">
          <Path>E:\viostor\` + drv + `\amd64</Path>
        </PathAndCredentials>
        <PathAndCredentials wcm:action="add" wcm:keyValue="5">
          <Path>E:\vioserial\` + drv + `\amd64</Path>
        </PathAndCredentials>
` + qxldod + `        <PathAndCredentials wcm:action="add" wcm:keyValue="7">
          <Path>E:\viorng\` + drv + `\amd64</Path>
        </PathAndCredentials>
        <PathAndCredentials wcm:action="add" wcm:keyValue="8">
          <Path>E:\NetKVM\` + drv + `\amd64</Path>
        </PathAndCredentials>
        <PathAndCredentials wcm:action="add" wcm:keyValue="9">
          <Path>E:\viofs\` + drv + `\amd64</Path>
        </PathAndCredentials>
        <PathAndCredentials wcm:action="add" wcm:keyValue="10">
          <Path>E:\Balloon\` + drv + `\amd64</Path>
        </PathAndCredentials>
      </DriverPaths>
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
      </OOBE>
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
          <CommandLine>msiexec /i E:\guest-agent\qemu-ga-x86_64.msi /quiet /passive /qn</CommandLine>
          <Description>Install Virtio Guest Agent</Description>
          <Order>1</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>powershell -NoProfile -ExecutionPolicy Bypass -Command "Add-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0"</CommandLine>
          <Description>Install OpenSSH Server</Description>
          <Order>2</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>powershell -NoProfile -Command "New-NetFirewallRule -Name sshd -DisplayName 'OpenSSH Server (sshd)' -Enabled True -Direction Inbound -Protocol TCP -Action Allow -LocalPort 22 | Out-Null"</CommandLine>
          <Description>Allow SSH through the firewall</Description>
          <Order>3</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>powershell -NoProfile -Command "Set-Service sshd -StartupType Automatic; Start-Service sshd"</CommandLine>
          <Description>Enable and start sshd</Description>
          <Order>4</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>reg add "HKLM\SOFTWARE\OpenSSH" /v DefaultShell /t REG_SZ /d "C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe" /f</CommandLine>
          <Description>PowerShell as the SSH default shell</Description>
          <Order>5</Order>
        </SynchronousCommand>
        <SynchronousCommand wcm:action="add">
          <CommandLine>powershell -NoProfile -Command "$p='C:\ProgramData\ssh\administrators_authorized_keys'; Set-Content -Path $p -Value '` + pubkey + `' -Encoding ascii; icacls $p /inheritance:r /grant 'Administrators:F' /grant 'SYSTEM:F' | Out-Null"</CommandLine>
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
func winUserDataKey(osName, release string) string {
	if osName == "windows-server" {
		return ""
	}
	return `
        <ProductKey>
          <Key>` + winProductKey(osName, release) + `</Key>
          <WillShowUI>Never</WillShowUI>
        </ProductKey>`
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
