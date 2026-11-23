package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"golang.org/x/crypto/ssh"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// runner_win_ros.go: Windows and RouterOS provisioning paths
// plus guest-dialect detection.

// provisionWindows is the Windows guest path: the unattend file
// already created the admin user + OpenSSH with PowerShell as the
// default shell, so provisioning means winget packages, services via
// Set-Service and raw commands in the profile's own syntax. No sudo,
// no cloud-init — the concepts don't exist there.
// psQ single-quotes a PowerShell string literal — PS escapes the
// quote by doubling it.
func psQ(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// winUserCmd builds the PowerShell fragment that converges one local
// account: create when absent (idempotent via Get-LocalUser), join
// declared groups, elevate to Administrators on sudo, and land the
// authorized_keys line where Windows sshd actually reads it —
// C:\ProgramData\ssh\administrators_authorized_keys for admins,
// ~\.ssh\authorized_keys for standard users, icacls-tight either way.
func winUserCmd(u ProvUser) string {
	name := psQ(u.Name)
	isAdmin := u.Sudo
	for _, g := range u.Groups {
		if strings.EqualFold(g, "Administrators") {
			isAdmin = true
		}
	}
	var b strings.Builder
	b.WriteString("if (-not (Get-LocalUser -Name " + name +
		" -ErrorAction SilentlyContinue)) { New-LocalUser -Name " + name +
		" -NoPassword -Description 'quickprovision' | Out-Null }; ")
	if isAdmin {
		b.WriteString("Add-LocalGroupMember -Group 'Administrators' -Member " + name +
			" -ErrorAction SilentlyContinue; ")
	}
	for _, g := range u.Groups {
		if strings.EqualFold(g, "Administrators") {
			continue
		}
		b.WriteString("Add-LocalGroupMember -Group " + psQ(g) + " -Member " + name +
			" -ErrorAction SilentlyContinue; ")
	}
	if u.Key != "" {
		kf := "Join-Path (Join-Path 'C:\\Users' " + name + ") '.ssh\\authorized_keys'"
		if isAdmin {
			kf = "'C:\\ProgramData\\ssh\\administrators_authorized_keys'"
		}
		b.WriteString("$k = " + kf + "; " +
			"New-Item -ItemType Directory -Force -Path (Split-Path $k) | Out-Null; " +
			"if (-not (Test-Path $k) -or -not (Select-String -Path $k -SimpleMatch " + psQ(u.Key) + " -Quiet)) { Add-Content -Path $k -Value " + psQ(u.Key) + " }; " +
			"if (-not (Test-Path $k)) { exit 1 }; " +
			"icacls $k /inheritance:r /grant 'SYSTEM:F' /grant 'Administrators:F' " +
			"/grant " + psQ(u.Name+":F") + " | Out-Null")
	}
	return b.String()
}

func (r *runCtx) provisionWindows(ctx context.Context, c *ssh.Client) error {
	if r.p.Identity.Hostname != "" {
		r.recordSkip(provisionSkip{Section: "identity", Item: r.p.Identity.Hostname,
			Dialect: "windows", Reason: "Rename-Computer needs a reboot — out of scope"})
	}
	if r.p.Locale.Timezone != "" {
		r.recordSkip(provisionSkip{Section: "locale", Item: r.p.Locale.Timezone,
			Dialect: "windows", Reason: "Set-TimeZone via tzutil out of scope"})
	}
	if len(r.p.Provision.Env) > 0 {
		r.e.progress("provision", "provision.env ignored on Windows (export prefix is POSIX syntax)")
		r.recordSkip(provisionSkip{Section: "env", Items: len(r.p.Provision.Env),
			Dialect: "windows", Reason: "provision.env is a POSIX export prefix — not applied"})
	}
	if err := r.provisionWinPackages(ctx, c); err != nil {
		return err
	}
	for _, svc := range r.p.Provision.Services {
		cmd := "powershell -NoProfile -Command \"Set-Service -Name '" + svc +
			"' -StartupType Automatic; Start-Service '" + svc + "'\""
		out, _, _ := sshExec(c, cmd+" | Out-Null")
		r.e.progress("provision", svc+": "+tailLines(out, 1))
	}
	if len(r.p.Provision.Sysctl) > 0 {
		r.e.progress("provision", "sysctl ignored on Windows (registry knobs out of scope)")
		r.recordSkip(provisionSkip{Section: "sysctl", Items: len(r.p.Provision.Sysctl),
			Dialect: "windows", Reason: "sysctl has no Windows equivalent — registry knobs out of scope"})
	}
	for i, u := range r.p.Provision.Users {
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Users)})
		// -Command '<script>' — single-quoted so the parent shell can't
		// interpolate the script's $vars; inner literals escape as ''.
		out, rc, err := sshExec(c,
			"powershell -NoProfile -Command '"+
				strings.ReplaceAll(winUserCmd(u), "'", "''")+"'")
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "rc": rc, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Users),
			"output": r.redact(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("user %s failed (rc=%d)", u.Name, rc)
		}
	}
	if err := r.provisionWinFiles(ctx, c); err != nil {
		return err
	}
	if err := r.provisionWinAutologin(ctx, c); err != nil {
		return err
	}
	if err := r.provisionWinCommands(ctx, c); err != nil {
		return err
	}
	return nil
}

