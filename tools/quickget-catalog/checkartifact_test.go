package main

// checkartifact_test.go — ART-001 staged --check semantics: the
// artifact stage must distinguish "URL answers 200" from "URL serves
// recognizable image bytes", and unrecognized formats must NOT be
// inflated to artifact-verified.

import (
	"encoding/json"
	"strings"
	"testing"
)

func stubFetchRange(t *testing.T, fn func(string, int64, int64) ([]byte, error)) {
	t.Helper()
	old := fetchRange
	fetchRange = fn
	t.Cleanup(func() { fetchRange = old })
}

func isoHeadFixture() []byte {
	// 64 KiB buffer with a valid PVD signature at sector 16.
	b := make([]byte, 65536)
	b[32768] = 0x01
	copy(b[32769:32774], "CD001")
	return b
}

func TestArtifactKind(t *testing.T) {
	cases := []struct {
		name string
		buf  []byte
		want string
	}{
		{"iso9660", isoHeadFixture(), "iso9660"},
		{"qcow2", append([]byte("QFI\xfb"), make([]byte, 100)...), "qcow2"},
		{"zip", append([]byte("PK\x03\x04"), make([]byte, 100)...), "zip"},
		{"gzip", append([]byte{0x1f, 0x8b, 0x08}, make([]byte, 100)...), "gzip"},
		{"xz", append([]byte("\xfd7zXZ\x00"), make([]byte, 100)...), "xz"},
		{"zstd", append([]byte("\x28\xb5\x2f\xfd"), make([]byte, 100)...), "zstd"},
		{"deb", append([]byte("!<arch>\n"), make([]byte, 100)...), "deb"},
		{"html", []byte("<html><body>404</body></html>"), ""},
		{"short", []byte("PK"), ""},
		{"empty", nil, ""},
		// ISO magic at wrong offset must not classify.
		{"iso-wrong-offset", func() []byte {
			b := make([]byte, 65536)
			b[100] = 0x01
			copy(b[101:106], "CD001")
			return b
		}(), ""},
	}
	for _, c := range cases {
		if got := artifactKind(c.buf); got != c.want {
			t.Errorf("%s: artifactKind = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestProbeCheckArtifactLevels(t *testing.T) {
	cat := probeFixture(t)
	stubWebCheck(t, func(string) bool { return true })

	// ISO magic → artifact level.
	stubFetchRange(t, func(string, int64, int64) ([]byte, error) {
		return isoHeadFixture(), nil
	})
	out, ok := probeCheckArtifact(cat, probeArgs("alpine", "3.19", "", "amd64"))
	if !ok || out.Level != "artifact" || out.Artifact != "iso9660" {
		t.Fatalf("artifact = %+v ok=%v", out, ok)
	}

	// Reachable but unrecognized (HTML/error page) → stays reachable.
	stubFetchRange(t, func(string, int64, int64) ([]byte, error) {
		return []byte("<html>mirror listing</html>"), nil
	})
	out, _ = probeCheckArtifact(cat, probeArgs("alpine", "3.19", "", "amd64"))
	if out.Level != "reachable" || out.Artifact != "" {
		t.Fatalf("unrecognized inflated: %+v", out)
	}

	// Range fetch fails → reachable, not artifact.
	stubFetchRange(t, func(string, int64, int64) ([]byte, error) {
		return nil, errStub
	})
	out, _ = probeCheckArtifact(cat, probeArgs("alpine", "3.19", "", "amd64"))
	if out.Level != "reachable" {
		t.Fatalf("fetch error level = %+v", out)
	}

	// Unreachable → discovered, artifact stage never runs.
	stubWebCheck(t, func(string) bool { return false })
	called := false
	stubFetchRange(t, func(string, int64, int64) ([]byte, error) {
		called = true
		return nil, nil
	})
	out, _ = probeCheckArtifact(cat, probeArgs("alpine", "3.19", "", "amd64"))
	if out.Status != "fail" || out.Level != "discovered" || called {
		t.Fatalf("unreachable = %+v fetchCalled=%v", out, called)
	}
}

var errStub = errString("stub fetch error")

type errString string

func (e errString) Error() string { return string(e) }

// udfHTTPFixture is a synthetic image serving both probe stages: a
// PVD head at offset 0 and a valid UDF anchor+VDS chain at sector
// 256 — mirroring bridge media like the Windows Server ISO.
func udfHTTPFixture() []byte {
	img := make([]byte, 600*2048)
	img[32768] = 0x01
	copy(img[32769:32774], "CD001")
	a := img[256*2048:]
	// Anchor: tag id 2, version 2; main VDS {len, loc} = {6*2048, 257}.
	a[0], a[1], a[2] = 0x02, 0x00, 0x02
	put32 := func(off int, v uint32) {
		a[off] = byte(v)
		a[off+1] = byte(v >> 8)
		a[off+2] = byte(v >> 16)
		a[off+3] = byte(v >> 24)
	}
	put32(16, 6*2048)
	put32(20, 257)
	for i, tag := range []uint16{1, 6, 5, 7, 4, 8} {
		h := img[(257+int64(i))*2048:]
		h[0] = byte(tag)
		h[2] = 0x02
	}
	return img
}

func TestProbeCheckArtifactUDFRelabel(t *testing.T) {
	cat := probeFixture(t)
	stubWebCheck(t, func(string) bool { return true })
	img := udfHTTPFixture()
	stubFetchRange(t, func(_ string, s, e int64) ([]byte, error) {
		if s < 0 || e >= int64(len(img)) {
			return nil, errStub
		}
		return img[s : e+1], nil
	})
	out, ok := probeCheckArtifact(cat, probeArgs("alpine", "3.19", "", "amd64"))
	if !ok || out.Level != "artifact" || out.Artifact != "udf" {
		t.Fatalf("bridge media must relabel to udf: %+v ok=%v", out, ok)
	}
}

func TestProbeCheckLevelReachable(t *testing.T) {
	cat := probeFixture(t)
	stubWebCheck(t, func(string) bool { return true })
	out, _ := probeCheck(cat, probeArgs("alpine", "3.19", "", "amd64"))
	if out.Level != "reachable" {
		t.Fatalf("reachable level = %+v", out)
	}
	// JSON consumers see the level field.
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `"level":"reachable"`) {
		t.Fatalf("level missing from JSON: %s", b)
	}
}
