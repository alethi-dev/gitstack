// Package adminhealth rolls the operator reports (process, status, activity,
// billing, signup) up into the site-admin console's health checks: one
// OK/WARN/FAIL verdict per subsystem, an overall state, and a plain-English
// "needs a look" sentence for every check that is not OK.
//
// Everything here is a pure function over plain facts so the thresholds stay
// table-testable. The facts are assembled elsewhere (httpapi reads them, the
// ui/server loader composes them) and cached by Cache, because the admin
// top-bar status dot renders on every page an admin opens.
package adminhealth

import (
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
)

// Facts is one read of everything the roll-up and the admin overview need.
// Each pointer is nil when its report is unavailable (admin DB unwired, a
// failed read, billing disabled); the checks built from it are then omitted
// rather than reported as failing, the same best-effort posture as the old
// overview blocks.
type Facts struct {
	Process  Process
	Status   *Status
	Activity *adminstate.ActivityReport
	Billing  *Billing
	Signup   *Signup
}

// Process describes the serving process itself. Always present: it comes
// from the process's own runtime, not a store read.
type Process struct {
	// Revision is the stamped build ID (<release>+YYYY.MM.DD.<sha7>), else the short
	// (12-char) VCS revision, or "unknown".
	Revision   string
	Uptime     time.Duration
	Goroutines int
}

// Status is the typed subset of the admin status report the console renders:
// entity counts, the cache disk's headroom and the caches' budget, admission pools, queue depths,
// throttle counters, the reconcile backstop, and the GitHub API budget.
type Status struct {
	Users int
	Repos int

	// The disk the repo caches are on, the low-disk guard's low-water
	// mark (0 with the guard off), and whether the guard has made the
	// server read-only. DiskTotalBytes is 0 when the disk was not read.
	DiskTotalBytes   uint64
	DiskFreeBytes    uint64
	DiskUsedPct      float64
	DiskMinFreeBytes int64
	DiskReadOnly     bool
	// CacheBytes and CacheBudgetBytes are the storage core's repo caches
	// and the budget past which it evicts idle ones; 0 before the core
	// reports.
	CacheBytes       int64
	CacheBudgetBytes int64
	DBSizeBytes      int64

	GitActive            int
	GitQueued            int
	GitRejected          uint64
	CreateImportActive   int
	CreateImportQueued   int
	CreateImportRejected uint64

	WebhookQueueDepth int
	MirrorQueueDepth  int

	AuthRateLimited uint64
	APIRateLimited  uint64
	SignupThrottled uint64
	// DBPoolQueued counts the statements that found every app database
	// connection lent out and queued for one, since start.
	DBPoolQueued int64

	// ReconcileEnabled is false when GitHub inbound is not wired, so the
	// backstop never runs by design and its check is omitted.
	ReconcileEnabled bool
	// ReconcileLastRun is zero before the first cycle.
	ReconcileLastRun  time.Time
	ReconcileDuration time.Duration
	ReconcileErrors   int

	// ReviewDataConfigError is the review data setting the server cannot
	// use (GITSTACK_DATABASE_URL); review data is refused on every repo while it stands.
	// "" when there is none.
	ReviewDataConfigError string
	// ReviewCatchupFailing is how many branches failed to catch their
	// review records up to their manifest three times in a row, so their
	// pushes are refused until an operator runs gsadmin reviews skip-push
	// (the review_catchup_failing alarm). 0 with none.
	ReviewCatchupFailing int
	// ReservedNamespaces names the repos (ns/name) and accounts (@handle)
	// in a namespace the server keeps for its own routes, from before it
	// was reserved; none when empty.
	ReservedNamespaces []string
	// ProxyMisconfigured says why the server's proxy settings look wrong
	// (clientip.ProxyWatch.Misconfigured): a proxy relays its traffic and
	// none of it can be trusted. "" when they look right.
	ProxyMisconfigured string

	// GitHubRemaining is -1 when no GitHub response has been seen yet.
	GitHubRemaining int
	GitHubLimit     int
	// GitHubReset is zero when unknown.
	GitHubReset time.Time
}

// Billing is the Stripe-managed billing posture: how many namespaces pay and
// which are in a payment-failure grace window.
type Billing struct {
	Paying int
	// PastDue is ordered by grace end, soonest first, so the most urgent
	// namespace leads the banner.
	PastDue []PastDue
}

// PastDue is one namespace inside its payment grace window.
type PastDue struct {
	Namespace string
	GraceEnds time.Time
}

// Signup is the signup posture: the effective mode, whether an arbitrary new
// visitor could sign up right now, the account count, and the cap.
type Signup struct {
	Mode string // "open" | "allowlist" | "closed"
	Open bool
	// Users is the current account count from the signup gate's cached
	// counter, or -1 when it is unavailable (the roll-up then falls back to
	// Status.Users).
	Users int64
	// Cap is GITSTACK_SIGNUP_USER_CAP; 0 means no cap.
	Cap int
}
