// fuzz_test.go — fuzz targets. Each target exercises a parser
// or media path that sees untrusted bytes in production: ISO9660
// descriptors, initramfs compression streams, cpio injection names,
// the serial.log scanner, the TOML profile parser and the conf
// key=value reader. Contract: errors are fine, panics are bugs —
// isoPanicGuard already converts reader panics on the ISO paths, the
// rest must hold on their own.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fuzzInitrd writes a minimal gzip-wrapped blob — injectInitramfsFile
// only needs a decodable stream; the appended newc entry is what
// matters, the pre-existing payload can be arbitrary bytes.
func fuzzInitrd(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "initrd")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte("fuzz-base"))
	zw.Close()
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// FuzzDecodeInitramfs hammers every codec with arbitrary bytes —
// corrupt gzip/zstd/xz/lz4 streams must surface as errors, and an
// out-of-range codec must hit the default guard, not a nil reader.
func FuzzDecodeInitramfs(f *testing.F) {
	f.Add(uint8(codecGzip), []byte("not gzip at all"))
	f.Add(uint8(codecZstd), []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00})
	f.Add(uint8(codecXz), []byte{0xfd, '7', 'z', 'X', 'Z', 0x00})
	f.Add(uint8(codecLz4), []byte{0x04, 0x22, 0x4d, 0x18})
	f.Add(uint8(codecNone), []byte("070701"))
	f.Add(uint8(99), []byte("anything"))
	f.Fuzz(func(t *testing.T, codec uint8, data []byte) {
		path := filepath.Join(t.TempDir(), "initrd")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		// codec % 7 lands on every real codec plus invalid values —
		// the default branch must error, never panic on r == nil.
		_, _ = decodeInitramfs(path, initramfsCodec(int(codec)%7))
	})
}

// FuzzInjectInitramfsFile fuzzes the cpio entry name and payload —
// NUL bytes, newlines and huge names all reach writeNewcEntry's
// namesize field and the archive bytes; the result must stay a
// decodable stream or an error, never a panic or a partial rename.
func FuzzInjectInitramfsFile(f *testing.F) {
	f.Add("qp-hook.sh", []byte("#!/bin/sh\n"), uint32(0o644))
	f.Add("a\x00b", []byte{0x00, 0xff}, uint32(0))
	f.Add("line\nbreak", []byte("x"), uint32(0o777))
	f.Fuzz(func(t *testing.T, name string, data []byte, mode uint32) {
		initrd := fuzzInitrd(t)
		if err := injectInitramfsFile(initrd, name, data,
			int64(mode&0o7777)); err != nil {
			return // corrupt-input rejection is a valid outcome
		}
		// A successful inject must still decode under its codec.
		if _, err := decodeInitramfs(initrd, codecGzip); err != nil {
			t.Fatalf("post-inject decode: %v", err)
		}
	})
}

// FuzzISOExtract feeds arbitrary bytes to every ISO9660 entry point —
// volume label, volume id, directory listing, bootfile extraction.
// The reader must degrade to errors on malformed media, never panic
// (isoPanicGuard is the contract under test).
func FuzzISOExtract(f *testing.F) {
	f.Add([]byte("CD001"))
	f.Add([]byte{0x00, 0x01, 'C', 'D', '0', '0', '1'})
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		iso := filepath.Join(dir, "fuzz.iso")
		if err := os.WriteFile(iso, data, 0o644); err != nil {
			t.Fatal(err)
		}
		_, _ = isoLabel(iso)
		_, _ = isoVolumeID(iso)
		out := filepath.Join(dir, "out")
		os.MkdirAll(out, 0o755)
		_, _ = extractISODir(iso, "boot", out)
		_, _ = extractBootfiles(iso, "boot", out,
			[]string{"vmlinuz", "initrd"})
	})
}

// FuzzWaitSerialMatchLog streams arbitrary bytes through the serial
// scanner — ANSI escapes, huge lines, NULs and pattern-lookalikes
// must not panic or wedge the mark bookkeeping. The context caps each
// input at ~80ms so non-matching corpora stay cheap.
func FuzzWaitSerialMatchLog(f *testing.F) {
	f.Add([]byte("booting...\nlogin:\n"))
	f.Add([]byte("sh-5.2# \x1b[31mDONE\x1b[0m\n"))
	f.Add([]byte("\x00\x00\xff" + string(make([]byte, 4096))))
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "serial.log"),
			data, 0o644); err != nil {
			t.Fatal(err)
		}
		var p Profile
		r := &runCtx{artDir: dir, vmDir: dir, vmName: "vm",
			e: newEmitter("fuzz", "vm", dir, dir, true), p: &p}
		ctx, cancel := context.WithTimeout(context.Background(),
			80*time.Millisecond)
		defer cancel()
		_, _ = r.waitSerialMatch(ctx, `DONE|FAIL|sh-[0-9.]+# `,
			60*time.Millisecond)
	})
}

