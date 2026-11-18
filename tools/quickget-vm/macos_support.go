// macos_support.go: MACOS-SUPPORT-* — formal support model for the two
// macOS providers. Turns "the catalog lists it" into per-(provider,
// release) capability rows with a SupportLevel, structured ReasonCode
// and check timestamps, so availability is evidence-backed instead of
// implied. The probes are deliberately light: recovery resolves Apple's
// RecoveryImage metadata (no multi-GB dmg), golden reads the ghcr
// manifest and compares the pinned layer digest — neither installs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// SupportLevel is the coarse classification the CLI/docs publish
// (MACOS-SUPPORT-001). unknown is deliberately distinct from a hard
// negative: it means "no probe evidence yet", not "does not work".
type SupportLevel string

const (
	SupportVerified               SupportLevel = "verified"
	SupportExperimental           SupportLevel = "experimental"
	SupportAvailableUnverified    SupportLevel = "available-unverified"
	SupportTemporarilyUnavailable SupportLevel = "temporarily-unavailable"
	SupportUnsupported            SupportLevel = "unsupported"
	SupportObsolete               SupportLevel = "obsolete"
	SupportBlockedExternal        SupportLevel = "blocked-external"
	SupportIncompatible           SupportLevel = "incompatible"
	SupportUnknown                SupportLevel = "unknown"
)

// CapabilityState is the per-dimension tri-state. unknown differs from
// no: a probe that never reached the dimension leaves it unknown, while
// a definitive negative records no.
type CapabilityState string

const (
	CapYes           CapabilityState = "yes"
	CapNo            CapabilityState = "no"
	CapUnknown       CapabilityState = "unknown"
	CapNotApplicable CapabilityState = "not-applicable"
)

// ReasonCode is the stable, language-independent failure/success token
// (MACOS-SUPPORT-003). Scripts key on these, never on message text.
type ReasonCode string

const (
	ReasonNone                       ReasonCode = ""
	ReasonGoldenImageNotPublished    ReasonCode = "GOLDEN_IMAGE_NOT_PUBLISHED"
	ReasonRecoveryNotReturned        ReasonCode = "RECOVERY_NOT_RETURNED_BY_APPLE"
	ReasonRecoveryBoardIDUnsupported ReasonCode = "RECOVERY_BOARD_ID_UNSUPPORTED"
	ReasonArtifactChecksumMismatch   ReasonCode = "ARTIFACT_CHECKSUM_MISMATCH"
	ReasonArtifactNotPublished       ReasonCode = "ARTIFACT_NOT_PUBLISHED"
	ReasonHTTPTemporaryFailure       ReasonCode = "HTTP_TEMPORARY_FAILURE"
	ReasonHTTPPermanentFailure       ReasonCode = "HTTP_PERMANENT_FAILURE"
	ReasonTLSFailure                 ReasonCode = "TLS_FAILURE"
	ReasonDNSFailure                 ReasonCode = "DNS_FAILURE"
	ReasonDownloadTimeout            ReasonCode = "DOWNLOAD_TIMEOUT"
	ReasonUnverifiedCombination      ReasonCode = "UNVERIFIED_COMBINATION"
	ReasonEvidenceStale              ReasonCode = "EVIDENCE_STALE"
	ReasonUnknownRelease             ReasonCode = "UNKNOWN_RELEASE"
)

// ProviderCapabilities holds one state per support dimension so a
// single "supported" boolean never has to carry the whole truth
// (MACOS-SUPPORT-001 §2.2).
type ProviderCapabilities struct {
	Catalogued           bool            `json:"catalogued"`
	ArtifactResolvable   CapabilityState `json:"artifactResolvable"`
	ArtifactDownloadable CapabilityState `json:"artifactDownloadable"`
	ArtifactVerified     CapabilityState `json:"artifactVerified"`
	Bootable             CapabilityState `json:"bootable"`
	InstallerAutomatable CapabilityState `json:"installerAutomatable"`
	InstallationDone     CapabilityState `json:"installationCompleted"`
	SSHReachable         CapabilityState `json:"sshReachable"`
	SmokeTestPassed      CapabilityState `json:"smokeTestPassed"`
	ShutdownClean        CapabilityState `json:"shutdownClean"`
	LastCheckedAt        *time.Time      `json:"lastCheckedAt,omitempty"`
	LastVerifiedAt       *time.Time      `json:"lastVerifiedAt,omitempty"`
	ReasonCode           ReasonCode      `json:"reasonCode,omitempty"`
}

