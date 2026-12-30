package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Real-guest end-to-end: unlike the canned-SSH matrix in flow_test.go,
// every layer the pipeline touches here is genuine:
//
//   - guest userland: a dockerized Ubuntu 24.04 running a real OpenSSH
//     sshd. Pubkey auth is bridged by AuthorizedKeysCommand, which
//     reads the run's own generated key the moment genKeypair writes
//     it into the mounted workdir — no test-side key injection;
//   - VM side: the production `quickemu --vm` launcher spawning a real
//     qemu-system (+KVM) with pidfile, VNC, serial and QMP sockets;
//   - provisioning: every step's shell commands execute inside the
//     container for real — apt installs, hostname/sysctl writes,
//     package-manager detection, service probing;
//   - ops journal, run artifacts, verify checks: production paths.
//
// The one remaining synthetic seam is the disk image: the qcow2 is
// real bytes but holds no bootable OS, so QEMU sits at the firmware
// screen while the container plays "the guest". Making the downloaded
// image actually boot to this sshd is what the gated
// QESPEC_PROVISION_E2E matrix covers — this test proves everything
// between "conf exists" and "sealed artifacts" for real.

// realToolchain puts the dev-tree tool binaries on PATH so every
// qelib.FindTool sibling lookup inside the run resolves the genuine
// article: bin/ carries the public entry names (quickemu, quickget,
// quickget-catalog, ...), tools/<mod>/<mod> the rest (quickemu-ops,
// quickemu-qmp, quickemu-launch, ...). quickemu's own sibling calls
// (quickemu-launch, quickemu-qmp, ...) resolve through the same PATH.
// Returns the dirs it prepended so tests can build a restricted PATH
// (e.g. toolchain present but qemu-system absent).
func realToolchain(t *testing.T) []string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	if st, err := os.Stat(filepath.Join(root, "bin", "quickemu")); err == nil && st.Mode()&0o111 != 0 {
		dirs = append(dirs, filepath.Join(root, "bin"))
	}
	ents, err := os.ReadDir(filepath.Join(root, "tools"))
	if err != nil {
		t.Fatalf("read tools dir: %v", err)
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(root, "tools", e.Name(), e.Name())
		if st, err := os.Stat(p); err == nil && st.Mode()&0o111 != 0 {
			dirs = append(dirs, filepath.Dir(p))
		}
	}
	// Module-only CI builds leave tools/quickget-cli/quickget-cli but
	// not the generated bin/quickget entrypoint alias. The CLI binary is
	// the entrypoint implementation regardless of argv[0], so expose the
	// real product under the name the acquisition pipeline resolves.
	quickgetFound := false
	for _, d := range dirs {
		if st, err := os.Stat(filepath.Join(d, "quickget")); err == nil && st.Mode()&0o111 != 0 {
			quickgetFound = true
			break
		}
	}
	if !quickgetFound {
		cli := filepath.Join(root, "tools", "quickget-cli", "quickget-cli")
		if st, err := os.Stat(cli); err == nil && st.Mode()&0o111 != 0 {
			aliasDir := t.TempDir()
			if err := os.Symlink(cli, filepath.Join(aliasDir, "quickget")); err == nil {
				dirs = append([]string{aliasDir}, dirs...)
			}
		}
	}
	if len(dirs) == 0 {
		t.Skip("no dev-tree tool binaries — run `go run ./tools/dev build` first")
	}
	t.Setenv("PATH", strings.Join(dirs, string(os.PathListSeparator))+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dirs
}

// guestSpec describes a real container userland that can stand in
// for a booted guest: the image reference plus the shell fragment
// that installs a genuine OpenSSH server inside it. The package-
// manager dialect the pipeline detects is the container's REAL one
// — apt/dnf/zypper/pacman/apk — not a scripted answer.
type guestSpec struct {
	image   string
	install string
}

// distroGuest is a real sshd-enabled container standing in for the
// booted VM's userland.
type dockerGuest struct {
	name string
	port int
}