// provisionWinPackages installs provision.packages via
// winget → dism → choco fallbacks.
func (r *runCtx) provisionWinPackages(ctx context.Context, c *ssh.Client) error {
	if pkgs := r.p.Provision.Packages; len(pkgs) > 0 {
		// winget ships with newer builds only; chocolatey covers the
		// images where App Installer is absent (Server Core, LTSC).
		installer := ""
		if _, rc, _ := sshExec(c, "where.exe winget"); rc == 0 {
			installer = "winget"
		} else if _, rc, _ := sshExec(c, "where.exe choco"); rc == 0 {
			installer = "choco"
		}
		if installer == "" {
			r.e.progress("provision", "no winget/choco present — skipping packages")
			r.recordSkip(provisionSkip{Section: "packages", Items: len(pkgs),
				Dialect: "windows", Reason: "no winget/choco present on guest"})
		} else {
			for i, pkg := range pkgs {
				r.e.emit("step.progress", map[string]any{
					"step": "provision", "current": i + 1,
					"total": len(pkgs), "message": "installing " + pkg})
				var cmd string
				if installer == "winget" {
					cmd = "winget install --id " + pkg +
						" -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity"
				} else {
					cmd = "choco install -y --no-progress " + pkg
				}
				out, rc, err := sshExec(c, cmd)
				if err != nil || rc != 0 {
					return fmt.Errorf("install %s (rc=%d): %s", pkg, rc, tailLines(out, 5))
				}
			}
		}
	}
	return nil
}

// provisionWinFiles writes provision.files entries with
// base64-safe UTF-8 payloads.
func (r *runCtx) provisionWinFiles(ctx context.Context, c *ssh.Client) error {
	for i, f := range r.p.Provision.Files {
		src := f.Source
		if !filepath.IsAbs(src) {
			src = filepath.Join(r.profileDir, src)
		}
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "index": i + 1,
			"total": len(r.p.Provision.Files), "status": "started"})
		b, err := os.ReadFile(src)
		if err != nil {
			r.e.emit("provision.file", map[string]any{
				"destination": f.Destination, "status": "failed",
				"error": "read source: " + err.Error()})
			return fmt.Errorf("provision file %s: %w", src, err)
		}
		r.warnSourceChanged(f.Destination, b)
		if err := sshWriteWin(c, f.Destination, b); err != nil {
			r.e.emit("provision.file", map[string]any{
				"destination": f.Destination, "status": "failed",
				"error": err.Error()})
			return fmt.Errorf("write %s: %w", f.Destination, err)
		}
		if f.Mode != "" || f.Owner != "" {
			r.e.progress("provision", f.Destination+": mode/owner ignored on Windows (NTFS ACLs)")
			r.recordSkip(provisionSkip{Section: "files", Item: f.Destination,
				Detail: "mode/owner", Dialect: "windows",
				Reason: "POSIX mode/owner not portable to NTFS ACLs"})
		}
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "status": "completed",
			"bytes": len(b), "sha256": fmt.Sprintf("%x", sha256.Sum256(b))})
	}
	return nil
}

