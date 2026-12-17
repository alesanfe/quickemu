// helpers.go: small shared bits — sibling-tool invocation, conf-file
// editing, json sugar and the /proc liveness check.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// toolOut runs a sibling quickemu-* binary and captures stdout —
// qelib.Tool resolves dev-tree and packaged layouts via FindTool.
// The child runs in its own process group so cancellation kills the
// whole tree: a grandchild keeping the stdout fd would otherwise pin
// the pipe open and block Wait() long after the child is dead.
func toolOut(ctx context.Context, name string, args ...string) (string, error) {
	bin, err := qelib.FindTool(name)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	groupKill(cmd)
	var buf, sbuf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &sbuf
	err = cmd.Run()
	if err != nil {
		// Sibling tools report the real failure reason on stderr
		// (qemu died on start, missing firmware, conf parse) while
		// stdout stays the human banner — a bare "exit status 1"
		// leaves triage blind, so the error carries the tail.
		if t := tailLines(sbuf.String(), 8); t != "" {
			err = fmt.Errorf("%w: %s", err, t)
		}
	}
	return buf.String(), err
}

// appendFile appends data to path, creating it — used for the
// chronological launch.log that accumulates every VM launch.
func appendFile(path, data string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(data)
	return err
}

// toolOutStreams is toolOut with the streams separated — callers that
// persist launch evidence need the full stderr, not just the 8-line
// error tail (a bare "qemu died on start" hid the real cause once).
func toolOutStreams(ctx context.Context, name string, args ...string) (string, string, error) {
	bin, err := qelib.FindTool(name)
	if err != nil {
		return "", "", err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	groupKill(cmd)
	var buf, sbuf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &sbuf
	err = cmd.Run()
	return buf.String(), sbuf.String(), err
}

// toolRun streams a sibling's stdout through fn line by line — used
// for quickget downloads whose progress belongs in events. Same
// process-group contract as toolOut.
func toolRun(ctx context.Context, dir, name string, fn func(string), args ...string) error {
	return toolRunEnv(ctx, dir, name, nil, fn, args...)
}

// toolRunEnv is toolRun with extra environment for the child —
// macos-recovery needs QE_MACOS_PAYLOAD=1 on the quickget call so
// acquire also pulls the full-installer pieces. stderr keeps going to
// the console AND is tee'd into a small tail buffer — a bare "exit
// status 1" from a 40-minute download leaves triage blind, so the
// returned error carries the child's last stderr bytes.
func toolRunEnv(ctx context.Context, dir, name string, env []string, fn func(string), args ...string) error {
	bin, err := qelib.FindTool(name)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	groupKill(cmd)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errTail tailBuf
	cmd.Stderr = io.MultiWriter(os.Stderr, &errTail)
	if err := cmd.Start(); err != nil {
		return err
	}
	lbuf := make([]byte, 0, 4096)
	one := make([]byte, 1024)
	for {
		n, err := out.Read(one)
		lbuf = append(lbuf, one[:n]...)
		for {
			i := bytes.IndexByte(lbuf, '\n')
			if i < 0 {
				break
			}
			if fn != nil {
				fn(string(bytes.TrimSpace(lbuf[:i])))
			}
			lbuf = lbuf[i+1:]
		}
		if err != nil {
			break
		}
	}
	if len(lbuf) > 0 && fn != nil {
		fn(string(bytes.TrimSpace(lbuf)))
	}
	if err := cmd.Wait(); err != nil {
		if tail := errTail.String(); tail != "" {
			return fmt.Errorf("%w — stderr tail: %s", err, tail)
		}
		return err
	}
	return nil
}

// tailBuf keeps only the trailing bytes of a stream — bounded memory
// for hour-long progress spam, enough context to name the failure.
type tailBuf struct{ b []byte }

func (t *tailBuf) Write(p []byte) (int, error) {
	const max = 4096
	t.b = append(t.b, p...)
	if len(t.b) > max {
		t.b = t.b[len(t.b)-max:]
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	return string(bytes.TrimSpace(t.b))
}

// dataFile resolves a repo data file (catalog, schemas) through the
// same layouts qelib.DataFile covers — thin wrapper so call sites
// stay readable.
func dataFile(rel ...string) string {
	return qelib.DataFile(rel...)
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func trimLine(s string) string { return strings.TrimSpace(s) }

// pidAlive mirrors qelib.Alive (EPERM counts as alive; zombies don't)
// without exporting it — the seam keeps quickprovision free to run a
// reaped-child fast path later.
func pidAlive(pid int) bool {
	return qelib.Alive(pid)
}

// NewBytesReader adapts a byte slice to io.Reader for ssh stdin.
type byteReader struct{ b []byte }

func NewBytesReader(b []byte) io.Reader { return &byteReader{b: b} }

func (r *byteReader) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.b)
	r.b = r.b[n:]
	return n, nil
}

// confSet upserts key="value" lines in a quickemu .conf. Keys absent
// from kv are untouched; a key present with empty value is removed.
// The file is rewritten wholesale — confs are tiny.
var confKeyRe = regexp.MustCompile(`^([A-Za-z_]+)=`)

func confSet(confPath string, kv map[string]string) error {
	b, err := os.ReadFile(confPath)
	if err != nil {
		return err
	}
	var keep []string
	for _, l := range strings.Split(string(b), "\n") {
		if m := confKeyRe.FindStringSubmatch(l); m != nil {
			if _, overridden := kv[m[1]]; overridden {
				continue
			}
		}
		keep = append(keep, l)
	}
	for k, v := range kv {
		if v == "" {
			continue
		}
		// The value lands inside key="..." verbatim — a newline
		// breaks out of the line and injects arbitrary conf entries
		// for every parser. ('"' stays allowed: kernel-arg values
		// legitimately carry quoted params, e.g. Harvester's
		// interfaces="name:enp0s9".)
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("confSet %s: value contains newline", k)
		}
		keep = append(keep, fmt.Sprintf("%s=\"%s\"", k, v))
	}
	out := strings.Join(keep, "\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return os.WriteFile(confPath, []byte(out), 0o644)
}

// confDrop removes keys entirely — used post-install to undo the
// kernel/initrd/boot_args overrides that would re-run the installer.
func confDrop(confPath string, keys ...string) error {
	b, err := os.ReadFile(confPath)
	if err != nil {
		return err
	}
	drop := map[string]bool{}
	for _, k := range keys {
		drop[k] = true
	}
	var keep []string
	for _, l := range strings.Split(string(b), "\n") {
		if m := confKeyRe.FindStringSubmatch(l); m != nil && drop[m[1]] {
			continue
		}
		keep = append(keep, l)
	}
	return os.WriteFile(confPath, []byte(strings.Join(keep, "\n")), 0o644)
}

// confGet reads one key's raw value.
func confGet(confPath, key string) string {
	b, err := os.ReadFile(confPath)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		kv := strings.SplitN(l, "=", 2)
		if len(kv) == 2 && strings.TrimSpace(kv[0]) == key {
			return strings.Trim(strings.TrimSpace(kv[1]), `"`)
		}
	}
	return ""
}