// SupportRow is one (provider, release) cell of the matrix.
type SupportRow struct {
	Provider        string               `json:"provider"`
	Release         string               `json:"release"`
	SupportLevel    SupportLevel         `json:"supportLevel"`
	HardwareProfile string               `json:"hardwareProfile,omitempty"`
	Capabilities    ProviderCapabilities `json:"capabilities"`
	CheckedAt       time.Time            `json:"checkedAt"`
}

// macosCatalogReleases mirrors catalog.json's macos.releases — the
// named set users can select (numeric aliases resolve via macBoards).
// Every release now carries a typed machine/media profile
// (macos_legacy.go), but none except the E2E-recorded combos has a
// verified boot: they report available-unverified (media-resolvable),
// never supported.
var macosCatalogReleases = []string{
	"lion", "mountainlion", "mavericks", "yosemite",
	"elcapitan", "sierra", "high-sierra", "mojave",
	"catalina", "big-sur", "monterey", "ventura",
	"sonoma", "sequoia", "tahoe",
}

// macosGoldenHardwareProfile is the fixed virtual target the golden
// provider boots under — the cocoon-macos Skylake-Client recipe.
// The recovery provider instead resolves a per-release profile via
// machineProfileForRelease (macos_legacy.go), so each row reports the
// hardware contract that release actually targets.
const macosGoldenHardwareProfile = "qemu-skylake-client-v1"

// supportEvidenceFile is the persisted record of completed E2E runs —
// the only source allowed to mark a combo verified. It is machine-local
// state (XDG data dir), never catalog data: a catalog listing must not
// imply installability, and a stale record must not imply support
// forever. Validity windows: golden 30d, recovery 14d (MACOS-SUPPORT-002).
type supportEvidenceFile struct {
	Version int                             `json:"version"`
	Combos  map[string]supportEvidenceEntry `json:"combos"`
}

type supportEvidenceEntry struct {
	VerifiedAt time.Time `json:"verifiedAt"`
	Note       string    `json:"note,omitempty"`
	ValidDays  int       `json:"validDays,omitempty"` // 0 → provider default
}

func supportEvidencePath() string {
	if p := os.Getenv("QE_SUPPORT_EVIDENCE"); p != "" {
		return p
	}
	return filepath.Join(qelib.XDGData(), "quickemu", "macos-support-evidence.json")
}

func loadSupportEvidence() supportEvidenceFile {
	f := supportEvidenceFile{Version: 1, Combos: map[string]supportEvidenceEntry{}}
	if b, err := os.ReadFile(supportEvidencePath()); err == nil {
		_ = json.Unmarshal(b, &f)
	}
	if f.Combos == nil {
		f.Combos = map[string]supportEvidenceEntry{}
	}
	return f
}