// provisionWinAutologin converges the Windows autologon
// path (registry autologon + logon count).
func (r *runCtx) provisionWinAutologin(ctx context.Context, c *ssh.Client) error {
	if r.p.Identity.Autologin {
		// The unattend already seeds AutoLogon on fresh installs — this
		// keeps attach/reconfigure runs and hand-built images in parity.
		// The identity user is ensured, not assumed: an attach profile
		// can name an account the image never had, and autologon to a
		// missing user is a failed-logon loop. New-LocalUser with the
		// profile password (-NoPassword otherwise) + Administrators
		// mirrors the install-time identity.
		usr := r.p.Identity.Username
		pw := r.p.Identity.Password
		var mk strings.Builder
		mk.WriteString(`powershell -NoProfile -Command "if (-not (Get-LocalUser -Name ` + psQuote(usr) +
			` -ErrorAction SilentlyContinue)) { `)
		if pw != "" {
			// psq escaping — the password is an arbitrary literal:
			// an apostrophe in it would break the '...' quoting.
			mk.WriteString(`New-LocalUser -Name ` + psQuote(usr) + ` -Password (ConvertTo-SecureString ` +
				psQuote(pw) + ` -AsPlainText -Force) -FullName ` + psQuote(usr))
		} else {
			mk.WriteString(`New-LocalUser -Name ` + psQuote(usr) + ` -NoPassword`)
		}
		mk.WriteString(` | Out-Null; Add-LocalGroupMember -Group 'Administrators' -Member ` + psQuote(usr) + `; ` +
			`Write-Output 'created' } else { Write-Output 'exists' }"`)
		if out, _, _ := sshExec(c, mk.String()+" 2>NUL"); strings.Contains(out, "created") {
			r.e.progress("provision", "identity user "+usr+" created (autologin)")
		}
		// DefaultPassword only when the profile carries one: a blank
		// value would lock the account into a failed-logon loop.
		// Set-ItemProperty over reg add /d — a " or ' in the
		// password or user can't be quoted safely in reg syntax.
		wl := `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon`
		set := "Set-ItemProperty -Path " + psQuote(wl)
		cmds := []string{
			set + " -Name AutoAdminLogon -Value '1'",
			set + " -Name DefaultUserName -Value " + psQuote(r.p.Identity.Username),
		}
		if pw := r.p.Identity.Password; pw != "" {
			cmds = append(cmds,
				set+" -Name DefaultPassword -Value "+psQuote(pw))
		}
		for i := range cmds {
			cmds[i] = `powershell -NoProfile -Command "` + cmds[i] + `"`
		}
		ok := true
		for _, cmd := range cmds {
			if _, rc, _ := sshExec(c, cmd+" >NUL 2>&1"); rc != 0 {
				ok = false
			}
		}
		r.e.emit("provision.desktop", map[string]any{
			"autologin": true, "user": r.p.Identity.Username,
			"dm": "winlogon", "rc": map[bool]int{true: 0, false: 1}[ok]})
		if ok {
			r.e.progress("provision", "autologin configured for "+r.p.Identity.Username+" (winlogon)")
		} else {
			r.e.progress("provision", "autologin not applied (winlogon writes failed)")
		}
		// Server Core has no desktop shell — autologon lands on a
		// console, which is worth saying rather than implying glass.
		if out, _, _ := sshExec(c, `powershell -NoProfile -Command "`+
			`(Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion'`+
			` -Name InstallationType -ErrorAction SilentlyContinue).InstallationType" 2>NUL`); strings.Contains(out, "Core") {
			r.e.progress("provision",
				"Server Core has no desktop shell — autologon reaches a console, not a desktop")
		}
	}
	return nil
}

