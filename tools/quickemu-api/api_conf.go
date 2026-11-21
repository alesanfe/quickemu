package main

import (
	"os"
	"path/filepath"
	"strings"
)

// api_conf.go: conf access — the safe-key allowlist, secret-shape
// scrubbing and the ports registry read.

// ---------- conf / ports ----------

// confMap parses the VM's .conf key="value" lines (quotes stripped —
// same surface confGet uses).
func confMap(dir, name string) map[string]string {
	out := map[string]string{}
	conf := vmConfFor(dir, name)
	if conf == "" {
		return out
	}
	b, err := os.ReadFile(conf)
	if err != nil {
		return out
	}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		kv := strings.SplitN(l, "=", 2)
		if len(kv) != 2 {
			continue
		}
		out[strings.TrimSpace(kv[0])] = strings.Trim(strings.TrimSpace(kv[1]), `"'`)
	}
	return out
}

// confSafeKeys: the allowlist exposed by GET /v1/vm/<n>. Anything
// carrying host command-lines or secrets-shaped values (extra_args,
// passwords, tokens) is excluded — conf contents are user data.
var confSafeKeys = map[string]bool{
	"guest_os": true, "arch": true, "ram": true, "cpu_cores": true,
	"disk_img": true, "disk_format": true, "iso": true, "img": true,
	"display": true, "network": true, "port_forwards": true,
	"ssh_port": true, "spice_port": true, "public_dir": true,
	"macaddr": true, "tpm": true, "efi": true, "secure_boot": true,
	"boot": true, "video": true, "sound_card": true, "sound_duplex": true,
	"mouse": true, "keyboard": true, "keyboard_layout": true,
	"monitor": true, "serial": true, "viewer": true, "fullscreen": true,
	"snapshot": true, "qga": true, "nested": true, "pxe": true,
	"iothreads": true, "mq": true, "watchdog": true,
	"watchdog_action": true, "vsock": true, "cpu_pinning": true,
	"gl": true, "usb_redir": true, "access": true, "ssh_access": true,
	"braille": true, "width": true, "height": true, "tags": true,
	"catalog_tags": true,
	"group":        true, "floppy": true, "fixed_iso": true,
	"monitor_telnet_host": true, "monitor_telnet_port": true,
	"serial_telnet_host": true, "serial_telnet_port": true,
}

// confSecretShape: keys whose name smells like a secret never surface
// even if a future conf knob uses them.
func confSecretShape(k string) bool {
	k = strings.ToLower(k)
	for _, bad := range []string{"pass", "secret", "token", "key", "cred"} {
		if strings.Contains(k, bad) {
			return true
		}
	}
	return false
}

func confSafe(dir, name string) map[string]string {
	out := map[string]string{}
	for k, v := range confMap(dir, name) {
		if confSafeKeys[k] && !confSecretShape(k) {
			out[k] = v
		}
	}
	return out
}

// readPorts parses <vmdir>/<vm>.ports — "name,port,host" records the
// launcher appends in run mode (the "unix,<path>" records carry a
// socket path in the port column and are reported as-is).
func readPorts(dir, name string) []map[string]any {
	out := []map[string]any{}
	b, err := os.ReadFile(filepath.Join(dir, name+".ports"))
	if err != nil {
		return out
	}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.SplitN(l, ",", 3)
		if len(f) == 0 || f[0] == "" {
			continue
		}
		rec := map[string]any{"name": f[0]}
		if len(f) > 1 {
			rec["port"] = f[1]
		}
		if len(f) > 2 {
			rec["host"] = f[2]
		}
		out = append(out, rec)
	}
	return out
}
