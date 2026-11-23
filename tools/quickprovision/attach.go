// attach.go: provision+verify against an EXISTING VM — the
// `quickprovision run --attach` mode. No install, no image
// acquisition, no seal: the run locates the VM's conf, guarantees an
// SSH port forward exists (conf edit before launch, or a live
// `hostfwd_add` over the monitor socket when the guest is already
// running), then drives the normal provision/verify stages with the
// profile's own credentials (identity.ssh_key_file /
// identity.password_env) instead of the ephemeral run key.
//
// The mode exists for the guests no unattended provider covers —
// visual-installed distros and pre-imaged appliances alike become
// provisionable once they booted into something SSH-reachable.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// attachProvider is the minimal provider for attach runs — the VM
// already exists, so there is nothing to prepare and nothing to
// revert. Its real work is the "attach" step (see attachVM), which
// the scheduler reaches before wait-ssh.
type attachProvider struct {
	// confPath pins the VM the --attach flag resolved — runSteps
	// trusts it over findVMConf's newest-conf guess.
	confPath string
}

func (a *attachProvider) id() string                 { return "attach" }
func (a *attachProvider) needsSecondBoot() bool      { return false }
func (a *attachProvider) interactive() bool          { return false }
func (a *attachProvider) completion() completion     { return completion{kind: completePoweroff} }
func (a *attachProvider) postInstallFiles() []string { return nil }
func (a *attachProvider) dropConfKeys() []string     { return nil }
func (a *attachProvider) sshUser(p *Profile) string  { return p.Identity.Username }
func (a *attachProvider) prepare(r *runCtx) error    { return nil }

// resolveAttachTarget maps the --attach argument to the VM's conf:
// a .conf path, a VM directory, or a bare VM name resolved under the
// run's --dir. Bare names follow the quickget layout
// <dir>/<name>/<name>.conf with the flat <dir>/<name>.conf fallback.
func resolveAttachTarget(arg, workdir string) (confPath string, err error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", fmt.Errorf("--attach needs a VM name, directory or .conf path")
	}
	candidates := []string{arg}
	if !filepath.IsAbs(arg) {
		candidates = append([]string{filepath.Join(workdir, arg)}, candidates...)
	}
	for _, cand := range candidates {
		info, statErr := os.Stat(cand)
		if statErr != nil {
			continue
		}
		if info.IsDir() {
			if cp, _, _, ferr := findVMConf(cand); ferr == nil {
				return cp, nil
			}
			// Nested layout: <dir>/<name>.conf inside the dir itself
			// already covered by findVMConf's *.conf glob; a bare-name
			// arg under workdir lands here on the second pass.
			if cp, _, _, ferr := findVMConf(filepath.Dir(cand)); ferr == nil {
				return cp, nil
			}
			return "", fmt.Errorf("no .conf under %s", cand)
		}
		if strings.HasSuffix(cand, ".conf") {
			return cand, nil
		}
		return "", fmt.Errorf("--attach target %s is not a .conf or VM directory", cand)
	}
	// Bare name: <workdir>/<name>/<name>.conf then <workdir>/<name>.conf.
	name := filepath.Base(arg)
	for _, cp := range []string{
		filepath.Join(workdir, name, name+".conf"),
		filepath.Join(workdir, name+".conf"),
	} {
		if _, statErr := os.Stat(cp); statErr == nil {
			return cp, nil
		}
	}
	return "", fmt.Errorf("no .conf for %q under %s (tried dir, name.conf, name/name.conf)", arg, workdir)
}

// confSSHForward returns the host port already mapped to guest :22 in
// the conf's port_forwards (entries are space-separated "host:guest"
// pairs inside the quoted value), or 0 when SSH is not forwarded.
func confSSHForward(confPath string) int {
	for _, f := range strings.Fields(confGet(confPath, "port_forwards")) {
		parts := strings.Split(f, ":")
		if len(parts) == 2 && parts[1] == "22" {
			var port int
			if _, err := fmt.Sscanf(parts[0], "%d", &port); err == nil {
				return port
			}
		}
	}
	return 0
}

// vmAlive reports whether the VM's recorded qemu pid is still running.
func vmAlive(vmDir, vmName string) bool {
	pid := readPidFile(vmDir, vmName)
	return pid > 0 && qelib.Alive(pid)
}

