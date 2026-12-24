package qespec

import (
	"archive/tar"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestOvaImportCancelKillsChildAndRollsBack: the qemu-img child must
// not survive a cancellation — before the worker-side trap nothing even
// signalled the worker, and a SIGTERM that only hit the parent would
// have left qemu-img writing as an orphan. A sleeping qemu-img double
// makes the convert hang deterministically without big fixtures.
func TestOvaImportCancelKillsChildAndRollsBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM cancellation is a posix surface")
	}
	// qemu-img double: record its pid, then hang — the convert never
	// completes, so cancellation is the only way out.
	bin := t.TempDir()
	pidFile := filepath.Join(bin, "qimg.pid")
	fake := "#!/bin/sh\necho $$ > " + pidFile + "\nexec sleep 300\n"
	fp := filepath.Join(bin, "qemu-img")
	if err := os.WriteFile(fp, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}

	// Minimal valid OVA — the double never inspects the disk.
	parent := t.TempDir()
	ovaPath := filepath.Join(parent, "ovm.ova")
	writeOvaFixture(t, ovaPath)

	ctx := filepath.Join(parent, "ctxvm")
	if err := os.MkdirAll(ctx, 0o755); err != nil {
		t.Fatal(err)
	}
	Write(t, parent, "ctxvm.conf", "guest_os=\"linux\"\n")
	dest := t.TempDir()

	vmBin := Bin(t, "quickemu-vm")
	opsBin := Bin(t, "quickemu-ops")
	worker := exec.Command(vmBin, "ova-import", ctx, ovaPath, dest)
	worker.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.Wait() }()

	// The qemu-img child must be in flight before we cancel — the pid
	// file is the proof the convert phase actually started.
	childPid := 0
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
				childPid = n
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if childPid == 0 {
		worker.Process.Kill()
		<-done
		t.Fatal("qemu-img double never started — convert phase unreached")
	}

	// Journal must be live by now — cancel through the real verb.
	opID := ""
	for time.Now().Before(deadline) {
		ents, _ := filepath.Glob(filepath.Join(ctx, "ops", "*.json"))
		if len(ents) == 1 {
			if b, err := os.ReadFile(ents[0]); err == nil {
				var o map[string]any
				if json.Unmarshal(b, &o) == nil {
					if pid, _ := o["workerPid"].(float64); pid > 0 {
						opID, _ = o["operationId"].(string)
						break
					}
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if opID == "" {
		worker.Process.Kill()
		<-done
		t.Fatal("journal never recorded the import worker")
	}
	cancel := exec.Command(opsBin, "cancel", "--vmdir", ctx, "--id", opID)
	if co, err := cancel.CombinedOutput(); err != nil {
		t.Fatalf("cancel verb failed: %v\n%s", err, co)
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		worker.Process.Kill()
		t.Fatal("worker did not exit promptly after cancellation")
	}

	// THE assertion this test exists for: no orphaned converter — the
	// sleeping child must be dead, not still running for five minutes.
	deadline = time.Now().Add(5 * time.Second)
	for {
		if err := syscall.Kill(childPid, 0); err != nil {
			break // dead — what we want
		}
		if time.Now().After(deadline) {
			t.Fatalf("qemu-img child pid %d survived cancellation", childPid)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Full rollback: the half-imported VM directory must not exist.
	if _, err := os.Stat(filepath.Join(dest, "ovm")); !os.IsNotExist(err) {
		t.Fatalf("partial VM dir survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "ovm.conf")); !os.IsNotExist(err) {
		t.Fatalf("partial conf survived: %v", err)
	}
	if o := journalOp(t, ctx); o["state"] != "cancelled" {
		t.Fatalf("journal state = %v, want cancelled", o["state"])
	}
}

// writeOvaFixture packs the minimal member set ova-import validates.
func writeOvaFixture(t *testing.T, path string) {
	t.Helper()
	const ovf = `<Envelope><VirtualSystem ovf:id="ovm">
<Section><Item><rasd:ResourceType>3</rasd:ResourceType>
<rasd:VirtualQuantity>2</rasd:VirtualQuantity></Item></Section>
<OperatingSystemSection ovf:id="Ubuntu_64"><Info>u</Info></OperatingSystemSection>
<References><File ovf:href="ovm-disk1.vmdk" ovf:id="file1"/></References>
<DiskSection><Disk ovf:fileRef="file1" ovf:capacity="100"/></DiskSection>
</VirtualSystem></Envelope>`
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	for _, m := range []struct{ name, body string }{
		{"ovm.ovf", ovf},
		{"ovm.mf", "SHA256(ovm.ovf)= x\n"},
		{"ovm-disk1.vmdk", "fakevmdk"},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(m.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}