// Per-family OpenSSH installs — the same packages the matching
// cloud image would carry.
const (
	aptInstallSSH = `export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq openssh-server >/dev/null`
	dnfInstallSSH    = `dnf install -y -q openssh-server >/dev/null`
	zypperInstallSSH = `zypper --gpg-auto-import-keys --non-interactive install -y --no-recommends openssh >/dev/null`
	archInstallSSH   = `pacman-key --init >/dev/null 2>&1 || true
pacman-key --populate archlinux >/dev/null 2>&1 || true
pacman -Sy --noconfirm --needed openssh >/dev/null`
)

// guestScript installs and starts OpenSSH inside the container. The
// authorized-keys command reads the run's ephemeral pubkey straight
// out of the mounted workdir — the same file genKeypair writes for
// the real artifact store — so auth only succeeds once the run has
// minted its identity, exactly like a seeded cloud image would.
//
// The sshd_config is replaced wholesale: a minimal config is
// deterministic across distros (no reliance on each image's
// Include/drop-in layout). A real process named ntpd is started so
// normalizeGuestFiles' `pgrep -x ntpd` NTP-wait breaks on its first
// poll instead of burning 20×3s on a container that never runs one.
func guestScript(spec guestSpec) string {
	return `set -e
` + spec.install + `
# Without these explicit gates a failed package install (or a missing
# sshd binary) still exits 0: the final "test && start" AND-list is
# exempt from set -e, leaving a published port that resets every SSH
# handshake while the caller waits minutes for a guest that can never
# authenticate.
command -v sshd >/dev/null 2>&1 || test -x /usr/sbin/sshd
mkdir -p /run/sshd
ssh-keygen -A >/dev/null 2>&1
mkdir -p /etc/ssh
cat > /etc/ssh/sshd_config <<'SSHD'
Port 22
ListenAddress 0.0.0.0
HostKey /etc/ssh/ssh_host_rsa_key
HostKey /etc/ssh/ssh_host_ecdsa_key
HostKey /etc/ssh/ssh_host_ed25519_key
PermitRootLogin yes
PubkeyAuthentication yes
PasswordAuthentication no
KbdInteractiveAuthentication no
AuthorizedKeysCommand /qp-fetch-keys
AuthorizedKeysCommandUser root
SSHD
cat > /qp-fetch-keys <<'KEYS'
#!/bin/sh
cat /keys/*/.quickprovision/*/id_ed25519.pub 2>/dev/null | head -n 1
KEYS
chmod 755 /qp-fetch-keys
SSHD_BIN=$(command -v sshd || echo /usr/sbin/sshd)
cp /bin/sleep /usr/local/bin/ntpd 2>/dev/null && /usr/local/bin/ntpd 3600 &
if ! "$SSHD_BIN" -t; then
  exit 1
fi
"$SSHD_BIN"
`
}

