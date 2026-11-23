package qelib

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// VerifySignify verifies an OpenBSD-style signify detached signature
// (HP-04 signature grade). File formats:
//
//	pub:  comment lines + base64("Ed" + keynum[8] + pubkey[32])
//	sig:  comment lines + base64("Ed" + keynum[8] + sig[64])
//
// msg is the signed content itself (e.g. the SHA256 checksum file
// bytes), not its hash — signify signs the message directly. Pure
// Go: no signify/minisign binary required.
func VerifySignify(msg, sigFile, pubFile []byte) error {
	pub, pubNum, err := parseSignifyBlob(pubFile, 42, "public key")
	if err != nil {
		return err
	}
	sig, sigNum, err := parseSignifyBlob(sigFile, 74, "signature")
	if err != nil {
		return err
	}
	if pubNum != sigNum {
		return errors.New("signify: keynum mismatch between key and signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
		return errors.New("signify: bad signature")
	}
	return nil
}

// parseSignifyBlob scans the file's base64 lines for the first blob
// of exactly wantLen bytes starting with the "Ed" algorithm magic,
// and returns (payload-after-keynum, keynum, err). Comment lines
// (starting with "untrusted comment:"/"trusted comment:") are skipped
// by the "Ed" prefix check, so no comment parsing is needed.
func parseSignifyBlob(file []byte, wantLen int, what string) ([]byte, [8]byte, error) {
	var keynum [8]byte
	for _, line := range strings.Split(string(file), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(line)
		if err != nil || len(b) != wantLen {
			continue
		}
		if b[0] != 'E' || b[1] != 'd' {
			continue
		}
		copy(keynum[:], b[2:10])
		return b[10:], keynum, nil
	}
	return nil, keynum, fmt.Errorf("signify: no %s blob found", what)
}