// attachVM is the "attach" step: bind the run to the existing VM's
// conf, prove SSH reachability — reusing the conf's existing :22
// forward when present, injecting one and launching the guest when
// stopped, or adding a live hostfwd over the monitor socket when it
// is already running — then load the profile's own SSH credentials so
// wait-ssh/provision/verify run unchanged.
func (r *runCtx) attachVM(ctx context.Context) error {
	if r.confPath == "" {
		return fmt.Errorf("attach target missing — pass --attach <vm|dir|conf>")
	}
	// Attach skips the "resolve" step, so open the ops journal here —
	// without it the run is invisible to `quickprovision status`/`cancel`
	// and a dead worker leaves a stale "running" state.json forever.
	if r.vmDir != "" && r.opID == "" {
		if id, err := opNew(r.vmDir, r.vmName); err == nil {
			r.opID = id
		}
	}
	r.emitIdentity()
	// Credentials first: identity.ssh_key_file and/or
	// identity.password_env must resolve before anything boots —
	// there is no run key on an already-installed guest.
	auth, err := reconfigureAuth(r.p, r.profileDir)
	if err != nil {
		return err
	}
	if len(auth) == 0 {
		return fmt.Errorf("attach needs guest credentials: set identity.ssh_key_file or identity.password_env in the profile")
	}
	r.auth = auth
	r.e.progress("attach", fmt.Sprintf("target: %s (%s)", r.vmName, r.confPath))

	// The conf's guest_os is the honest OS source for a VM the
	// profile didn't install: derive system.os when the TOML leaves
	// it out, or cross-check a declared one as an expectation — a
	// family mismatch means the author is likely attaching to the
	// wrong VM, so warn loudly instead of silently gating platforms.
	confOS := strings.ToLower(strings.TrimSpace(confGet(r.confPath, "guest_os")))
	if confOS == "" {
		confOS = "linux"
	}
	if r.p.System.OS == "" {
		r.p.System.OS = confOS
		r.e.progress("attach", "system.os derived from conf: "+confOS)
	} else if guestPlatform(r.p.System.OS) != guestPlatform(confOS) {
		r.e.emit("warning", map[string]any{
			"code": "OS_MISMATCH",
			"message": fmt.Sprintf("profile declares system.os=%q (family %s) but conf "+
				"has guest_os=%q (family %s) — platform gating follows the profile",
				r.p.System.OS, guestPlatform(r.p.System.OS), confOS, guestPlatform(confOS)),
		})
	}
	if r.p.Profile.Name == "" || r.p.Profile.Name == "-" {
		r.p.Profile.Name = r.vmName
	}

	if port := confSSHForward(r.confPath); port > 0 {
		r.sshPort = port
		r.e.progress("attach", fmt.Sprintf("reusing conf forward :%d → guest :22", port))
	} else if r.sshPort <= 0 {
		if r.sshPort, err = freePort(); err != nil {
			return fmt.Errorf("no free host port: %w", err)
		}
	}

	if vmAlive(r.vmDir, r.vmName) {
		if confSSHForward(r.confPath) == 0 {
			// A running qemu can't be re-confed — ask its monitor for
			// a live hostfwd on the user-mode netdev.
			cmd := fmt.Sprintf("hostfwd_add tcp::%d-:22", r.sshPort)
			out, qerr := toolOut(ctx, "quickemu-qmp", "execute",
				"--socket", qelib.SockPath(r.vmDir, r.vmName, qelib.SockMonitor),
				"--command", qmpMonitorCmd(cmd))
			if qerr != nil {
				return fmt.Errorf("VM is running without an SSH forward and hostfwd_add failed (%v: %s) — "+
					"stop the VM and re-run, or add port_forwards to its conf", qerr, tailLines(out, 3))
			}
			r.e.progress("attach", fmt.Sprintf("live hostfwd :%d → guest :22 via monitor", r.sshPort))
		}
		r.e.progress("attach", "VM already running — skipping launch")
		return nil
	}

	if confSSHForward(r.confPath) == 0 {
		fwds := strings.Fields(confGet(r.confPath, "port_forwards"))
		fwds = append(fwds, fmt.Sprintf("%d:22", r.sshPort))
		if err := confSet(r.confPath, map[string]string{
			"port_forwards": strings.Join(fwds, " "),
		}); err != nil {
			return fmt.Errorf("add SSH forward to conf: %w", err)
		}
		r.e.progress("attach", fmt.Sprintf("conf forward :%d → guest :22 written", r.sshPort))
	}
	r.e.progress("attach", "VM stopped — launching")
	return r.launch(ctx)
}

// qmpMonitorCmd renders the human-monitor-command envelope for a raw
// HMP line such as "hostfwd_add tcp::2222-:22" — the HMP text goes
// through json.Marshal so embedded quotes stay valid JSON.
func qmpMonitorCmd(hmp string) string {
	arg, _ := json.Marshal(hmp)
	return `{"execute":"human-monitor-command","arguments":{"command-line":` +
		string(arg) + `}}`
}

// runAttach is cmdRun's --attach path: same journal/event machinery
// as run(), but pinned to the attach provider and never touching
// install steps. The conf is resolved up front so the run's artifacts
// land inside the real vmDir like any other run.
func runAttach(p *Profile, profileDir, workdir, attachArg string, keepVM bool) int {
	confPath, err := resolveAttachTarget(attachArg, workdir)
	if err != nil {
		emitErr("BAD_ATTACH", err.Error())
		return 1
	}
	return runSteps(p, profileDir, workdir, keepVM, false, nil,
		&attachProvider{confPath: confPath})
}