// provisionWinCommands runs provision.commands entries
// via the SSH/winRM channel.
func (r *runCtx) provisionWinCommands(ctx context.Context, c *ssh.Client) error {
	for i, cmd := range r.p.Provision.Commands {
		if !r.provCmdApplicable(cmd, i) {
			continue
		}
		if cmd.As != "" && cmd.As != "root" {
			r.e.progress("provision", cmd.Name+": 'as' ignored on Windows (session is already the install user)")
			r.recordSkip(provisionSkip{Section: "commands", Item: cmd.Name,
				Detail: "as", Dialect: "windows",
				Reason: "no runas — session is already the install user"})
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "as": cmd.As, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Commands)})
		t0 := time.Now()
		out, rc, err := sshExec(c, cmd.Run)
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "rc": rc, "as": cmd.As, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Commands),
			"durationMs": time.Since(t0).Milliseconds(),
			"output":     r.redact(tailLines(out, 10)),
			"truncated":  len(out) > len(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("command %s failed (rc=%d)", cmd.Name, rc)
		}
	}
	return nil
}

func rosQ(s string) string {
	// Inside RouterOS "..." strings, [cmd] evaluates, $var/$()
	// substitutes, and \ escapes — quoting only '"' leaves all
	// three expansion doors plus a trailing-backslash quote
	// break. Escaping must precede every metachar insertion.
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range s {
		switch c {
		case '\\', '"', '$', '[', ']', '(', ')':
			b.WriteByte('\\')
		case '\n':
			b.WriteString(`\n`)
			continue
		case '\r':
			b.WriteString(`\r`)
			continue
		}
		b.WriteRune(c)
	}
	b.WriteByte('"')
	return b.String()
}

