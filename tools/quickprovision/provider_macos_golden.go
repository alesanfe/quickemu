package main

// provider_macos_golden.go: macos-golden installs nothing — it boots a
// pre-imaged, SSH-ready macOS qcow2 (cocoonstack/cocoon-macos golden
// images: Sequoia 15 / Tahoe 26) that already carries OpenCore, OVMF,
// Remote Login and an admin bootstrap account. The whole install is
// therefore a single launch straight into the final system
// (needsSecondBoot=false, interactive=false), exactly like nocloud-image
// and coreos-ignition.
//
// The one thing a stock golden image cannot do is authorize THIS run's
// ephemeral key — it ships a fixed cocoon/cocoon password login instead.
// macosGolden therefore implements sshBootstrapper: after launch it
// password-authenticates as cocoon, runs a guest script that creates the
// requested profile user with the run key + hostname + sudoers, and only
// then does the normal key-auth wait-ssh/provision/verify/seal pipeline
// take over. No cloud-init, no recoveryOS, no GUI — fully headless.

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/ssh"
)

// macosGoldenCPU is the exact -cpu recipe cocoon-macos validates its
// golden images under (qemu/launch.go macOSCPU). Every token is
// load-bearing: -hle,-rtm drop TSX (macOS spins on it under nested KVM),
// +invtsc/vmware-cpuid-freq feed the TSC via CPUID so macOS skips
// self-calibration, vendor=GenuineIntel is mandatory, and the +perf
// flags are affirmed with check= so a base-model bump can't drop them.
const macosGoldenCPU = "Skylake-Client,-hle,-rtm,kvm=on," +
	"vendor=GenuineIntel,+invtsc,vmware-cpuid-freq=on," +
	"+ssse3,+sse4.2,+popcnt,+avx,+aes,+xsave,+xsaveopt," +
	"+pcid,+invpcid,+tsc-deadline,+rdtscp,+xsavec,check"

// goldenBootstrapUser/Pass are the fixed credentials every published
// cocoon-macos :NN golden image carries (provision-macos.sh creates the
// admin account and enables Remote Login). They exist only to bridge the
// first login — the run key replaces them for the steady state.
const (
	goldenBootstrapUser = "cocoon"
	goldenBootstrapPass = "cocoon"
)

type macosGolden struct{}

func (m *macosGolden) id() string                 { return "macos-golden" }
func (m *macosGolden) needsSecondBoot() bool      { return false }
func (m *macosGolden) interactive() bool          { return false }
func (m *macosGolden) completion() completion     { return completion{kind: completePoweroff} }
func (m *macosGolden) postInstallFiles() []string { return nil }
func (m *macosGolden) dropConfKeys() []string {
	return []string{"seed", "iso", "kernel", "initrd", "boot_args",
		"fixed_iso", "keep_media"}
}

// sshUser is the profile account the bootstrap creates — wait-ssh and
// provision log in as it with the run key.
func (m *macosGolden) sshUser(p *Profile) string { return p.Identity.Username }

// prepare rewrites the quickget-produced conf for a headless golden
// boot: the profile's RAM/CPU/port-forward, the VNC+monitor+serial
// observability surface, and the Skylake-Client CPU recipe the image
// was built under. There is no seed ISO — the bootstrap runs over SSH.
func (m *macosGolden) prepare(r *runCtx) error {
	edits := commonConfEdits(r)
	// The golden image is already installed and bootstraps over SSH —
	// no seed.iso, no installer media, no kernel/initrd/boot_args. An
	// empty value actively drops the key (confSet removes overridden
	// keys with ""), covering stray keys a hand-edited conf may carry.
	edits["macos_cpu"] = macosGoldenCPU
	for _, k := range []string{"seed", "iso", "kernel", "initrd",
		"boot_args", "fixed_iso", "keep_media"} {
		edits[k] = ""
	}
	// Render the guest-side bootstrap script into the artifacts dir;
	// bootstrapSSH uploads and sudo-runs it after the guest is up.
	script := renderMacGoldenSetup(r.p, r.kp.pub)
	if err := os.WriteFile(filepath.Join(r.artDir, "macgolden-setup.sh"),
		[]byte(script), 0o644); err != nil {
		return err
	}
	r.e.progress("prepare", "golden image: conf wired for headless boot "+
		"(Skylake-Client cpu, ssh bootstrap pending)")
	return confSet(r.confPath, edits)
}