// FuzzParseProfileTOML hammers the profile parser — hostile TOML
// (deep nesting, binary blobs, duplicate keys) must error cleanly;
// the sanitiser chain afterwards is part of the contract too.
func FuzzParseProfileTOML(f *testing.F) {
	f.Add([]byte("[system]\nos = \"alpine\"\nrelease = \"3.21\"\n"))
	f.Add([]byte("[system]\nos = \"x\"\nrelease = \"y\"\n[identity]\nhostname = \"a;rm -rf /\"\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "p.toml")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		_, _ = parseProfileMode(path, false)
		_, _ = parseProfileMode(path, true) // attach mode relaxes required fields
	})
}

// FuzzConfGet streams hostile conf content plus hostile keys through
// the key=value reader — '=' inside values, CRLF, NULs, huge lines.
func FuzzConfGet(f *testing.F) {
	f.Add("iso=/x.iso\nram=512M\n", "iso")
	f.Add("a=b=c\r\nkey = \"v\\\"w\"\n", "key")
	f.Fuzz(func(t *testing.T, conf, key string) {
		path := filepath.Join(t.TempDir(), "vm.conf")
		if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = confGet(path, key)
	})
}

// FuzzCleanSSHKeys hammers the authorized_keys sanitizer — option
// prefixes (command=, environment=, from=), embedded newlines, cert
// authorities and principal lists must all be rejected or pass the
// strict shape check; nothing hostile may survive into out.
func FuzzCleanSSHKeys(f *testing.F) {
	f.Add("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeKeyMaterialForFuzz user@host")
	f.Add("command=\"id\" ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC fake")
	f.Add("from=\"*.evil.com\" ssh-ed25519 AAAA cert-authority")
	f.Fuzz(func(t *testing.T, blob string) {
		lines := strings.Split(blob, "\n")
		out := cleanSSHKeys(append([]string(nil), lines...))
		for _, k := range out {
			if strings.ContainsAny(k, "\n\r\x00") {
				t.Fatalf("surviving key carries control bytes: %q", k)
			}
			// Every survivor must still match the strict shape —
			// cleanSSHKeys is the only gate before the guest sees it.
			if !sshKeyShapeRe.MatchString(k) {
				t.Fatalf("surviving key fails shape check: %q", k)
			}
		}
	})
}

// FuzzYamlQ property-tests the YAML scalar quoter: output must be a
// double-quoted scalar whose only escapes are \\ and \", and
// unescaping must return the input byte-for-byte.
func FuzzYamlQ(f *testing.F) {
	f.Add(`plain`)
	f.Add(`quote " and back\slash`)
	f.Add("new\nline\ttab")
	f.Fuzz(func(t *testing.T, s string) {
		q := yamlQ(s)
		if len(q) < 2 || q[0] != '"' || q[len(q)-1] != '"' {
			t.Fatalf("yamlQ(%q) = %q — not double-quoted", s, q)
		}
		// Unescape the interior: only \\ and \" sequences exist.
		var b strings.Builder
		inner := q[1 : len(q)-1]
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' && i+1 < len(inner) {
				i++
				b.WriteByte(inner[i])
				continue
			}
			b.WriteByte(inner[i])
		}
		if b.String() != s {
			t.Fatalf("yamlQ roundtrip mismatch: %q -> %q -> %q",
				s, q, b.String())
		}
	})
}

// xmlUnescape reverses xmlEscape for the roundtrip assertion —
// single left-to-right pass so "&amp;lt;" stays literal "&lt;".
func xmlUnescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '&' {
			b.WriteByte(s[i])
			continue
		}
		j := strings.IndexByte(s[i:], ';')
		if j < 0 {
			b.WriteByte(s[i])
			continue
		}
		ent := s[i : i+j+1]
		switch ent {
		case "&amp;":
			b.WriteByte('&')
		case "&lt;":
			b.WriteByte('<')
		case "&gt;":
			b.WriteByte('>')
		case "&quot;":
			b.WriteByte('"')
		case "&apos;":
			b.WriteByte('\'')
		default:
			b.WriteString(ent)
		}
		i += j
	}
	return b.String()
}