// provisionRouterOS is the MikroTik CHR path — the guest shell is
// RouterOS CLI, not POSIX and not PowerShell: packages/sysctl/report
// themselves skipped (features are toggles, not installable units),
// identity lands via /system identity + /system clock, users via
// /user + /user ssh-keys import, services via /ip service, files via
// a throwaway HTTP server + /tool fetch pull (RouterOS can't mkdir —
// destinations land by basename in flash), and commands run as raw
// RouterOS syntax with env/as reported ignored.
func (r *runCtx) provisionRouterOS(ctx context.Context, c *ssh.Client) error {
	if r.p.Identity.Autologin {
		r.e.progress("provision",
			"identity.autologin declared but RouterOS has no desktop — console/Winbox only")
		r.recordSkip(provisionSkip{Section: "identity", Item: "autologin",
			Dialect: "routeros", Reason: "RouterOS guests are headless appliances — no display manager"})
	}
	if len(r.p.Provision.Packages) > 0 {
		r.e.progress("provision", "RouterOS bundles features — no package manager, skipping packages")
		r.recordSkip(provisionSkip{Section: "packages", Items: len(r.p.Provision.Packages),
			Dialect: "routeros", Reason: "RouterOS bundles features — no package manager"})
	}
	if len(r.p.Provision.Sysctl) > 0 {
		r.e.progress("provision", "sysctl ignored on RouterOS (/ip settings knobs out of scope)")
		r.recordSkip(provisionSkip{Section: "sysctl", Items: len(r.p.Provision.Sysctl),
			Dialect: "routeros", Reason: "sysctl not portable — /ip settings knobs out of scope"})
	}
	if len(r.p.Provision.Env) > 0 {
		r.e.progress("provision", "provision.env ignored on RouterOS (export prefix is POSIX syntax)")
		r.recordSkip(provisionSkip{Section: "env", Items: len(r.p.Provision.Env),
			Dialect: "routeros", Reason: "provision.env is a POSIX export prefix — not applied"})
	}
	if h := r.p.Identity.Hostname; h != "" {
		out, rc, _ := sshExec(c, "/system identity set name="+rosQ(h))
		if rc == 0 {
			r.e.progress("provision", "hostname: "+h)
		} else {
			r.e.progress("provision", "hostname "+h+" not applied: "+tailLines(out, 1))
		}
	}
	if tz := r.p.Locale.Timezone; tz != "" {
		out, rc, _ := sshExec(c, "/system clock set time-zone-name="+rosQ(tz))
		if rc == 0 {
			r.e.progress("provision", "timezone: "+tz)
		} else {
			r.e.progress("provision", "timezone "+tz+" not applied: "+tailLines(out, 1))
		}
	}
	// Pin DNS to the host's real upstream and opt the DHCP client
	// out of use-peer-dns so a renew cannot relearn the slirp stub
	// (10.0.2.3 → unreachable loopback on systemd-resolved hosts).
	if up := hostUpstreamDNS(); up != "" {
		if out, rc, _ := sshExec(c, "/ip/dhcp-client/set [find] use-peer-dns=no"); rc != 0 {
			r.e.progress("provision", "dns: use-peer-dns=no failed: "+tailLines(out, 1))
		}
		if out, rc, _ := sshExec(c, "/ip/dns/set servers="+rosQ(up)+" allow-remote-requests=no"); rc == 0 {
			r.e.progress("provision", "dns upstream: "+up)
		} else {
			r.e.progress("provision", "dns upstream "+up+" not applied: "+tailLines(out, 1))
		}
	}
	// CHR ships the SNTP client disabled — enable it against a real
	// pool so clock-sync measures an actual sync source.
	if out, rc, _ := sshExec(c, "/system/ntp/client/set enabled=yes servers="+rosQ("pool.ntp.org")); rc == 0 {
		r.e.progress("provision", "ntp client enabled (pool.ntp.org)")
	} else {
		r.e.progress("provision", "ntp enable failed: "+tailLines(out, 1))
	}
	if err := r.provisionRosUsers(ctx, c); err != nil {
		return err
	}
	for _, svc := range r.p.Provision.Services {
		out, _, _ := sshExec(c,
			"/ip service set [find name="+rosQ(svc)+"] disabled=no")
		r.e.progress("provision", svc+" (ros): "+tailLines(out, 1))
	}
	// Files: a throwaway HTTP server hands each payload to the
	// guest's /tool fetch — slirp reaches the host at 10.0.2.2.
	if files := r.p.Provision.Files; len(files) > 0 {
		if err := r.rosPushFiles(c); err != nil {
			return err
		}
	}
	if err := r.provisionRosCommands(ctx, c); err != nil {
		return err
	}
	return nil
}

// provisionRosUsers materialises provision.users via
// /user add — SSH keys imported separately (rosImportKey).
func (r *runCtx) provisionRosUsers(ctx context.Context, c *ssh.Client) error {
	for i, u := range r.p.Provision.Users {
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Users)})
		// RouterOS groups: full/write/read — sudo or an admin-ish
		// group names full, declared groups map to write, bare to read.
		grp := "read"
		if u.Sudo {
			grp = "full"
		} else if len(u.Groups) > 0 {
			grp = "write"
		}
		for _, g := range u.Groups {
			if strings.EqualFold(g, "full") || strings.EqualFold(g, "administrators") ||
				strings.EqualFold(g, "wheel") {
				grp = "full"
			}
		}
		// /user add is upsert-safe via find — remove+add when present
		// keeps the run idempotent.
		cmd := ":if ( [/user print count-only where name=" + rosQ(u.Name) + "] = 0 ) do={ " +
			"/user add name=" + rosQ(u.Name) + " group=" + grp + " password=\"\" comment=\"quickprovision\" " +
			"} else={ /user set [find name=" + rosQ(u.Name) + "] group=" + grp + " }"
		out, rc, err := sshExec(c, cmd)
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		// Key upload: RouterOS imports ssh keys from a file on its own
		// filesystem — push the .pub through stdin? No shell exists;
		// write via the same fetch path used for provision.files.
		if st == "completed" && u.Key != "" {
			if kerr := r.rosImportKey(c, u); kerr != nil {
				out += " key:" + kerr.Error()
				st = "failed"
			}
		}
		r.e.emit("provision.user", map[string]any{
			"name": u.Name, "rc": rc, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Users),
			"output": r.redact(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("user %s failed (rc=%d)", u.Name, rc)
		}
	}
	return nil
}