// bootstrapSSH waits for the guest's sshd, password-logs in as the
// image's built-in cocoon account and runs the setup script that
// installs the run key + requested identity. Afterwards wait-ssh can
// connect as the profile user with the ephemeral key.
func (m *macosGolden) bootstrapSSH(ctx context.Context, r *runCtx) error {
	return m.bootstrapSSHBudget(ctx, r, sshBootstrapTimeout(r))
}

// bootstrapSSHBudget is bootstrapSSH with an explicit time budget —
// the production caller passes sshBootstrapTimeout(r); tests pass
// milliseconds so the unreachable/failed-login deadline paths are
// exercisable without minute-long sleeps.
func (m *macosGolden) bootstrapSSHBudget(ctx context.Context, r *runCtx,
	budget time.Duration) error {
	scriptPath := filepath.Join(r.artDir, "macgolden-setup.sh")
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		return fmt.Errorf("bootstrap script: %w", err)
	}
	// Wait for sshd to accept TCP — the golden image takes a few minutes
	// to reach Remote Login after the OpenCore picker auto-boots.
	addr := fmt.Sprintf("127.0.0.1:%d", r.sshPort)
	deadline := time.Now().Add(budget)
	var last error
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err == nil {
			conn.Close()
			break
		}
		last = err
		time.Sleep(4 * time.Second)
	}
	if time.Now().After(deadline) {
		return fmt.Errorf("golden sshd not reachable on %s within budget (last: %v)",
			addr, last)
	}

	// Password-auth as the built-in account — the only credential the
	// stock image accepts before the run key is installed.
	var c *ssh.Client
	deadline = time.Now().Add(budget)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		var err error
		c, err = sshDialPassword(r.sshPort, goldenBootstrapUser, goldenBootstrapPass)
		if err == nil {
			break
		}
		last = err
		time.Sleep(4 * time.Second)
	}
	if c == nil {
		return fmt.Errorf("golden bootstrap login %s@%s failed: %v",
			goldenBootstrapUser, addr, last)
	}
	defer c.Close()
	r.e.progress("bootstrap-ssh", "logged in as "+goldenBootstrapUser+
		" — installing run key + identity")

	// Stage the script world-writable-free in /tmp (no sudo needed), then
	// sudo-execute it. `echo pass | sudo -S` feeds the admin password on a
	// dedicated pipe so the script's own stdin stays clean.
	if out, rc, err := sshRunStdin(c,
		"cat > /tmp/qp-goldensetup.sh && chmod 700 /tmp/qp-goldensetup.sh",
		script); err != nil || rc != 0 {
		return fmt.Errorf("stage bootstrap script: rc=%d %v: %s",
			rc, err, tailLines(out, 3))
	}
	out, rc, err := sshExec(c,
		fmt.Sprintf("echo %s | sudo -S -p '' bash /tmp/qp-goldensetup.sh",
			shellQ(goldenBootstrapPass)))
	if err != nil {
		return fmt.Errorf("bootstrap exec: %w: %s", err, tailLines(out, 5))
	}
	if rc != 0 {
		return fmt.Errorf("bootstrap script rc=%d: %s", rc, tailLines(out, 8))
	}
	// Cleanup the staged script + cached sudo timestamp is per-boot anyway.
	_, _, _ = sshExec(c, "rm -f /tmp/qp-goldensetup.sh")
	r.e.progress("bootstrap-ssh", "identity installed — run key authorized")
	return nil
}

// sshBootstrapTimeout bounds the whole bootstrap-ssh step: guest boot to
// Remote Login is the long pole (OpenCore picker + first-boot daemons).
func sshBootstrapTimeout(r *runCtx) time.Duration {
	if r.p.Automation.SSHTimeoutMin > 0 {
		return time.Duration(r.p.Automation.SSHTimeoutMin) * time.Minute
	}
	return 10 * time.Minute
}
