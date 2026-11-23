package qelib

// provstatus.go — Provisioning validation levels (L0–L10) and the
// closed terminal-state taxonomy for provision runs. This is the
// shared vocabulary the runner emits into events/run-summary.json
// and the spec suite asserts against: a "validated" case must carry
// a level, and every run must end in a terminal status — never in a
// bare RUNNING/RETRY with no structured explanation.

// ValidationLevel ranks how deep a case/run has been proven. Levels
// are strictly cumulative evidence: each one implies all below it.
type ValidationLevel int

const (
	// LevelDeclared — variant exists in the catalog and passes schema.
	LevelDeclared ValidationLevel = iota
	// LevelResolved — resolveOS produced one coherent resolution.
	LevelResolved
	// LevelAcquirable — URL valid, download reachable, integrity evaluated.
	LevelAcquirable
	// LevelPlannable — provider produced a complete, possible plan.
	LevelPlannable
	// LevelLaunchable — QEMU started; PID/QMP/console evidence exists.
	LevelLaunchable
	// LevelLiveReached — guest reached the expected live/installer env.
	LevelLiveReached
	// LevelInstallStarted — provider progress was actually demonstrated.
	LevelInstallStarted
	// LevelInstallCompleted — installed disk exists + final marker fired.
	LevelInstallCompleted
	// LevelCleanReboot — media detached, guest booted from installed disk.
	LevelCleanReboot
	// LevelGuestOperational — SSH/WinRM/QGA confirmed identity+function.
	LevelGuestOperational
	// LevelReproducible — same result on an independent run/host.
	LevelReproducible
)

// LevelNames gives the stable "L<n>" spellings used in reports.
var levelNames = [...]string{
	"L0", "L1", "L2", "L3", "L4", "L5", "L6", "L7", "L8", "L9", "L10",
}

func (l ValidationLevel) String() string {
	if l < LevelDeclared || l > LevelReproducible {
		return "L?"
	}
	return levelNames[l]
}

// ParseValidationLevel accepts "L0".."L10" (case-insensitive); ok=false
// for anything else.
func ParseValidationLevel(s string) (ValidationLevel, bool) {
	if len(s) < 2 || s[0] != 'L' && s[0] != 'l' {
		return 0, false
	}
	n := 0
	for _, c := range s[1:] {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	if n > int(LevelReproducible) {
		return 0, false
	}
	return ValidationLevel(n), true
}

// TerminalStatus is the closed set of final run outcomes. A run may
// pass through transient states but must always land on exactly one
// of these; anything else is a bug in the state machine.
type TerminalStatus string

const (
	StatusPass              TerminalStatus = "PASS"
	StatusFailProduct       TerminalStatus = "FAIL_PRODUCT"
	StatusFailProvider      TerminalStatus = "FAIL_PROVIDER"
	StatusFailCatalog       TerminalStatus = "FAIL_CATALOG"
	StatusFailDownload      TerminalStatus = "FAIL_DOWNLOAD"
	StatusFailIntegrity     TerminalStatus = "FAIL_INTEGRITY"
	StatusFailGuest         TerminalStatus = "FAIL_GUEST"
	StatusFailHost          TerminalStatus = "FAIL_HOST"
	StatusFailInfra         TerminalStatus = "FAIL_INFRA"
	StatusFailUpstream      TerminalStatus = "FAIL_UPSTREAM"
	StatusBlockedStructural TerminalStatus = "BLOCKED_STRUCTURAL"
	StatusSkippedPolicy     TerminalStatus = "SKIPPED_POLICY"
	StatusCancelled         TerminalStatus = "CANCELLED"
	StatusExpired           TerminalStatus = "EXPIRED"
	StatusQuarantined       TerminalStatus = "QUARANTINED"
)

// Transient statuses — legal mid-run, illegal as final state.
const (
	StatusQueued   TerminalStatus = "QUEUED"
	StatusRunning  TerminalStatus = "RUNNING"
	StatusRetrying TerminalStatus = "RETRYING"
	StatusResuming TerminalStatus = "RESUMING"
)

// Terminal reports whether s is one of the closed terminal statuses.
func (s TerminalStatus) Terminal() bool {
	switch s {
	case StatusPass, StatusFailProduct, StatusFailProvider,
		StatusFailCatalog, StatusFailDownload, StatusFailIntegrity,
		StatusFailGuest, StatusFailHost, StatusFailInfra,
		StatusFailUpstream, StatusBlockedStructural,
		StatusSkippedPolicy, StatusCancelled, StatusExpired,
		StatusQuarantined:
		return true
	}
	return false
}

// FailureClass is the retry/evidence taxonomy attached to FAIL_*
// statuses: who is at fault decides whether a retry is plausible.
type FailureClass string

const (
	FailClassTransient FailureClass = "transient" // retry plausible
	FailClassPermanent FailureClass = "permanent" // retry will not help
	FailClassBlocked   FailureClass = "blocked"   // structural, needs exception
	FailClassPolicy    FailureClass = "policy"    // deliberately not run
	FailClassUnknown   FailureClass = "unknown"   // unclassified — worst case
)

// Class returns the failure class implied by a terminal status.
func (s TerminalStatus) Class() FailureClass {
	switch s {
	case StatusPass:
		return FailClassTransient // n/a — no failure
	case StatusCancelled, StatusExpired, StatusQuarantined:
		return FailClassTransient
	case StatusSkippedPolicy:
		return FailClassPolicy
	case StatusBlockedStructural, StatusFailUpstream:
		return FailClassBlocked
	case StatusFailProduct, StatusFailProvider, StatusFailCatalog,
		StatusFailIntegrity, StatusFailGuest:
		return FailClassPermanent
	case StatusFailDownload, StatusFailHost, StatusFailInfra:
		return FailClassTransient
	}
	return FailClassUnknown
}