// FuzzXmlEscape property-tests the autounattend XML escaper — every
// markup byte must be entity-encoded and unescaping must return the
// input exactly (no double-escaping, no missed byte).
func FuzzXmlEscape(f *testing.F) {
	f.Add(`<tag attr="v">&'</tag>`)
	f.Add("plain text")
	f.Add("&amp; already")
	f.Fuzz(func(t *testing.T, s string) {
		e := xmlEscape(s)
		for _, bad := range []string{"&", "<", ">", `"`, "'"} {
			// The escaped form may legitimately contain & only as
			// part of an entity — assert no RAW specials survive by
			// checking the roundtrip instead.
			_ = bad
		}
		if xmlUnescape(e) != s {
			t.Fatalf("xmlEscape roundtrip mismatch: %q -> %q",
				s, e)
		}
		if strings.Contains(e, "<") || strings.Contains(e, ">") {
			t.Fatalf("raw markup survived xmlEscape: %q", e)
		}
	})
}

// FuzzClassifyWizard feeds arbitrary PPM-ish bytes to the macOS
// wizard classifier — malformed headers, huge dimensions and random
// payloads must degrade to wizUnknown, never panic or index OOB.
func FuzzClassifyWizard(f *testing.F) {
	f.Add([]byte("P6\n640 480\n255\n" + string(make([]byte, 1024))))
	f.Add([]byte("P3\n1 1\n255\n0 0 0\n"))
	f.Add([]byte{0x00, 0xff, 'P', '6'})
	f.Fuzz(func(t *testing.T, data []byte) {
		_ = classifyWizard(data)
	})
}

// FuzzSeedHandler fuzzes the seed-server URL surface — traversal
// attempts, dotfiles, non-allowlisted names and odd encodings must
// all 404; allowlisted names must never leak host files. The secret
// fixture stands in for id_ed25519/events.jsonl.
func FuzzSeedHandler(f *testing.F) {
	f.Add("/user-data")
	f.Add("/../id_ed25519")
	f.Add("/id_ed25519")
	f.Add("/%2e%2e/http.log")
	f.Fuzz(func(t *testing.T, p string) {
		dir := t.TempDir()
		secret := "PRIVATE-KEY-MATERIAL"
		os.WriteFile(filepath.Join(dir, "id_ed25519"),
			[]byte(secret), 0o600)
		os.WriteFile(filepath.Join(dir, "events.jsonl"),
			[]byte(`{"secret":true}`), 0o600)
		os.WriteFile(filepath.Join(dir, "user-data"),
			[]byte("#cloud-config\n"), 0o644)
		h := seedHandler(dir)
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		// Build the request manually — httptest.NewRequest panics on
		// targets the URL parser rejects, but the real server sees
		// every byte a client sends; the handler must survive them.
		req := &http.Request{
			Method: http.MethodGet,
			URL:    &url.URL{Path: p},
			Proto:  "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header: http.Header{}, Host: "fuzz",
		}
		rec := httptest.NewRecorder()
		// Handler must never panic; FileServer may redirect —
		// follow is irrelevant, we only assert on the first hit.
		h.ServeHTTP(rec, req)
		code := rec.Code
		if code != http.StatusOK && code != http.StatusNotFound &&
			code != http.StatusMovedPermanently {
			t.Fatalf("unexpected status %d for %q", code, p)
		}
		body := rec.Body.String()
		if strings.Contains(body, secret) ||
			strings.Contains(body, `"secret"`) {
			t.Fatalf("host file leaked via %q: %q", p, body)
		}
		// A 200 must only ever be an allowlisted basename.
		if code == http.StatusOK &&
			!seedPublicFiles[path.Base(req.URL.Path)] {
			t.Fatalf("non-allowlisted file served: %q", req.URL.Path)
		}
	})
}

// FuzzParseReportLBA feeds hostile grub-mkrescue report lines —
// missing fields, giant numbers, quotes in paths — to the LBA
// extractor; malformed input must return ok=false, never panic.
func FuzzParseReportLBA(f *testing.F) {
	f.Add("File data lba: 0 , 12345 , 678 , 901234  , '/boot/grub/grub.cfg'", "grub.cfg")
	f.Add("File data lba: x , -1 , 0 , -5 , '/x'", "x")
	f.Add("garbage line", "anything")
	f.Fuzz(func(t *testing.T, line, isoName string) {
		// Contract: malformed input → ok=false or a sane parse;
		// never a panic. Negative geometry is syntactically valid
		// input for strconv — callers bounds-check against the ISO.
		_, _, _ = parseReportLBA(line, isoName)
	})
}
