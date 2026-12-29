package main

import (
	"strings"
	"testing"
)

// provider_nocloud_fw_test.go pins the firewall provisioning of the
// pre-imaged-disk path: ubuntu cloud images ship ufw present-but-
// inactive and the envcheck battery treats a managed firewall left
// off as a defect, so first boot must enable it — with ssh allowed
// first, or the seal would sever the admin channel it exists to
// verify. The command-v guard keeps the line inert on images that
// ship no ufw at all.

func TestNoCloudEnablesUfwWithSshFirst(t *testing.T) {
	out := renderNoCloudUserData(&Profile{}, "hash", []string{"ssh-ed25519 AAAA"})
	const line = "command -v ufw >/dev/null 2>&1 && ufw allow ssh && ufw --force enable || true"
	if !strings.Contains(out, line) {
		t.Fatalf("ufw provisioning missing from nocloud user-data:\n%s", out)
	}
	// The ordering inside the one-liner is the lockout guard: allow
	// ssh must execute before --force enable, or a default-deny
	// inbound policy drops the very session verification opens.
	allow := strings.Index(out, "ufw allow ssh")
	enable := strings.Index(out, "ufw --force enable")
	if allow < 0 || enable < 0 || allow > enable {
		t.Fatalf("ssh allow must precede the enable (allow@%d enable@%d)", allow, enable)
	}
	if !strings.Contains(out, "command -v ufw") {
		t.Fatal("ufw provisioning must no-op on images without ufw")
	}
}

func TestNoCloudUfwLineIsYamlSane(t *testing.T) {
	out := renderNoCloudUserData(&Profile{}, "hash", nil)
	// The runcmd item rides as a single-quoted yaml scalar under a
	// runcmd list — the quoting must be present or cloud-init would
	// split the shell operators into yaml structure.
	if !strings.Contains(out, "runcmd:\n") {
		t.Fatalf("runcmd block missing:\n%s", out)
	}
	if !strings.Contains(out, "'command -v ufw") {
		t.Fatal("ufw runcmd item must be a quoted yaml scalar")
	}
}