// findVMConf locates the .conf quickget produced under dir. Two
// layouts exist: flat (<dir>/<os>-<rel>.conf + <dir>/<os>-<rel>/) and
// nested (<dir>/<os>-<rel>/<os>-<rel>.conf). vmDir follows the
// launcher's own rule — the dir holding the disk image when the conf
// points into a subdirectory, else <confdir>/<vmname>.
func findVMConf(dir string) (confPath, vmDir, vmName string, err error) {
	var ents []string
	for _, pat := range []string{"*.conf", filepath.Join("*", "*.conf")} {
		g, _ := filepath.Glob(filepath.Join(dir, pat))
		ents = append(ents, g...)
	}
	if len(ents) == 0 {
		return "", "", "", fmt.Errorf("no .conf under %s", dir)
	}
	newest := ents[0]
	var mt int64
	for _, p := range ents {
		if st, e := os.Stat(p); e == nil && st.ModTime().Unix() >= mt {
			mt, newest = st.ModTime().Unix(), p
		}
	}
	confPath = newest
	vmName = strings.TrimSuffix(filepath.Base(confPath), ".conf")
	vmDir = deriveVMDir(confPath)
	return confPath, vmDir, vmName, nil
}

// deriveVMDir mirrors quickemu-launch's vmDir(): the runtime dir is
// where the disk lives — flat confs point at <name>/<image> and
// resizeDiskToSpec grows a pre-imaged guest disk to the declared
// disk_size. Cloud/appliance images ship a small rootfs (2-4G) and
// nothing else resizes them — the qcow2 capacity sits unused while
// fs-free/pm probes see a "full" filesystem (ubuntu-cloud cluster).
// Grow-only and metadata-only: an image already at/over spec, or
// one qemu-img cannot probe (ova tar), is left alone.
func resizeDiskToSpec(r *runCtx) error {
	size := r.p.Machine.DiskSize
	if size == "" {
		size = confGet(r.confPath, "disk_size")
	}
	gb := strings.TrimSuffix(strings.ToUpper(size), "G")
	n, err := strconv.Atoi(strings.TrimSpace(gb))
	if err != nil || n <= 0 {
		return nil
	}
	d := confGet(r.confPath, "disk_img")
	if d == "" {
		return nil
	}
	disk := resolveConfPath(r.confPath, d)
	info, err := exec.Command("qemu-img", "info", "--output=json", disk).Output()
	if err != nil {
		return nil
	}
	var v struct {
		VirtualSize int64 `json:"virtual-size"`
	}
	if json.Unmarshal(info, &v) != nil {
		return nil
	}
	if v.VirtualSize >= int64(n)<<30 {
		return nil
	}
	if err := exec.Command("qemu-img", "resize", disk, size).Run(); err != nil {
		return fmt.Errorf("qemu-img resize %s → %s: %w", disk, size, err)
	}
	r.e.progress("prepare",
		fmt.Sprintf("grew disk image %s → %s", d, size))
	return nil
}

// runtime files land beside the disk, not beside the conf.
func deriveVMDir(confPath string) string {
	confDir := filepath.Dir(confPath)
	name := strings.TrimSuffix(filepath.Base(confPath), filepath.Ext(confPath))
	for _, k := range []string{"disk_img", "img"} {
		if d := confGet(confPath, k); d != "" {
			if filepath.IsAbs(d) {
				return filepath.Dir(d)
			}
			return filepath.Dir(filepath.Join(confDir, d))
		}
	}
	if st, err := os.Stat(filepath.Join(confDir, name)); err == nil && st.IsDir() {
		return filepath.Join(confDir, name)
	}
	return confDir
}

// resolveConfPath makes a conf-relative path absolute — conf values
// like disk_img="vm/file.img" are relative to the conf's directory.
func resolveConfPath(confPath, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(filepath.Dir(confPath), p)
}
