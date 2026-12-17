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

// TestRunEndToEndRealBoot is the suite's all-real lane: quickget
// downloads the genuine cirros cloud image (~20MiB raw disk), the
// production `quickemu --vm` launcher boots it under KVM, the
// guest's own dropbear sshd answers the run key the NoCloud seed
// delivers, and every provision/verify/shutdown command executes
// inside the real guest — including a real `poweroff`. Nothing is
// canned: no fake binaries, no scripted SSH, no staged conf, no
// staged disk.
//
// Self-skips without KVM or WAN reachability to the cirros CDN.
// Where both exist it runs as an ordinary test: the download is
// ~20MiB and a KVM boot lands sshd well under a minute (the
// qespec matrix verified this exact image live).

func kvmUsable() bool {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func tcpReachable(addr string, timeout time.Duration) bool {
	for i := 0; i < 2; i++ {
		conn, err := net.DialTimeout("tcp", addr, timeout)
		if err == nil {
			_ = conn.Close()
			return true
		}
		time.Sleep(time.Second)
	}
	return false
}

func TestRunEndToEndRealBoot(t *testing.T) {
	realToolchain(t)
	for _, tool := range []string{"qemu-img", "qemu-system-x86_64"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	if !kvmUsable() {
		t.Skip("/dev/kvm not usable — a real cirros boot needs KVM")
	}
	if !tcpReachable("download.cirros-cloud.net:443", 8*time.Second) {
		t.Skip("cirros CDN unreachable — the real image download needs WAN")
	}
	// cirros runs no NTP daemon and its privilege probe can sit the
	// full sudo-poll interval; keep the wait bounded like the unit
	// tests so a passing run doesn't burn a minute on it.
	oldPoll := sudoPollInterval
	sudoPollInterval = 200 * time.Millisecond
	t.Cleanup(func() { sudoPollInterval = oldPoll })

	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	// Empty workdir on purpose: the acquire step must really run
	// quickget against the live catalog and CDN.
	workdir := t.TempDir()
	p, err := loadProfile(writeProfile(t, fmt.Sprintf(`
[profile]
name = "qp-real-boot"
[system]
os = "cirros"
release = "latest"
arch = "amd64"
[identity]
username = "cirros"
hostname = "qp-real-boot"
[machine]
cpus = 1
ram = "512M"
disk_size = "1G"
ssh_port = %d
[automation]
install_timeout_min = 15
ssh_timeout_min = 5
[[provision.commands]]
name = "proof"
run = "id -un > /tmp/qp-proof-user && uname -n > /tmp/qp-proof-host"
[[verify]]
name = "user-cirros"
run = "cat /tmp/qp-proof-user"
expect = "cirros"
[[verify]]
name = "hostname-applied"
run = "cat /tmp/qp-proof-host"
expect = "qp-real-boot"
[[verify]]
name = "ssh-alive"
run = "true"
[finalize]
shutdown = true
`, port)))
	if err != nil {
		t.Fatal(err)
	}
	if p.Automation.Provider != "nocloud-image" {
		t.Fatalf("provider %q, want inferred nocloud-image", p.Automation.Provider)
	}
	if rc := runSteps(p, t.TempDir(), workdir, false, false, nil, nil); rc != 0 {
		t.Fatalf("run rc=%d", rc)
	}

	// Real download evidence: quickget fetched the genuine artifact
	// — one resolved conf plus the ~20MiB raw disk image.
	confs, _ := filepath.Glob(filepath.Join(workdir, "cirros-*.conf"))
	if len(confs) != 1 {
		t.Fatalf("expected one cirros conf in %s, got %v", workdir, confs)
	}
	imgs, _ := filepath.Glob(filepath.Join(workdir, "cirros-*", "cirros-*-disk.img"))
	if len(imgs) != 1 {
		t.Fatalf("expected the downloaded cirros disk image, got %v", imgs)
	}
	if st, err := os.Stat(imgs[0]); err != nil || st.Size() < 1<<20 {
		t.Fatalf("downloaded image suspiciously small: %v %v", st, err)
	}

	// Sealed artifacts on the production path, under the resolved
	// vm dir quickget created (cirros-<resolved-release>).
	manifests, _ := filepath.Glob(filepath.Join(workdir, "cirros-*",
		".quickprovision", "*", "manifest.json"))
	if len(manifests) != 1 {
		t.Fatalf("expected one manifest under %s, got %v", workdir, manifests)
	}
	artDir := filepath.Dir(manifests[0])
	ev, err := os.ReadFile(filepath.Join(artDir, "events.jsonl"))
	if err != nil || !strings.Contains(string(ev), "run.completed") {
		t.Fatalf("events.jsonl lacks run.completed: %v", err)
	}
}
