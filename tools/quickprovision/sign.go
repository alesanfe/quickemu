// sign.go — HP-15: optional external artifact signatures.
//
// SHA256SUMS is self-generated integrity: it proves the artifacts are
// the bytes this run wrote, but says nothing about WHO wrote them.
// When the operator configures QE_SIGN_CMD, seal countersigns the
// evidence set with whatever tool they chose (cosign, minisign,
// gpg, openssl, an HSM wrapper — quickprovision stays tool-agnostic).
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// signableArtifacts is the evidence set worth a third-party
// signature — the files a consumer verifies before trusting a run.
// Payload files (answer files, extracted scripts) are already covered
// transitively by SHA256SUMS; missing entries are skipped silently.
var signableArtifacts = []string{
	"manifest.json", "summary.json", "summary.md", "junit.xml",
	"SHA256SUMS", "events.jsonl", "provision-results.json",
	"verify-results.json", "autounattend.xml",
}

// signArtifacts runs QE_SIGN_CMD once per present artifact. The
// template may reference {file} (artifact path) and {dir} (artifact
// directory); both expand to single-quote-escaped paths before the
// command reaches sh -c. Signing is additive evidence: a failing
// signer emits a warning per file unless QE_SIGN_REQUIRED=1, which
// fails the step — a requested signature that silently didn't happen
// is worse than no signature at all.
func (r *runCtx) signArtifacts() error {
	tmpl := os.Getenv("QE_SIGN_CMD")
	if tmpl == "" {
		return nil
	}
	required := os.Getenv("QE_SIGN_REQUIRED") == "1"
	var firstErr error
	for _, name := range signableArtifacts {
		path := filepath.Join(r.artDir, name)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		rendered := strings.NewReplacer(
			"{file}", sq(path),
			"{dir}", sq(r.artDir),
		).Replace(tmpl)
		out, err := exec.Command("sh", "-c", rendered).CombinedOutput()
		if err != nil {
			msg := fmt.Sprintf("sign %s: %v: %s",
				name, err, tailLines(strings.TrimSpace(string(out)), 3))
			if r.e != nil {
				r.e.progress("seal", msg)
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("%s", msg)
			}
			continue
		}
		if r.e != nil {
			r.e.progress("seal", "signed "+name)
		}
	}
	if required && firstErr != nil {
		return fmt.Errorf("artifact signing incomplete: %w", firstErr)
	}
	return nil
}

// sq single-quote-escapes a path for sh -c expansion.
func sq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
