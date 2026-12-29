// ssh.go: guest access over the forwarded SSH port. Keys are
// ephemeral per run — a throwaway ed25519 pair injected through the
// seed, never written anywhere but the artifacts dir, and host-key
// verification is skipped because the VM's identity is by definition
// brand new on every run.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// keypair is an ephemeral identity generated per run: ed25519 is the
// primary, an RSA-3072 fallback rides alongside because guests whose
// sshd predates ed25519 (CirrOS ≤0.4 dropbear, EL6-era openssh) can
// never complete pubkey auth — the dial offers both signers and the
// guest's authorized_keys carries both lines.
type keypair struct {
	pub      string // authorized_keys lines (ed25519 + rsa)
	signer   ssh.Signer
	signers  []ssh.Signer // offered in order: ed25519 first, rsa fallback
	privPath string       // saved under the run artifacts for manual access
}

// pubLines splits pub into its individual authorized_keys lines —
// the blob is concatenated MarshalAuthorizedKey output, one line
// per key. Answer-file renderers treat keys []string as one
// element per line: a two-line element embedded mid-line corrupts
// the generated config (a stray "ssh-rsa AAAA…" line in a d-i
// preseed made debconf abort late_command in a loop).
func (k *keypair) pubLines() []string {
	var out []string
	for _, l := range strings.Split(k.pub, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// genKeypair seams — vars so tests can inject the crypto failures
// that real ed25519/ssh libraries almost never produce.
var (
	genEd25519Key   = ed25519.GenerateKey
	genRSAKey       = rsa.GenerateKey
	newSSHPublicKey = ssh.NewPublicKey
	newSSHSigner    = ssh.NewSignerFromKey
)

func genKeypair(artDir string) (*keypair, error) {
	pk, sk, err := genEd25519Key(rand.Reader)
	if err != nil {
		return nil, err
	}
	edPub, err := newSSHPublicKey(pk)
	if err != nil {
		return nil, err
	}
	signer, err := newSSHSigner(sk)
	if err != nil {
		return nil, err
	}
	k := &keypair{
		pub:     string(ssh.MarshalAuthorizedKey(edPub)),
		signer:  signer,
		signers: []ssh.Signer{signer},
	}
	// RSA fallback: ssh-rsa is the one key type every sshd since
	// ~2004 accepts. Generation failure degrades to ed25519-only
	// (the common case) rather than killing the run.
	if rsk, err := genRSAKey(rand.Reader, 3072); err == nil {
		if rsaPub, err := newSSHPublicKey(&rsk.PublicKey); err == nil {
			rsaPubLine := string(ssh.MarshalAuthorizedKey(rsaPub))
			if rSigner, err := newSSHSigner(rsk); err == nil {
				k.pub += rsaPubLine
				k.signers = append(k.signers, rSigner)
			}
			if artDir != "" {
				if block, err := ssh.MarshalPrivateKey(rsk, ""); err == nil {
					p := filepath.Join(artDir, "id_rsa")
					_ = os.WriteFile(p, pem.EncodeToMemory(block), 0o600)
					_ = os.WriteFile(p+".pub", []byte(rsaPubLine), 0o644)
				}
			}
		}
	}
	if artDir != "" {
		block, err := ssh.MarshalPrivateKey(sk, "")
		if err == nil {
			k.privPath = filepath.Join(artDir, "id_ed25519")
			_ = os.WriteFile(k.privPath, pem.EncodeToMemory(block), 0o600)
			// Only the ed25519 line belongs next to id_ed25519 — the
			// full blob (with the rsa line) is served to guests via
			// authorized_keys contexts, not under this name.
			_ = os.WriteFile(k.privPath+".pub",
				[]byte(k.pubLines()[0]+"\n"), 0o644)
		}
	}
	return k, nil
}

// pubKeyBlob returns just the base64 blob of an authorized_keys
// line — config systems that store type/key separately (VyOS
// public-keys <id> key/type) reject the full "type blob" string.
func pubKeyBlob(pub string) string {
	f := strings.Fields(pub)
	if len(f) >= 2 {
		return f[1]
	}
	return pub
}

// loadKeypair restores a run's identity from its artifacts so a
// resumed run talks SSH with the same key the guest was seeded with.
func loadKeypair(artDir string) (*keypair, error) {
	privPath := filepath.Join(artDir, "id_ed25519")
	priv, err := os.ReadFile(privPath)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		return nil, err
	}
	pub, err := os.ReadFile(privPath + ".pub")
	if err != nil {
		return nil, err
	}
	k := &keypair{pub: string(pub), signer: signer, privPath: privPath,
		signers: []ssh.Signer{signer}}
	// The RSA fallback rides along when the run that wrote these
	// artifacts generated it — pre-fallback runs simply lack id_rsa.
	if rPriv, err := os.ReadFile(filepath.Join(artDir, "id_rsa")); err == nil {
		if rSigner, err := ssh.ParsePrivateKey(rPriv); err == nil {
			k.signers = append(k.signers, rSigner)
		}
	}
	return k, nil
}

// sshDial tries one SSH connection. InsecureIgnoreHostKey is
// deliberate: the guest was created seconds ago and has no prior
// identity to pin against.
func sshDial(port int, user string, signer ssh.Signer) (*ssh.Client, error) {
	return sshDialAuth(port, user, ssh.PublicKeys(signer))
}

// sshDialPassword connects with password auth — used only by providers
// whose golden/pre-imaged guest ships a fixed bootstrap account
// (cocoon/cocoon on the cocoon-macos images) before the run key is
// authorized. It is never the steady-state credential: the bootstrap
// installs the ephemeral key and the rest of the run stays key-only.
func sshDialPassword(port int, user, password string) (*ssh.Client, error) {
	return sshDialAuth(port, user, ssh.Password(password),
		ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = password
			}
			return answers, nil
		}))
}

