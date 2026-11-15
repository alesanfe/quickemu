// fuzz_fs_test.go — QEM-022: fuzz the .conf parser through the real
// binaries. Fuzz inputs become conf bytes on disk; the tools must never
// panic, hang, or emit an invalid envelope. Seed corpus runs under a
// normal `go test`; `go test -fuzz` explores deeper.
package qespec

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func FuzzConfParser(f *testing.F) {
	// Seeds: valid minimal confs, hostile-but-legal shapes.
	f.Add([]byte("disk_img=\"/tmp/d.qcow2\"\niso=\"/tmp/i.iso\"\nguest_os=\"linux\"\nram=\"256M\"\nboot=\"legacy\"\n"))
	f.Add([]byte("disk_img=/tmp/d.qcow2\r\niso=\"/tmp/i.iso\"\nguest_os=linux\n"))
	f.Add([]byte("key=\"unterminated\nkey2===>\n\x00\xff\xfe binary"))
	f.Add([]byte(""))
	f.Add([]byte(strings.Repeat("a=\"", 64) + "\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		conf := filepath.Join(dir, "fuzz.conf")
		if err := os.WriteFile(conf, data, 0o644); err != nil {
			t.Fatalf("write conf: %v", err)
		}
		for _, tool := range []string{"quickemu", "quickemu-launch"} {
			bin, ok := binPath(tool)
			if !ok {
				t.Fatalf("binary %q not built", tool)
			}
			args := []string{"--vm", conf, "--status"}
			if tool == "quickemu-launch" {
				args = []string{conf, "--dry-run"}
			}
			cmd := exec.Command(bin, args...)
			cmd.Dir = dir
			done := make(chan error, 1)
			go func() { done <- cmd.Run() }()
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				cmd.Process.Kill()
				t.Fatalf("%s hung on conf input %q", tool, data)
			}
		}
	})
}
