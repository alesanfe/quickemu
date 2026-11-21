package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubAppleProbe points httpProbe at canned osrecovery answers: the GET
// root returns a session cookie, the InstallationPayload POST returns
// body — the space-separated field list AppleInfo parses.
func stubAppleProbe(t *testing.T, postBody string, postStatus int) {
	t.Helper()
	old := httpProbe
	httpProbe = &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			return &http.Response{StatusCode: postStatus,
				Body:    io.NopCloser(strings.NewReader(postBody)),
				Header:  make(http.Header),
				Request: r}, nil
		}
		h := make(http.Header)
		h.Set("Set-Cookie", "session=sess-test")
		return &http.Response{StatusCode: 200,
			Body:   io.NopCloser(strings.NewReader("")),
			Header: h, Request: r}, nil
	})}
	t.Cleanup(func() { httpProbe = old })
}

const appleGoodFields = "token123 expires-dmg " +
	"https://oscdn.apple.com/content/downloads/x/BaseSystem.dmg " +
	"expires-chunk https://oscdn.apple.com/content/downloads/x/chunklist"

func TestProbeRecoveryResolvable(t *testing.T) {
	stubAppleProbe(t, appleGoodFields, 200)
	row := probeRecovery("sequoia", time.Now())
	if row.SupportLevel != SupportAvailableUnverified {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.ArtifactResolvable != CapYes {
		t.Fatalf("resolvable %q", row.Capabilities.ArtifactResolvable)
	}
	if row.Capabilities.InstallerAutomatable != CapUnknown {
		t.Fatalf("install automatable should stay unknown, got %q",
			row.Capabilities.InstallerAutomatable)
	}
	if row.Provider != "macos-recovery" || row.Release != "sequoia" {
		t.Fatalf("row %v", row)
	}
}

func TestProbeRecoveryNoImage(t *testing.T) {
	// Apple answers but returns no oscdn dmg/chunklist — definitive
	// negative, not a transient failure.
	stubAppleProbe(t, "product-not-found no-such-thing", 200)
	row := probeRecovery("mojave", time.Now())
	if row.SupportLevel != SupportUnsupported {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.ReasonCode != ReasonRecoveryNotReturned {
		t.Fatalf("reason %q", row.Capabilities.ReasonCode)
	}
	if row.Capabilities.ArtifactResolvable != CapNo {
		t.Fatalf("resolvable %q", row.Capabilities.ArtifactResolvable)
	}
}

func TestProbeRecoveryUnknownRelease(t *testing.T) {
	stubAppleProbe(t, appleGoodFields, 200)
	row := probeRecovery("not-a-release", time.Now())
	if row.SupportLevel != SupportUnsupported {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.ReasonCode != ReasonUnknownRelease {
		t.Fatalf("reason %q", row.Capabilities.ReasonCode)
	}
}

func TestProbeRecoveryTransportError(t *testing.T) {
	old := httpProbe
	httpProbe = &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("dial tcp: lookup osrecovery.apple.com: no such host")
	})}
	t.Cleanup(func() { httpProbe = old })
	row := probeRecovery("sonoma", time.Now())
	if row.SupportLevel != SupportTemporarilyUnavailable {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.ReasonCode != ReasonDNSFailure {
		t.Fatalf("reason %q", row.Capabilities.ReasonCode)
	}
}

// stubGoldenManifest replaces the ghcr fetch seam with a canned
// manifest whose layers carry digests.
func stubGoldenManifest(t *testing.T, digests ...string) {
	t.Helper()
	old := ghcrManifestFetchFn
	ghcrManifestFetchFn = func(repo, ref string) (*ghcrManifest, error) {
		m := &ghcrManifest{MediaType: "application/vnd.oci.image.manifest.v1+json"}
		for _, d := range digests {
			m.Layers = append(m.Layers, struct {
				Digest string `json:"digest"`
				Size   int64  `json:"size"`
			}{Digest: d, Size: 100})
		}
		return m, nil
	}
	t.Cleanup(func() { ghcrManifestFetchFn = old })
}

// seedEvidence writes a support-evidence file and points
// QE_SUPPORT_EVIDENCE at it for the test's duration.
func seedEvidence(t *testing.T, entries map[string]supportEvidenceEntry) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "evidence.json")
	f := supportEvidenceFile{Version: 1, Combos: entries}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("QE_SUPPORT_EVIDENCE")
	os.Setenv("QE_SUPPORT_EVIDENCE", p)
	t.Cleanup(func() {
		if old == "" {
			os.Unsetenv("QE_SUPPORT_EVIDENCE")
		} else {
			os.Setenv("QE_SUPPORT_EVIDENCE", old)
		}
	})
}