// sshDialAuth is the shared dial with an explicit auth-method list.
// ClientConfig.Timeout bounds only the TCP connect — NewClientConn's
// handshake carries no deadline of its own (x/crypto v0.46), so a
// peer that accepts and then stays silent (a forwarded port whose
// guest never answers, a tarpit) would block the caller forever.
// The same budget is applied to the handshake via a conn deadline
// and lifted once the mux owns the transport.
func sshDialAuth(port int, user string, methods ...ssh.AuthMethod) (*ssh.Client, error) {
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            methods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	}
	addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(port))
	conn, err := net.DialTimeout("tcp", addr, cfg.Timeout)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(cfg.Timeout))
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(c, chans, reqs), nil
}

// sshExecDefaultTimeout bounds probe-class commands run through
// sshExec. The timeout exists for the wedged-channel case, not the
// slow-command case: era sshds (dropbear 2015/2017 validated against
// cirros 0.4.0) silently drop concurrent channel-open requests, and
// x/crypto waits for the open confirmation forever — an unbounded
// sshExec turned one lost open into a permanently wedged run. Every
// probe caller expects seconds; two minutes is generous slack for a
// loaded guest, and genuinely long operations already pass their own
// explicit deadlines to sshExecDeadline.
const sshExecDefaultTimeout = 2 * time.Minute

// sshExec runs cmd over a fresh session and returns combined output
// and the remote exit status.
func sshExec(c *ssh.Client, cmd string) (string, int, error) {
	return sshExecDeadline(c, cmd, sshExecDefaultTimeout)
}

var errSSHDeadline = errors.New("ssh: command deadline exceeded")

// sshExecDeadline runs cmd like sshExec but abandons the session once
// d elapses — unbounded remote commands must never wedge a run (an
// unprivileged `cloud-init status --wait` spins forever on guests
// keeping /run/cloud-init root-only). The orphaned remote process is
// left to the guest's init.
func sshExecDeadline(c *ssh.Client, cmd string, d time.Duration) (string, int, error) {
	s, err := c.NewSession()
	if err != nil {
		return "", -1, err
	}
	type res struct {
		out string
		rc  int
		err error
	}
	done := make(chan res, 1)
	go func() {
		out, err := s.CombinedOutput(cmd)
		rc := 0
		if err != nil {
			if ee, ok := err.(*ssh.ExitError); ok {
				rc = ee.ExitStatus()
			} else {
				done <- res{string(out), -1, err}
				return
			}
		}
		done <- res{string(out), rc, nil}
	}()
	select {
	case r := <-done:
		s.Close()
		return r.out, r.rc, r.err
	case <-time.After(d):
		s.Close()
		return "", -1, errSSHDeadline
	}
}