func saveSupportEvidence(f supportEvidenceFile) error {
	p := supportEvidencePath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// recordSupportEvidence upserts a completed-E2E record — the hook CI and
// the provision E2E call after a run seals successfully.
func recordSupportEvidence(provider, release, note string) error {
	f := loadSupportEvidence()
	f.Combos[provider+"/"+release] = supportEvidenceEntry{
		VerifiedAt: time.Now().UTC(), Note: note,
	}
	return saveSupportEvidence(f)
}

func verificationEntry(provider, release string) (supportEvidenceEntry, bool) {
	ent, ok := loadSupportEvidence().Combos[provider+"/"+release]
	return ent, ok
}

func defaultValidDays(provider string) int {
	if provider == "macos-recovery" {
		return 14
	}
	return 30
}

func staleVerification(ent supportEvidenceEntry, provider string, now time.Time) bool {
	days := ent.ValidDays
	if days <= 0 {
		days = defaultValidDays(provider)
	}
	return now.Sub(ent.VerifiedAt) > time.Duration(days)*24*time.Hour
}

// applyVerificationEvidence upgrades a resolvable row to verified when a
// fresh E2E record exists; an expired record downgrades the reason to
// EVIDENCE_STALE while the level stays available-unverified.
func applyVerificationEvidence(row *SupportRow, now time.Time) {
	ent, ok := verificationEntry(row.Provider, row.Release)
	if !ok {
		return
	}
	if staleVerification(ent, row.Provider, now) {
		row.Capabilities.ReasonCode = ReasonEvidenceStale
		return
	}
	row.SupportLevel = SupportVerified
	vt := ent.VerifiedAt
	row.Capabilities.LastVerifiedAt = &vt
	row.Capabilities.Bootable = CapYes
	row.Capabilities.SSHReachable = CapYes
	row.Capabilities.SmokeTestPassed = CapYes
	row.Capabilities.ShutdownClean = CapYes
	row.Capabilities.ReasonCode = ReasonNone
}

// probeRecovery runs the light Apple check for one release: session +
// InstallationPayload + link extraction. No dmg is fetched.
func probeRecovery(release string, now time.Time) SupportRow {
	row := SupportRow{Provider: "macos-recovery", Release: release,
		SupportLevel: SupportUnknown, HardwareProfile: machineProfileForRelease(release),
		CheckedAt: now}
	caps := &row.Capabilities
	caps.Catalogued = true
	caps.ArtifactResolvable = CapUnknown
	caps.ArtifactDownloadable = CapUnknown
	caps.ArtifactVerified = CapUnknown
	caps.Bootable = CapUnknown
	caps.InstallerAutomatable = CapUnknown
	caps.InstallationDone = CapUnknown
	caps.SSHReachable = CapUnknown
	caps.SmokeTestPassed = CapUnknown
	caps.ShutdownClean = CapUnknown
	caps.LastCheckedAt = &now

	br, ok := macBoards[release]
	if !ok {
		row.SupportLevel = SupportUnsupported
		caps.ReasonCode = ReasonUnknownRelease
		caps.ArtifactResolvable = CapNo
		return row
	}
	boardID, mlb, osType := br[0], br[1], br[2]
	_ = boardID // recorded for diagnostics; AppleInfo needs mlb+osType

	session, err := appleRecoverySession()
	if err != nil {
		row.SupportLevel, caps.ReasonCode = classifyProbeError(err)
		caps.ArtifactResolvable = CapUnknown
		return row
	}
	fields, err := appleRecoveryInfo(session, mlb, boardID, osType)
	if err != nil {
		row.SupportLevel, caps.ReasonCode = classifyProbeError(err)
		caps.ArtifactResolvable = CapUnknown
		return row
	}
	dmgLink, _, clLink, _ := macosRecoveryLinks(fields)
	if dmgLink == "" || clLink == "" {
		// Apple answered but returned no usable image — a definitive
		// negative for this board/osType, not a transient failure.
		row.SupportLevel = SupportUnsupported
		caps.ReasonCode = ReasonRecoveryNotReturned
		caps.ArtifactResolvable = CapNo
		return row
	}
	// Metadata resolved: the artifact exists upstream. Download/boot/
	// install stay unknown until a deep check or E2E proves them.
	caps.ArtifactResolvable = CapYes
	caps.ArtifactDownloadable = CapUnknown
	caps.ArtifactVerified = CapUnknown
	row.SupportLevel = SupportAvailableUnverified
	caps.ReasonCode = ReasonUnverifiedCombination
	applyVerificationEvidence(&row, now)
	return row
}

// ghcrManifest is the slice of an OCI manifest the support probe needs.
type ghcrManifest struct {
	MediaType string `json:"mediaType"`
	Layers    []struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"layers"`
}

// ghcrManifestFetch GETs the manifest for repo:ref and returns it.
// Anonymous token + OCI Accept headers, same surface ghcrFetchOnce uses.
func ghcrManifestFetch(repo, ref string) (*ghcrManifest, error) {
	tok, err := ghcrToken(repo)
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("https://ghcr.io/v2/%s/manifests/%s", repo, ref)
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json,"+
		"application/vnd.oci.image.index.v1+json,"+
		"application/vnd.docker.distribution.manifest.v2+json,"+
		"application/vnd.docker.distribution.manifest.list.v2+json")
	resp, err := qelib.DLClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpError{code: resp.StatusCode,
			msg: fmt.Sprintf("ghcr manifest HTTP %d", resp.StatusCode)}
	}
	var m ghcrManifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, fmt.Errorf("ghcr manifest decode: %w", err)
	}
	return &m, nil
}

// probeGolden checks one release against the published goldenImages map
// and ghcr. A manifest whose layer digest equals our pin proves the
// upstream artifact is byte-identical to what we verified — that is
// artifact_verified, distinct from boot/install proof.
func probeGolden(release string, now time.Time) SupportRow {
	row := SupportRow{Provider: "macos-golden", Release: release,
		SupportLevel: SupportUnknown, HardwareProfile: macosGoldenHardwareProfile,
		CheckedAt: now}
	caps := &row.Capabilities
	caps.Catalogued = true
	caps.ArtifactResolvable = CapUnknown
	caps.ArtifactDownloadable = CapUnknown
	caps.ArtifactVerified = CapUnknown
	caps.Bootable = CapUnknown
	caps.InstallerAutomatable = CapNotApplicable // preinstalled: no installer
	caps.InstallationDone = CapNotApplicable
	caps.SSHReachable = CapUnknown
	caps.SmokeTestPassed = CapUnknown
	caps.ShutdownClean = CapUnknown
	caps.LastCheckedAt = &now

	gi, ok := goldenImages[release]
	if !ok {
		row.SupportLevel = SupportUnsupported
		caps.ReasonCode = ReasonGoldenImageNotPublished
		caps.ArtifactResolvable = CapNo
		return row
	}
	man, err := ghcrManifestFetchFn(gi.repo, gi.tag)
	if err != nil {
		row.SupportLevel, caps.ReasonCode = classifyProbeError(err)
		caps.ArtifactResolvable = CapUnknown
		return row
	}
	// Index manifests nest per-arch manifests; our images are single-arch
	// OCI image manifests with the qcow2 as the sole layer.
	matched := false
	for _, l := range man.Layers {
		if l.Digest == gi.digest {
			matched = true
			break
		}
	}
	if !matched {
		// Upstream moved: the tag now points at different bytes than the
		// digest we pinned and checksum-verify. Block rather than serve
		// unverified content (MACOS-GOLDEN-005).
		row.SupportLevel = SupportBlockedExternal
		caps.ReasonCode = ReasonArtifactChecksumMismatch
		caps.ArtifactResolvable = CapYes
		caps.ArtifactVerified = CapNo
		return row
	}
	caps.ArtifactResolvable = CapYes
	caps.ArtifactVerified = CapYes // pinned digest == published layer digest
	caps.ArtifactDownloadable = CapYes

	// A completed E2E is the only path to verified; everything else that
	// resolves+verifies but never installed stays available-unverified.
	row.SupportLevel = SupportAvailableUnverified
	caps.ReasonCode = ReasonUnverifiedCombination
	applyVerificationEvidence(&row, now)
	return row
}

// classifyProbeError maps a transport/HTTP failure to a SupportLevel +
// ReasonCode. 5xx/timeouts/DNS are transient; 4xx and TLS are external
// or permanent negatives. The order matters: unwrap *url.Error first so
// the inner net error is visible.
func classifyProbeError(err error) (SupportLevel, ReasonCode) {
	var he *httpError
	if errors.As(err, &he) {
		if he.code >= 500 {
			return SupportTemporarilyUnavailable, ReasonHTTPTemporaryFailure
		}
		return SupportBlockedExternal, ReasonHTTPPermanentFailure
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return SupportTemporarilyUnavailable, ReasonDNSFailure
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return SupportTemporarilyUnavailable, ReasonDownloadTimeout
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return SupportTemporarilyUnavailable, ReasonDownloadTimeout
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "tls"), strings.Contains(msg, "x509"),
		strings.Contains(msg, "certificate"), strings.Contains(msg, "ssl"):
		return SupportBlockedExternal, ReasonTLSFailure
	case strings.Contains(msg, "no such host"), strings.Contains(msg, "dns"):
		return SupportTemporarilyUnavailable, ReasonDNSFailure
	case strings.Contains(msg, "timeout"), strings.Contains(msg, "deadline"):
		return SupportTemporarilyUnavailable, ReasonDownloadTimeout
	}
	return SupportTemporarilyUnavailable, ReasonHTTPTemporaryFailure
}

// httpError carries an HTTP status so classifyProbeError can split 4xx
// (permanent) from 5xx (transient) without parsing message text.
type httpError struct {
	code int
	msg  string
}

func (e *httpError) Error() string { return e.msg }

// ghcrManifestFetchHTTP is the test seam: production uses
// ghcrManifestFetch; tests inject canned manifests.
var ghcrManifestFetchFn = ghcrManifestFetch

// --- command ---------------------------------------------------------

// cmdMacosSupport prints the (provider × release) support matrix.
// --json emits the machine-readable form; default is a readable table.
func cmdMacosSupport(args []string) int {
	jsonOut := false
	deep := false
	profiles := false
	var onlyRelease, record string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			jsonOut = true
		case "--deep":
			deep = true
		case "--profiles":
			profiles = true
		case "--release":
			if i+1 < len(args) {
				i++
				onlyRelease = args[i]
			}
		case "--record":
			// --record provider/release — persist a completed-E2E
			// verification; the hook CI/provision-E2E calls after seal.
			if i+1 < len(args) {
				i++
				record = args[i]
			}
		}
	}
	_ = deep // reserved: blob HEAD for size — light check only for now
	if profiles {
		out := map[string]any{
			"machine":    legacyMachineProfiles,
			"bootloader": legacyBootloaderProfiles,
			"media":      legacyInstallMediaProfiles,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintln(os.Stdout, "ERROR!", err)
			return 1
		}
		return 0
	}
	if record != "" {
		parts := strings.SplitN(record, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			fmt.Fprintln(os.Stdout, "ERROR! --record needs provider/release (e.g. macos-golden/tahoe)")
			return 1
		}
		if err := recordSupportEvidence(parts[0], parts[1], ""); err != nil {
			fmt.Fprintln(os.Stdout, "ERROR! record: "+err.Error())
			return 1
		}
		fmt.Printf("recorded verification %s/%s at %s\n",
			parts[0], parts[1], time.Now().UTC().Format(time.RFC3339))
		return 0
	}
	now := time.Now().UTC()
	var rows []SupportRow
	releases := macosCatalogReleases
	if onlyRelease != "" {
		releases = []string{onlyRelease}
	}
	for _, rel := range releases {
		rows = append(rows, probeRecovery(rel, now))
		rows = append(rows, probeGolden(rel, now))
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rows); err != nil {
			fmt.Fprintln(os.Stdout, "ERROR!", err)
			return 1
		}
		return 0
	}
	printSupportTable(rows)
	return 0
}

func printSupportTable(rows []SupportRow) {
	fmt.Printf("%-14s %-15s %-26s %s\n", "RELEASE", "PROVIDER", "SUPPORT", "REASON")
	fmt.Println(strings.Repeat("-", 80))
	for _, r := range rows {
		reason := string(r.Capabilities.ReasonCode)
		if reason == "" {
			reason = "-"
		}
		fmt.Printf("%-14s %-15s %-26s %s\n", r.Release, r.Provider,
			r.SupportLevel, reason)
	}
}
