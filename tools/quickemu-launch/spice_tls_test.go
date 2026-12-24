package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Records the argv of every execCommand call and fakes success.
func stubExec(t *testing.T) *[][]string {
	t.Helper()
	var calls [][]string
	old := execCommand
	execCommand = func(name string, a ...string) *exec.Cmd {
		calls = append(calls, append([]string{name}, a...))
		return exec.Command("true")
	}
	t.Cleanup(func() { execCommand = old })
	return &calls
}

func TestSpiceTLSSuffixEmitsX509Dir(t *testing.T) {
	dir := t.TempDir()
	calls := stubExec(t)
	opts, ca := spiceTLSSuffix(
		Conf{"spice_tls": "on", "_run": "1"}, dir, "vm1")
	if !strings.Contains(opts, "x509-dir=") {
		t.Fatalf("TLS opts missing x509-dir: %q", opts)
	}
	for _, ch := range []string{"main", "display", "inputs", "cursor",
		"playback", "record", "smartcard", "usbredir"} {
		if !strings.Contains(opts, "tls-channel="+ch) {
			t.Fatalf("tls-channel=%s missing: %q", ch, opts)
		}
	}
	if !strings.HasSuffix(ca, filepath.Join("tls", "ca-cert.pem")) {
		t.Fatalf("ca hint path: %q", ca)
	}
	// Three openssl invocations: CA self-sign, server CSR, sign.
	if len(*calls) != 3 {
		t.Fatalf("expected 3 openssl calls, got %v", *calls)
	}
	for i, want := range []string{"req", "req", "x509"} {
		if (*calls)[i][1] != want {
			t.Fatalf("call %d: %v", i, (*calls)[i])
		}
	}
	// Hostile VM name must not leak raw into -subj.
	calls2 := stubExec(t)
	ensureSpiceTLS(t.TempDir(), `vm,hostfwd=x /O=evil`)
	for _, c := range *calls2 {
		for _, a := range c {
			if strings.Contains(a, "/O=evil") {
				t.Fatalf("unsanitised CN: %v", c)
			}
		}
	}
}

func TestSpiceTLSKeepsExistingMaterial(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{
		"ca-cert.pem", "server-cert.pem", "server-key.pem",
	} {
		os.WriteFile(filepath.Join(dir, f), []byte("PEM"), 0o600)
	}
	calls := stubExec(t)
	if err := ensureSpiceTLS(dir, "vm"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 {
		t.Fatalf("complete material must skip openssl: %v", *calls)
	}
}

func TestSpiceTLSPlanModeDoesNotWriteMaterial(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl absent")
	}
	dir := t.TempDir()
	calls := stubExec(t)
	opts, _ := spiceTLSSuffix(
		Conf{"spice_tls": "on", "_run": ""}, dir, "vm-plan")
	if !strings.Contains(opts, "x509-dir=") {
		t.Fatalf("plan TLS opts missing x509-dir: %q", opts)
	}
	if len(*calls) != 0 {
		t.Fatalf("plan mode must not run openssl: %v", *calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "tls")); !os.IsNotExist(err) {
		t.Fatalf("plan mode wrote TLS material under %s", dir)
	}
}

func TestSpiceArgsTLSOnlyOnTCP(t *testing.T) {
	dir := t.TempDir()
	calls := stubExec(t)
	// Remote access → x509-dir + tls-channel in the -spice string.
	sp := spiceArgs(Conf{
		"display": "spice", "access": "remote", "spice_tls": "on",
		"_vmdir": dir, "_vmname": "vm", "_run": "1",
	}, dir, "vm", "linux")
	found := false
	for i, tok := range sp {
		if tok == "-spice" && i+1 < len(sp) {
			found = strings.Contains(sp[i+1], "x509-dir=") &&
				strings.Contains(sp[i+1], "tls-channel=main")
		}
	}
	if !found {
		t.Fatalf("remote spice_tls must emit x509-dir+tls-channel: %v", sp)
	}
	if len(*calls) != 3 {
		t.Fatalf("openssl should run for a fresh tls dir: %v", *calls)
	}
	// Local unix socket → no TLS material, no openssl calls.
	*calls = nil
	sp = spiceArgs(Conf{
		"display": "spice", "access": "local", "spice_tls": "on",
		"_vmdir": dir, "_vmname": "vm",
	}, dir, "vm", "linux")
	for i, tok := range sp {
		if tok == "-spice" && i+1 < len(sp) && strings.Contains(sp[i+1], "x509-dir") {
			t.Fatalf("unix socket must not get x509-dir: %v", sp)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("unix socket must not run openssl: %v", *calls)
	}
}

// Real openssl round-trip: the generated material is a valid CA +
// server cert pair verifiable by openssl itself.
func TestEnsureSpiceTLSReal(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl absent")
	}
	dir := filepath.Join(t.TempDir(), "tls")
	if err := ensureSpiceTLS(dir, "vm-real"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		"ca-cert.pem", "server-cert.pem", "server-key.pem",
	} {
		st, err := os.Stat(filepath.Join(dir, f))
		if err != nil || st.Size() == 0 {
			t.Fatalf("missing %s", f)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, "server-key.pem")); st.Mode().Perm() != 0o600 {
		t.Fatalf("server key must be 0600: %v", st.Mode())
	}
	out, err := exec.Command("openssl", "verify",
		"-CAfile", filepath.Join(dir, "ca-cert.pem"),
		filepath.Join(dir, "server-cert.pem")).CombinedOutput()
	if err != nil {
		t.Fatalf("cert chain does not verify: %v %s", err, out)
	}
}