// sshExecStdinDeadline feeds script to `sh` on the session's stdin with
// the same deadline semantics as sshExecDeadline. Dropbear-era sshds
// close the connection when the exec-request payload exceeds roughly
// 950 bytes (validated against cirros 0.3.3's busybox-1.20/dropbear
// 2014 build: a 926-byte command completes, a 1052-byte one dies with
// zero output), while stdin data travels in flow-controlled
// channel-data messages with no single-request ceiling — so the
// multi-KB envcheck battery chunks only reach ancient guests this way.
func sshExecStdinDeadline(c *ssh.Client, script string, d time.Duration) (string, int, error) {
	s, err := c.NewSession()
	if err != nil {
		return "", -1, err
	}
	s.Stdin = NewBytesReader([]byte(script))
	type res struct {
		out string
		rc  int
		err error
	}
	done := make(chan res, 1)
	go func() {
		out, err := s.CombinedOutput("sh")
		rc := 0
		if err != nil {
			if ee, ok := err.(*ssh.ExitError); ok {
				rc = ee.ExitStatus()
			} else {
				done <- res{string(out), -1, err}
				return
			}
		}
		done <- res{string(out), rc, nil}
	}()
	select {
	case r := <-done:
		s.Close()
		return r.out, r.rc, r.err
	case <-time.After(d):
		s.Close()
		return "", -1, errSSHDeadline
	}
}

// sshRunStdin runs cmd with content on the session's stdin and returns
// combined output + exit status — the unprivileged counterpart of
// sshWrite for guests where the target path is already writable (e.g.
// staging a script into /tmp before sudo-executing it).
func sshRunStdin(c *ssh.Client, cmd string, content []byte) (string, int, error) {
	s, err := c.NewSession()
	if err != nil {
		return "", -1, err
	}
	defer s.Close()
	s.Stdin = NewBytesReader(content)
	out, err := s.CombinedOutput(cmd)
	rc := 0
	if err != nil {
		if ee, ok := err.(*ssh.ExitError); ok {
			rc = ee.ExitStatus()
		} else {
			return string(out), -1, err
		}
	}
	return string(out), rc, nil
}

// sshWrite drops content at a remote path via stdin (no scp/sftp
// dependency — the guest only needs a shell).
func sshWrite(c *ssh.Client, dest, mode string, content []byte) error {
	s, err := c.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	s.Stdin = NewBytesReader(content)
	return s.Run(fmt.Sprintf(
		"sudo tee %s >/dev/null && sudo chmod %s %s",
		shellQ(dest), shellQ(mode), shellQ(dest)))
}

// sshWriteWin drops content at a remote Windows path via a base64
// PowerShell write — cmd.exe has no tee and SFTP is not guaranteed on
// a fresh OpenSSH.Server install. Mode/owner don't translate to NTFS
// ACLs; the caller logs that they're ignored.
func sshWriteWin(c *ssh.Client, dest string, content []byte) error {
	b64 := base64.StdEncoding.EncodeToString(content)
	out, rc, err := sshExec(c,
		`powershell -NoProfile -Command "[IO.File]::WriteAllBytes('`+psq(dest)+
			`',[Convert]::FromBase64String('`+b64+`'))"`)
	if err != nil {
		return err
	}
	if rc != 0 {
		return fmt.Errorf("rc=%d: %s", rc, tailLines(out, 3))
	}
	return nil
}

// psq escapes a single-quoted PowerShell literal (quotes double).
func psq(s string) string { return strings.ReplaceAll(s, "'", "''") }

// shellQ single-quotes a string for /bin/sh.
func shellQ(s string) string {
	out := "'"
	for _, r := range s {
		if r == '\'' {
			out += `'\''`
		} else {
			out += string(r)
		}
	}
	return out + "'"
}