// provisionRosCommands runs provision.commands through
// the RouterOS exec channel.
func (r *runCtx) provisionRosCommands(ctx context.Context, c *ssh.Client) error {
	for i, cmd := range r.p.Provision.Commands {
		if !r.provCmdApplicable(cmd, i) {
			continue
		}
		if cmd.As != "" {
			r.e.progress("provision", cmd.Name+": 'as' ignored on RouterOS (session policy is group-based)")
			r.recordSkip(provisionSkip{Section: "commands", Item: cmd.Name,
				Detail: "as", Dialect: "routeros",
				Reason: "session policy is group-based — no per-command account"})
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "as": cmd.As, "status": "started",
			"index": i + 1, "total": len(r.p.Provision.Commands)})
		t0 := time.Now()
		out, rc, err := sshExec(c, cmd.Run)
		st := "completed"
		if err != nil || rc != 0 {
			st = "failed"
		}
		r.e.emit("provision.command", map[string]any{
			"name": cmd.Name, "rc": rc, "as": cmd.As, "status": st,
			"index": i + 1, "total": len(r.p.Provision.Commands),
			"durationMs": time.Since(t0).Milliseconds(),
			"output":     r.redact(tailLines(out, 10)),
			"truncated":  len(out) > len(tailLines(out, 10))})
		if st == "failed" {
			return fmt.Errorf("command %s failed (rc=%d)", cmd.Name, rc)
		}
	}
	return nil
}

// rosFetch spins a one-shot HTTP server over the given payloads and
// runs /tool fetch on the guest — RouterOS has no scp/sftp/tee path;
// pulling over slirp's 10.0.2.2 is the only channel that exists.
func (r *runCtx) rosFetch(c *ssh.Client, payloads map[string][]byte, dst func(string) string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/f/", func(w http.ResponseWriter, req *http.Request) {
		b, ok := payloads[path.Base(req.URL.Path)]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(b)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	for name := range payloads {
		out, rc, _ := sshExec(c,
			fmt.Sprintf("/tool fetch url=\"http://10.0.2.2:%d/f/%s\" dst-path=%s mode=http",
				port, name, rosQ(dst(name))))
		if rc != 0 {
			return fmt.Errorf("fetch %s: %s", name, tailLines(out, 3))
		}
	}
	return nil
}

// rosImportKey uploads one user's authorized-key line as a .pub and
// imports it into /user ssh-keys — RouterOS's only key path.
func (r *runCtx) rosImportKey(c *ssh.Client, u ProvUser) error {
	name := "qp-" + u.Name + ".pub"
	err := r.rosFetch(c, map[string][]byte{name: []byte(u.Key + "\n")},
		func(string) string { return name })
	if err != nil {
		return err
	}
	out, rc, _ := sshExec(c,
		"/user ssh-keys import public-key-file="+rosQ(name)+
			" user="+rosQ(u.Name)+"; /file remove "+rosQ(name))
	if rc != 0 {
		return fmt.Errorf("ssh-keys import: %s", tailLines(out, 3))
	}
	return nil
}

