// Package qelib: helpers shared by the quickemu Go tools — the
// canonical v1 JSON envelope (schemas/v1/response.schema.json),
// --flag=value argument normalization, EPERM-aware process liveness
// and sibling-tool resolution.
package qelib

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
	"time"
)

// QEVersion is the product version reported in meta.quickemuVersion.
const QEVersion = "5.5.0"

// NormArgs expands "--flag=value" into "--flag value" so flag.Parse
// accepts both spellings. The output is a fresh slice — writing into
// a[:0] would clobber unread elements.
func NormArgs(a []string) []string {
	out := make([]string, 0, len(a))
	for _, s := range a {
		if strings.HasPrefix(s, "--") {
			if i := strings.IndexByte(s, '='); i > 0 {
				out = append(out, s[:i], s[i+1:])
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// Alive reports whether pid is a live process — implementations live
// in alive_unix.go (kill(0) + /proc zombie check) and
// alive_windows.go (OpenProcess).

// QEError is one errors[] element of the v1 envelope.
type QEError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Severity  string `json:"severity"`
	Retryable bool   `json:"retryable"`
}

// QMPCmd marshals a QMP {"execute":...} command object; arguments is
// omitted when nil.
func QMPCmd(execute string, args map[string]any) string {
	m := map[string]any{"execute": execute}
	if args != nil {
		m["arguments"] = args
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// CmdName derives the envelope command field: "<tool>.<action>" from
// argv[1] (post-NormArgs), falling back to the bare tool name.
func CmdName(tool string) string {
	if len(os.Args) > 1 {
		return tool + "." + os.Args[1]
	}
	return tool
}

// Emit prints the canonical v1 envelope: {schemaVersion, command,
// success, data, warnings, errors, meta{quickemuVersion, timestamp,
// operationId?}}.
func Emit(cmd, tool string, success bool, data any, errs any) {
	if errs == nil {
		errs = []any{}
	}
	meta := map[string]any{
		"quickemuVersion": QEVersion,
		"tool":            tool,
		"timestamp":       time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}
	if op := os.Getenv("OPID"); op != "" {
		meta["operationId"] = op
	} else if op := os.Getenv("OP_ID"); op != "" {
		meta["operationId"] = op
	}
	b, _ := json.Marshal(map[string]any{
		"schemaVersion": 1, "command": cmd, "success": success,
		"data": data, "warnings": []any{}, "errors": errs, "meta": meta,
	})
	fmt.Println(string(b))
}

// EmitOK prints a success envelope.
func EmitOK(cmd, tool string, data any) { Emit(cmd, tool, true, data, []any{}) }

// Fail prints an error envelope with one error[] entry and exits 1.
func Fail(cmd, tool, code, msg string) {
	Emit(cmd, tool, false, nil, []QEError{
		{Code: code, Message: msg, Severity: "error", Retryable: false}})
	os.Exit(1)
}

// selfExe is the executable seam — tests stub it so sibling
// resolution points at a fixture tree.
var selfExe = os.Executable

// resolveExecutable follows executable symlinks before layout
// lookups. Darwin reports the symlink used at exec time rather than
// the link target, unlike Linux /proc/self/exe. Resolve only the
// final link chain: filepath.EvalSymlinks would also canonicalise
// symlinked parents such as macOS /tmp, needlessly rewriting every
// reported dev-tree path.
func resolveExecutable(exe string) string {
	for i := 0; i < 255; i++ {
		target, err := os.Readlink(exe)
		if err != nil {
			return exe
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(exe), target)
		}
		exe = target
	}
	return exe
}

// FindTool resolves a sibling tool binary: next to this executable
// FIRST (packaged libexec/ + dev-tree layouts — a sibling is the
// version-matched tool this build was shipped with), then ../<name>/
// <name> dev dirs, then PATH as the last resort. PATH first would let
// a stale or hostile earlier-PATH binary impersonate the backend.
func FindTool(name string) (string, error) {
	if exe, err := selfExe(); err == nil {
		dir := filepath.Dir(resolveExecutable(exe))
		for _, p := range []string{
			// Dev-tree tools first: a stray sibling binary next to the
			// caller (e.g. a stale bin/<name> left by a manual build)
			// must never shadow the module the tree actually builds.
			// Packaged trees have no tools/ dir, so order is inert there.
			filepath.Join(dir, "..", "tools", name, name),
			// Packaged: <prefix>/bin/<entry> -> <prefix>/libexec/quickemu/<name>
			filepath.Join(dir, "..", "libexec", "quickemu", name),
			filepath.Join(dir, "..", "lib", "quickemu", name),
			filepath.Join(dir, name),
			filepath.Join(dir, "..", name, name),
		} {
			if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				return p, nil
			}
		}
	}
	if bin, err := exec.LookPath(name); err == nil {
		return bin, nil
	}
	return "", fmt.Errorf("%s: not on PATH", name)
}

// toolTimeout bounds a sibling invocation — without it a hung tool
// (blocked on a lock, a wedged socket, an unresponsive subprocess of
// its own) hangs the whole CLI and every caller upstream of it
// (quickgui's Process.run, the API daemon). QE_TOOL_TIMEOUT overrides
// in seconds; 0 disables the bound entirely.
func toolTimeout() time.Duration {
	if v := os.Getenv("QE_TOOL_TIMEOUT"); v != "" {
		if sec, err := strconv.ParseFloat(v, 64); err == nil {
			if sec <= 0 {
				return 0
			}
			return time.Duration(sec * float64(time.Second))
		}
	}
	return 30 * time.Minute
}

// Tool runs a sibling quickemu-* binary, capturing stdout for the
// caller while stderr passes straight through.
func Tool(name string, env []string, args ...string) (string, error) {
	out, _, err := ToolBoth(name, env, args...)
	return out, err
}

// ToolBoth runs a sibling quickemu-* binary like Tool, additionally
// capturing stderr into the second return value. stderr still tees
// through live — Bash subprocess parity is untouched — but JSON-mode
// callers can lift the child's ERROR! lines into envelope messages
// instead of reporting whatever progress echo stdout happened to hold.
func ToolBoth(name string, env []string, args ...string) (string, string, error) {
	bin, err := FindTool(name)
	if err != nil {
		return "", "", err
	}
	cmd := execCommand(bin, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var buf, ebuf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = io.MultiWriter(os.Stderr, &ebuf)
	if d := toolTimeout(); d <= 0 {
		err = cmd.Run()
		return buf.String(), ebuf.String(), err
	} else {
		if err := cmd.Start(); err != nil {
			return "", "", err
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err = <-done:
			return buf.String(), ebuf.String(), err
		case <-time.After(d):
			cmd.Process.Kill()
			<-done
			return buf.String(), ebuf.String(), fmt.Errorf("%s: timed out after %s", name, d)
		}
	}
}

// ToolT runs a sibling quickemu-* binary with an explicit timeout,
// capturing combined stdout+stderr (callers that need the child's
// error text use this; Tool passes stderr straight through instead).
func ToolT(name string, d time.Duration, env []string, args ...string) (string, error) {
	bin, err := FindTool(name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	cmd := execCommandCtx(ctx, bin, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("%s timed out after %s", name, d)
	}
	return string(out), err
}

// EmitErr emits the v1 error envelope for <cmd> and returns the exit
// code — the shared shape of the per-tool die() helpers. Unlike Fail
// it does not exit: callers in main-dispatch return the code upward.
func EmitErr(cmd, tool, code, msg string) int {
	Emit(cmd, tool, false, nil,
		[]QEError{{Code: code, Message: msg, Severity: "error", Retryable: false}})
	return 1
}

// ParamCheckConf: commands.sh parity — resolution_param_check,
// access_param_check and network_param_check applied to the merged
// conf (Bash sources the .conf then applies flag vars, so both paths
// land here). Messages mirror the Bash wording verbatim.
func ParamCheckConf(c map[string]string) []string {
	get := func(k string) string { return c[k] }
	var errs []string
	errs = append(errs, checkDims(get("width"), get("height"))...)
	for _, k := range []string{"access", "ssh_access"} {
		v := get(k)
		if v == "" || v == "local" || v == "remote" {
			continue
		}
		if !accessTokRe.MatchString(v) {
			errs = append(errs, "'"+v+"' is not recognised for "+strings.ToUpper(k)+". Use 'local', 'remote' or a host/IP.")
		}
	}
	if m := get("macaddr"); m == "" {
	} else if !macRe.MatchString(m) {
		errs = append(errs, "'"+m+"' is not a valid MAC address for macaddr.")
	}
	// sound_card_param_check: card whitelist + duplex mode whitelist.
	errs = append(errs, checkEnum(get("sound_card"),
		"Requested sound card '%s' is not recognised.",
		"ac97", "es1370", "ich9-intel-hda", "intel-hda", "sb16",
		"usb-audio", "virtio-sound-pci", "none")...)
	errs = append(errs, checkEnum(get("sound_duplex"),
		"Requested sound duplex '%s' is not recognised.",
		"hda-duplex", "hda-micro", "hda-output")...)
	return errs
}

// checkDims: width/height pairing, numeric and 1..16384 range checks.
func checkDims(w, h string) []string {
	var errs []string
	if w != "" && h == "" {
		errs = append(errs, "'--width "+w+"' requires '--height'.")
	}
	if h != "" && w == "" {
		errs = append(errs, "'--height "+h+"' requires '--width'.")
	}
	if w != "" && !digits(w) {
		errs = append(errs, "--width must be a number!")
	}
	if h != "" && !digits(h) {
		errs = append(errs, "--height must be a number!")
	}
	for k, v := range map[string]string{"width": w, "height": h} {
		if v != "" && digits(v) {
			if n, _ := strconv.Atoi(v); n < 1 || n > 16384 {
				errs = append(errs, "--"+k+" must be between 1 and 16384.")
			}
		}
	}
	return errs
}

// checkEnum: value must be empty or in the whitelist.
func checkEnum(v, format string, allowed ...string) []string {
	if v == "" {
		return nil
	}
	for _, a := range allowed {
		if v == a {
			return nil
		}
	}
	return []string{fmt.Sprintf(format, v)}
}

var accessTokRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
var macRe = regexp.MustCompile(`^([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}$`)

func digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// DataFile resolves a packaged/dev-tree data file (e.g. catalog/data/
// catalog.json) for every layout: dev bin/<entry>, dev tools/<x>/<x>,
// packaged <prefix>/bin and <prefix>/libexec/quickemu — with data under
// either <root>/catalog or <prefix>/share/quickemu.
// QUICKEMU_DATA_DIR overrides the search root.
func DataFile(rel ...string) string {
	if p := os.Getenv("QUICKEMU_DATA_DIR"); p != "" {
		return filepath.Join(append([]string{p}, rel...)...)
	}
	exe, err := selfExe()
	if err != nil {
		return filepath.Join(rel...)
	}
	dir := filepath.Dir(resolveExecutable(exe))
	base := dir
	for up := 0; up <= 3; up++ {
		for _, pre := range []string{base, filepath.Join(base, "share", "quickemu")} {
			p := filepath.Join(append([]string{pre}, rel...)...)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		base = filepath.Dir(base)
	}
	// Old dev-tree guess so error messages stay sensible.
	return filepath.Join(append([]string{
		filepath.Dir(filepath.Dir(filepath.Dir(exe)))}, rel...)...)
}

// EventsMaxBytes: QE_EVENTS_MAX_BYTES parity — the events file rotates
// to <file>.1 once it reaches the limit (default 1MiB, one generation).
func EventsMaxBytes() int64 {
	max := int64(1048576)
	if v := os.Getenv("QE_EVENTS_MAX_BYTES"); v != "" {
		fmt.Sscan(v, &max)
	}
	return max
}

// AppendEvent: qe_event parity — append one JSONL record to
// <vmdir>/<vm>.events.jsonl (seq continues the last line, ts is UTC,
// pid is null when <=0, data is embedded raw JSON or null). The file
// rotates at the byte cap first. Best-effort: every failure is
// silent, like Bash's `>>"${F}" 2>/dev/null || true`.
func AppendEvent(vmdir, vm string, pid int, typ, data string) {
	if vmdir == "" {
		return
	}
	f := filepath.Join(vmdir, vm+".events.jsonl")
	if st, err := os.Stat(f); err == nil && st.Size() >= EventsMaxBytes() {
		os.Rename(f, f+".1")
	}
	seq := 1
	missingNL := false
	if b, err := os.ReadFile(f); err == nil {
		missingNL = len(b) > 0 && b[len(b)-1] != '\n'
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		// Scan backwards for the last parseable seq: a truncated or
		// glued tail line must not reset the sequence to 1.
		for i := len(lines) - 1; i >= 0; i-- {
			var last struct {
				Seq int `json:"seq"`
			}
			if json.Unmarshal([]byte(lines[i]), &last) == nil && last.Seq > 0 {
				seq = last.Seq + 1
				break
			}
		}
	}
	var pidv any
	if pid > 0 {
		pidv = pid
	}
	if data == "" {
		data = "null"
	}
	b, _ := json.Marshal(map[string]any{
		"seq": seq, "ts": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"event": typ, "vm": vm, "pid": pidv,
		"data": json.RawMessage(data)})
	fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer fh.Close()
	// A tail left mid-write has no trailing newline — start our record
	// on a fresh line or the two glue into one invalid hybrid line.
	if missingNL {
		fmt.Fprint(fh, "\n")
	}
	fmt.Fprintln(fh, string(b))
}