// startDistroGuest launches the spec's image with sshd published on
// a free loopback port and the run's workdir mounted read-only at
// /keys for the authorized-keys fetch. Skips when docker or the
// image can't be brought up — the test then simply doesn't run,
// matching the repo's self-skip convention for missing deps.
func startDistroGuest(t *testing.T, workdir string, spec guestSpec) *dockerGuest {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not on PATH")
	}
	if out, err := exec.Command("docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		t.Skipf("docker daemon unavailable: %v: %s", err, strings.TrimSpace(string(out)))
	}
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	// quickemu's own fallback SSH forward claims :22220 when the conf
	// carries no port_forwards — never hand the guest that port.
	if port == 22220 {
		port++
	}
	name := fmt.Sprintf("qp-real-guest-%d-%d", os.Getpid(), time.Now().UnixNano()%1_000_000)
	// --cap-add SYS_ADMIN: the container stands in for a full VM guest
	// and the provisioning pipeline applies hostname/sysctl/mount-level
	// changes for real — without the capability `hostname` fails even
	// as root (no CAP_SYS_ADMIN in the default set) and the verify step
	// correctly reports the guest was never configured. Verified:
	// `hostname` inside a default container errors; with the cap it works.
	run := exec.Command("docker", "run", "-d", "--name", name,
		"--cap-add", "SYS_ADMIN",
		"-v", workdir+":/keys:ro",
		"-p", fmt.Sprintf("127.0.0.1:%d:22", port),
		spec.image, "sleep", "infinity")
	if out, err := run.CombinedOutput(); err != nil {
		t.Skipf("docker run %s failed (image pull or daemon?): %v: %s",
			spec.image, err, strings.TrimSpace(string(out)))
	}
	g := &dockerGuest{name: name, port: port}
	t.Cleanup(func() {
		exec.Command("docker", "rm", "-f", name).Run()
	})
	// CI forensics: when the run fails, the difference between "sshd
	// never ran", "sshd died mid-run" and "container died" is the whole
	// diagnosis — capture it before the rm cleanup (LIFO) destroys the
	// evidence.
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		logs, _ := exec.Command("docker", "logs", "--tail", "30", name).CombinedOutput()
		state, _ := exec.Command("docker", "inspect", "-f",
			"running={{.State.Running}} exit={{.State.ExitCode}} oom={{.State.OOMKilled}}",
			name).CombinedOutput()
		procs, _ := exec.Command("docker", "exec", name, "sh", "-c",
			"ps aux 2>/dev/null | grep -c [s]shd; ls /run/sshd 2>&1 | head -1").CombinedOutput()
		t.Logf("guest container forensics:\nstate: %s\nsshd-procs/run-sshd: %s\nlogs:\n%s",
			strings.TrimSpace(string(state)), strings.TrimSpace(string(procs)),
			tailLines(string(logs), 30))
	})
	// -i is not optional here: without it docker exec discards piped
	// stdin entirely — `sh -s` reads immediate EOF and exits 0 with the
	// script UNEXECUTED, so the install vacuously "succeeds" and the
	// published port resets every SSH handshake forever (docker-proxy
	// accepts even with no backend). This was the CI wait-ssh RST.
	setup := exec.Command("docker", "exec", "-i", name, "sh", "-s")
	setup.Stdin = strings.NewReader(guestScript(spec))
	if out, err := setup.CombinedOutput(); err != nil {
		t.Skipf("guest sshd setup failed: %v: %s", err, tailLines(string(out), 10))
	}
	// sshd daemonizes during setup; wait for the published port to serve
	// the SSH BANNER — a bare TCP accept proves nothing here: docker's
	// userland proxy accepts on the published port even when the
	// container's sshd is dead, then resets every handshake (the exact
	// CI failure mode this probe exists to catch early).
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 64)
			n, _ := conn.Read(buf)
			conn.Close()
			if n > 0 && strings.HasPrefix(string(buf[:n]), "SSH-") {
				return g
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	logs, _ := exec.Command("docker", "logs", "--tail", "20", name).CombinedOutput()
	t.Skipf("guest sshd never served an SSH banner; container logs:\n%s",
		tailLines(string(logs), 20))
	return nil
}

// startDockerGuest is the Ubuntu specialization kept for
// TestRunEndToEndRealGuest — same machinery, apt userland.
func startDockerGuest(t *testing.T, workdir string) *dockerGuest {
	return startDistroGuest(t, workdir, guestSpec{
		image:   "ubuntu:24.04",
		install: aptInstallSSH,
	})
}