// rosPushFiles transfers every provision.files payload through
// rosFetch — RouterOS cannot create directories from the CLI, so a
// destination with a path lands under its basename in flash and the
// run says so.
func (r *runCtx) rosPushFiles(c *ssh.Client) error {
	payloads := map[string][]byte{}
	bases := map[string]string{}
	for i, f := range r.p.Provision.Files {
		src := f.Source
		if !filepath.IsAbs(src) {
			src = filepath.Join(r.profileDir, src)
		}
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "index": i + 1,
			"total": len(r.p.Provision.Files), "status": "started"})
		b, err := os.ReadFile(src)
		if err != nil {
			r.e.emit("provision.file", map[string]any{
				"destination": f.Destination, "status": "failed",
				"error": "read source: " + err.Error()})
			return fmt.Errorf("provision file %s: %w", src, err)
		}
		r.warnSourceChanged(f.Destination, b)
		base := filepath.Base(f.Destination)
		payloads["qp-f"+strconv.Itoa(i)] = b
		bases["qp-f"+strconv.Itoa(i)] = base
		if base != f.Destination {
			r.e.progress("provision", f.Destination+
				": RouterOS has no mkdir — landing as "+base)
		}
	}
	if err := r.rosFetch(c, payloads, func(k string) string { return bases[k] }); err != nil {
		r.e.emit("provision.file", map[string]any{
			"status": "failed", "error": err.Error()})
		return err
	}
	for i, f := range r.p.Provision.Files {
		r.e.emit("provision.file", map[string]any{
			"destination": f.Destination, "index": i + 1,
			"total": len(r.p.Provision.Files), "status": "completed",
			"bytes":  len(payloads["qp-f"+strconv.Itoa(i)]),
			"sha256": fmt.Sprintf("%x", sha256.Sum256(payloads["qp-f"+strconv.Itoa(i)]))})
	}
	return nil
}

// windowsBanner/routerOSBanner classify the SSH server version
// string — pure so the matrix (OpenSSH_for_Windows, ROSSSH,
// vanilla OpenSSH) is unit-testable without a live client.
func windowsBanner(v string) bool {
	return strings.Contains(v, "OpenSSH_for_Windows")
}

func routerOSBanner(v string) bool {
	return strings.Contains(v, "ROSSSH")
}

// guestIsWindows detects Windows guests — the SSH banner says it
// outright (OpenSSH_for_Windows) on modern installs; the uname probe
// stays as fallback for banners that don't carry the marker.
func guestIsWindows(c *ssh.Client) bool {
	if windowsBanner(string(c.ServerVersion())) {
		return true
	}
	if guestIsRouterOS(c) {
		return false
	}
	_, rc, _ := sshExec(c, "uname -s")
	if rc == 0 {
		return false
	}
	// uname failed — could still be a RouterOS firmware with an
	// unexpected banner; its own CLI answers where POSIX can't.
	if _, rc2, _ := sshExec(c, "/system resource print"); rc2 == 0 {
		return false
	}
	return true
}

// guestIsRouterOS detects MikroTik CHR/router guests — their SSH
// daemon banners ROSSSH and uname doesn't exist there (a bare probe
// would misclassify them as Windows and route winget commands into
// the RouterOS CLI).
func guestIsRouterOS(c *ssh.Client) bool {
	return routerOSBanner(string(c.ServerVersion()))
}

// guestDialect resolves the guest's command dialect once per run —
// provision routes on it, verify compiles checks in it. "" means
// unprobed; the answer is cached because every verify check would
// otherwise re-run the uname probe.
func (r *runCtx) guestDialect(c *ssh.Client) string {
	r.detectMu.Lock()
	defer r.detectMu.Unlock()
	if r.dialect == "" {
		switch {
		case guestIsRouterOS(c):
			r.dialect = "routeros"
		case guestIsWindows(c):
			r.dialect = "windows"
		default:
			r.dialect = "posix"
		}
	}
	return r.dialect
}