func TestProbeGoldenVerifiedSequoia(t *testing.T) {
	stubGoldenManifest(t, goldenImages["sequoia"].digest)
	seedEvidence(t, map[string]supportEvidenceEntry{
		"macos-golden/sequoia": {VerifiedAt: time.Now().Add(-24 * time.Hour)},
	})
	row := probeGolden("sequoia", time.Now())
	if row.SupportLevel != SupportVerified {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.ArtifactVerified != CapYes ||
		row.Capabilities.SSHReachable != CapYes {
		t.Fatalf("caps %+v", row.Capabilities)
	}
	if row.Capabilities.LastVerifiedAt == nil {
		t.Fatal("verified row must carry lastVerifiedAt")
	}
}

func TestProbeGoldenUnpublished(t *testing.T) {
	row := probeGolden("mojave", time.Now())
	if row.SupportLevel != SupportUnsupported {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.ReasonCode != ReasonGoldenImageNotPublished {
		t.Fatalf("reason %q", row.Capabilities.ReasonCode)
	}
}

func TestProbeGoldenDigestDrift(t *testing.T) {
	// Upstream tag moved to different bytes than the pinned digest —
	// must block, not silently serve (MACOS-GOLDEN-005).
	stubGoldenManifest(t, "sha256:"+strings.Repeat("0", 64))
	row := probeGolden("tahoe", time.Now())
	if row.SupportLevel != SupportBlockedExternal {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.ReasonCode != ReasonArtifactChecksumMismatch {
		t.Fatalf("reason %q", row.Capabilities.ReasonCode)
	}
	if row.Capabilities.ArtifactVerified != CapNo {
		t.Fatalf("verified %q", row.Capabilities.ArtifactVerified)
	}
}

func TestProbeGoldenAvailableUnverified(t *testing.T) {
	// Isolate from any real E2E evidence on the host — a fresh
	// verification record for this combo would (correctly) promote
	// the row to verified.
	seedEvidence(t, map[string]supportEvidenceEntry{})
	stubGoldenManifest(t, goldenImages["tahoe"].digest)
	row := probeGolden("tahoe", time.Now())
	if row.SupportLevel != SupportAvailableUnverified {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.ArtifactVerified != CapYes ||
		row.Capabilities.Bootable != CapUnknown {
		t.Fatalf("caps %+v", row.Capabilities)
	}
}

func TestClassifyProbeError(t *testing.T) {
	cases := []struct {
		err    error
		level  SupportLevel
		reason ReasonCode
	}{
		{&httpError{code: 503, msg: "boom"}, SupportTemporarilyUnavailable, ReasonHTTPTemporaryFailure},
		{&httpError{code: 404, msg: "gone"}, SupportBlockedExternal, ReasonHTTPPermanentFailure},
		{errors.New("read tcp: i/o timeout"), SupportTemporarilyUnavailable, ReasonDownloadTimeout},
		{errors.New("tls: failed to verify certificate"), SupportBlockedExternal, ReasonTLSFailure},
		{errors.New("lookup ghcr.io: no such host"), SupportTemporarilyUnavailable, ReasonDNSFailure},
	}
	for _, c := range cases {
		lvl, rs := classifyProbeError(c.err)
		if lvl != c.level || rs != c.reason {
			t.Fatalf("%v -> (%q,%q) want (%q,%q)", c.err, lvl, rs, c.level, c.reason)
		}
	}
}

// MACOS-GOLDEN-004 (partial): the published map must carry the fields
// the fetch+verify path depends on — repo, tag, sha256 digest, file.
func TestEvidenceStaleDowngradesReason(t *testing.T) {
	stubGoldenManifest(t, goldenImages["tahoe"].digest)
	// 40-day-old golden record exceeds the 30d window → EVIDENCE_STALE.
	seedEvidence(t, map[string]supportEvidenceEntry{
		"macos-golden/tahoe": {VerifiedAt: time.Now().Add(-40 * 24 * time.Hour)},
	})
	row := probeGolden("tahoe", time.Now())
	if row.SupportLevel != SupportAvailableUnverified {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.ReasonCode != ReasonEvidenceStale {
		t.Fatalf("reason %q", row.Capabilities.ReasonCode)
	}
	if row.Capabilities.LastVerifiedAt != nil {
		t.Fatal("stale evidence must not set lastVerifiedAt")
	}
}

func TestEvidenceFreshPromotesVerified(t *testing.T) {
	stubGoldenManifest(t, goldenImages["tahoe"].digest)
	seedEvidence(t, map[string]supportEvidenceEntry{
		"macos-golden/tahoe": {VerifiedAt: time.Now().Add(-10 * 24 * time.Hour)},
	})
	row := probeGolden("tahoe", time.Now())
	if row.SupportLevel != SupportVerified {
		t.Fatalf("level %q", row.SupportLevel)
	}
	if row.Capabilities.LastVerifiedAt == nil {
		t.Fatal("verified row must carry lastVerifiedAt")
	}
}

func TestEvidenceRecoveryWindowIsShorter(t *testing.T) {
	// 20d-old recovery record exceeds the 14d window even though the
	// same age would still be fresh for golden.
	ent := supportEvidenceEntry{VerifiedAt: time.Now().Add(-20 * 24 * time.Hour)}
	if staleVerification(ent, "macos-golden", time.Now()) {
		t.Fatal("20d golden evidence should still be fresh (30d window)")
	}
	if !staleVerification(ent, "macos-recovery", time.Now()) {
		t.Fatal("20d recovery evidence should be stale (14d window)")
	}
}

func TestRecordSupportEvidenceRoundTrip(t *testing.T) {
	seedEvidence(t, map[string]supportEvidenceEntry{})
	if err := recordSupportEvidence("macos-golden", "tahoe", "e2e pass"); err != nil {
		t.Fatal(err)
	}
	ent, ok := verificationEntry("macos-golden", "tahoe")
	if !ok {
		t.Fatal("recorded combo missing")
	}
	if ent.Note != "e2e pass" || ent.VerifiedAt.IsZero() {
		t.Fatalf("entry %+v", ent)
	}
	// A second record overwrites rather than duplicating.
	if err := recordSupportEvidence("macos-golden", "tahoe", "rerun"); err != nil {
		t.Fatal(err)
	}
	f := loadSupportEvidence()
	if len(f.Combos) != 1 {
		t.Fatalf("combos %v", f.Combos)
	}
}

func TestGoldenImagesWellFormed(t *testing.T) {
	for rel, gi := range goldenImages {
		if !strings.HasPrefix(gi.digest, "sha256:") || len(gi.digest) != len("sha256:")+64 {
			t.Fatalf("%s digest %q not sha256:<64hex>", rel, gi.digest)
		}
		if !strings.HasPrefix(gi.repo, "cocoonstack/") {
			t.Fatalf("%s repo %q unexpected", rel, gi.repo)
		}
		if gi.tag == "" || gi.file == "" {
			t.Fatalf("%s missing tag/file", rel)
		}
	}
}
