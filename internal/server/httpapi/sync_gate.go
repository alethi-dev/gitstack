package httpapi

import (
	"context"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
)

// The monthly sync-operation ceiling (#216), published on /docs/limits:
// Free 10,000, Pro 200,000, Enterprise custom. This file holds the read side
// (is ns over its ceiling?) and the write side (record what a namespace just
// spent). The counter itself lives in account/syncmeter.
//
// Three properties are load-bearing and all three are pinned by tests:
//
//  1. READS ARE NEVER GATED. Only git-receive-pack consults this; clone,
//     fetch, and the whole JSON read surface stay available on an over-quota
//     namespace. The cap bounds write amplification, it does not hold source
//     hostage.
//  2. It obeys GITSTACK_PLAN_ENFORCE (ships false) and the site-admin bypass,
//     like every other plan gate.
//  3. It FAILS OPEN. A DB error means "allow" -- see syncQuotaExceeded.

// syncQuotaExceeded reports whether ns has already spent its monthly
// sync-operation ceiling. Always false when enforcement is off or no meter is
// wired, so an unconfigured deploy changes no behaviour.
//
// FAILS OPEN on a store error, matching NamespaceWritable rather than
// namespaceTier: never refuse a push because a counter read failed. The
// asymmetry with entitlementsForNamespace (which fails CLOSED to free) is
// deliberate and is the same split already documented on
// namespaceReadOnlyReason -- an unreadable ENTITLEMENT must not widen
// quota, but an unreadable USAGE must not deny writes. Between the two, the
// entitlement is the one an attacker could plausibly influence.
func (s *Server) syncQuotaExceeded(ctx context.Context, ns string) bool {
	if !s.planEnforced() || s.syncMeter == nil {
		return false
	}
	used, err := s.syncMeter.Used(ctx, ns)
	if err != nil {
		log.ErrorContext(ctx, "sync quota check; gate fails open", "ns", ns, "err", err)
		return false
	}
	return !s.entitlementsForNamespace(ctx, ns).AllowsAnotherSyncOp(used)
}

// recordSyncOps meters n sync operations of kind against ns. Best-effort by
// design: a metering failure is logged and swallowed, because losing a count
// is strictly less harmful than failing the user's work over it.
//
// This node meters MIRROR EVENTS ONLY. Pushes are metered by the pre-receive
// hook socket, which is the only component that knows whether a push was
// accepted -- git smart-HTTP returns 200 for a hook decline just as it does
// for a successful push.
//
// Metering is NOT conditional on planEnforced. The whole point of shipping
// the counters before the enforce flip is to see the real usage distribution
// while the gate is off; a meter that only ran under enforcement would have
// nothing to show when the decision has to be made.
func (s *Server) recordSyncOps(ctx context.Context, ns string, kind syncmeter.Kind, n int) {
	if s.syncMeter == nil || ns == "" || n <= 0 {
		return
	}
	if err := s.syncMeter.Add(ctx, ns, kind, n); err != nil {
		log.ErrorContext(ctx, "record sync usage", "ns", ns, "kind", string(kind), "ops", n, "err", err)
	}
}

// syncQuotaMsg is the plain-text 403 body the git transport serves for a
// push against a namespace that has spent its monthly sync allowance. Plain
// text, not JSON, for the same reason planReadOnlyMsg is: the git CLI prints
// a plain response body verbatim.
//
// It names the ceiling as monthly and says reads still work, because the
// worst version of this failure is a user who believes their repository has
// been taken away.
func (s *Server) syncQuotaMsg() string {
	return "This namespace has used its monthly sync-operation allowance.\n" +
		"Pushes resume when the allowance resets at the start of next month (UTC).\n" +
		"Clone and fetch are unaffected. To raise the limit now, email " + plans.ContactEmail + ".\n"
}

// captureSyncQuotaRejection records a sync_quota_rejection event when the git
// transport refuses a push against a namespace that has spent its monthly
// allowance. Modelled on captureReadOnlyRejection, including why calling it
// from both refusal sites is right: the info/refs advertise and the
// receive-pack RPC re-check are mutually exclusive per push attempt, so this
// counts one event per rejected push, not two. Distinct id is the pushing
// user's ULID, falling back to the namespace handle so the event is never
// dropped for an empty id.
//
// The aggregate SyncOpsThrottledTotal counter cannot answer WHICH namespaces
// hit the ceiling or how often, and that distribution is precisely the
// question the GITSTACK_PLAN_ENFORCE flip turns on. Emits zero times until
// the flip, since the throttle only fires when enforcement is on.
//
// Kept out of writeSyncQuotaExceeded deliberately: that function has no
// *http.Request and should stay that way.
func (s *Server) captureSyncQuotaRejection(r *http.Request, ns string) {
	distinct := ns
	if u := ctxUser(r); u != nil && u.ULID != "" {
		distinct = u.ULID
	}
	s.analytics.Capture(distinct, "sync_quota_rejection", map[string]any{
		"namespace_kind": s.namespaceKind(r.Context(), ns),
	})
}

// writeSyncQuotaExceeded refuses one over-quota push and counts it. 403, not
// 429: the condition is a monthly allowance, not a request rate, so there is
// no short Retry-After that would be honest. Matching writePlanReadOnly also
// means the git CLI surfaces it the same way as the read-only rejection.
func (s *Server) writeSyncQuotaExceeded(w http.ResponseWriter, ns string) {
	s.syncMeter.CountThrottled() // nil-safe
	log.Warn("sync quota exceeded; push refused", "ns", ns)
	http.Error(w, s.syncQuotaMsg(), http.StatusForbidden)
}