// exec runs a command inside the guest container and returns stdout.
func (g *dockerGuest) exec(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("docker", append([]string{"exec", g.name}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker exec %v: %v: %s", args, err, tailLines(string(out), 5))
	}
	return string(out)
}

// remapForwardProvider wraps the inferred provider so prepare's
// port_forwards edit points at a throwaway port instead of the run's
// ssh_port: the container guest publishes sshd on ssh_port itself,
// and a QEMU hostfwd binding the same port would collide. The remapped
// forward is dead (the disk image boots no OS) but keeps the conf
// honest — quickemu never falls back to its :22220 default.
type remapForwardProvider struct{ provider }

func (d remapForwardProvider) prepare(r *runCtx) error {
	if err := d.provider.prepare(r); err != nil {
		return err
	}
	alt, err := freePort()
	if err != nil {
		return err
	}
	if err := confDrop(r.confPath, "port_forwards"); err != nil {
		return err
	}
	return confSet(r.confPath, map[string]string{
		"port_forwards": fmt.Sprintf("%d:22", alt)})
}

// realGuestProfileExtra configures the run to prove real behaviour:
// root login (container has no sudo path), a tiny real package for
// the detected apt path, a command leaving on-disk proof, and verify
// checks that read that proof back over SSH.
const realGuestProfileExtra = `
[identity]
username = "root"
hostname = "qp-real-guest"
[provision]
packages = ["file"]
[[provision.commands]]
name = "proof"
run = "id -u > /qp-proof-uid && hostname > /qp-proof-host && head -1 /etc/os-release > /qp-proof-os"
as = "root"
[[verify]]
name = "uid-root"
run = "cat /qp-proof-uid"
expect = "0"
[[verify]]
name = "hostname-applied"
run = "cat /qp-proof-host"
expect = "qp-real-guest"
[[verify]]
name = "real-distro"
run = "cat /qp-proof-os"
expect = "Ubuntu"
[[verify]]
name = "file-package"
type = "binary"
bin = "file"
`

func TestRunEndToEndRealGuest(t *testing.T) {
	realToolchain(t)
	if raceEnabled {
		// Same reasoning as TestRunEndToEnd — a real container+sshd
		// provisioning pass under -race is subprocess wall-clock.
		t.Skip("real-guest e2e excluded under -race")
	}
	for _, tool := range []string{"docker", "qemu-img", "qemu-system-x86_64"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	workdir, vmDir := stagedWorkdir(t, "ubuntu-cloud", "24.04", "qcow2")
	guest := startDockerGuest(t, workdir)

	// The conf's disk_img must be a real, non-empty image: quickemu-
	// launch's unused-disk heuristic rejects files at or under ~1.5MiB,
	// so the qcow2 is preallocated to 4M — genuine bytes QEMU attaches.
	name := "ubuntu-cloud-24.04"
	disk := filepath.Join(vmDir, name+".qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2",
		"-o", "preallocation=full", disk, "4M").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img create: %v: %s", err, out)
	}

	p := runProfile(t, "ubuntu-cloud", "24.04", guest.port, realGuestProfileExtra)
	if p.Automation.Provider != "nocloud-image" {
		t.Fatalf("provider %q, want inferred nocloud-image", p.Automation.Provider)
	}
	prov, err := pickProvider(p)
	if err != nil {
		t.Fatal(err)
	}
	if prov.id() != "nocloud-image" {
		t.Fatalf("inferred provider %q, want nocloud-image", prov.id())
	}
	if rc := runSteps(p, t.TempDir(), workdir, false, false, nil,
		remapForwardProvider{prov}); rc != 0 {
		t.Fatalf("run rc=%d", rc)
	}

	// Guest-side proof: the pipeline's commands ran for real inside
	// the container — not canned handler output.
	if got := strings.TrimSpace(guest.exec(t, "cat", "/qp-proof-uid")); got != "0" {
		t.Fatalf("proof uid = %q, want 0 (root)", got)
	}
	if got := strings.TrimSpace(guest.exec(t, "cat", "/qp-proof-host")); got != "qp-real-guest" {
		t.Fatalf("proof hostname = %q, want qp-real-guest", got)
	}
	if got := guest.exec(t, "head", "-1", "/etc/os-release"); !strings.Contains(got, "Ubuntu") {
		t.Fatalf("guest os-release = %q, want a real ubuntu userland", got)
	}
	// The package step really went through apt: both the profile's
	// package and the auto-installed guest agent must be installed.
	for _, pkg := range []string{"file", "qemu-guest-agent"} {
		if out := guest.exec(t, "dpkg-query", "-W", "-f=${Status}", pkg); !strings.Contains(out, "install ok installed") {
			t.Fatalf("%s not really installed: %q", pkg, out)
		}
	}

	// Run artifacts prove the production path completed: manifest,
	// events log and a completed ops journal under the VM dir.
	manifests, _ := filepath.Glob(filepath.Join(vmDir, ".quickprovision", "*", "manifest.json"))
	if len(manifests) != 1 {
		t.Fatalf("expected one manifest under %s, got %v", vmDir, manifests)
	}
	artDir := filepath.Dir(manifests[0])
	ev, err := os.ReadFile(filepath.Join(artDir, "events.jsonl"))
	if err != nil || !strings.Contains(string(ev), "run.completed") {
		t.Fatalf("events.jsonl lacks run.completed: %v", err)
	}
	// The noCloud prepare built a real cloud-init seed for the conf.
	if _, err := os.Stat(filepath.Join(vmDir, "seed.iso")); err != nil {
		t.Fatalf("seed.iso missing — prepare did not run for real: %v", err)
	}
}
