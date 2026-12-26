package httpapi

import (
	"context"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/members"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// planEnforced reports whether SKU gates should fire. False unless the flag is
// on AND a plan store is wired — so a misconfigured deploy fails open, not shut.
func (s *Server) planEnforced() bool {
	return s.cfg != nil && s.cfg.Plans.Enforce && s.plans != nil
}

// namespaceTier is a namespace's effective tier from the billing resolver:
// a user's own plan, or for an org namespace the org's own plan row
// (it never inherits its creator's), free for an unknown namespace and on
// any lookup failure. Free carries the most restrictive caps, so a lookup
// failure gates like a free account rather than skipping enforcement:
// errors must not widen quota. Free with no resolver wired.
func (s *Server) namespaceTier(ctx context.Context, ns string) plans.Tier {
	if s.resolver == nil {
		return plans.TierFree
	}
	return s.resolver.Effective(ctx, ns).Tier
}

// namespaceKind reports "user" or "org" for ns, for analytics tagging. Returns
// "" when no plan store is wired or the namespace does not resolve (a
// best-effort label that never blocks the event it annotates).
func (s *Server) namespaceKind(ctx context.Context, ns string) string {
	if s.plans == nil {
		return ""
	}
	owner, err := s.plans.ResolveOwner(ctx, ns)
	if err != nil {
		return ""
	}
	return owner.Kind
}

// entitlementsForNamespace is the tier's entitlements for ns at a GATE: the
// display resolution below with its second return deliberately swallowed.
//
// Swallowing it degrades an unreadable tier to free, so no gate can be widened
// by an error. That is right for a gate and wrong for a display, which is why
// the display seams take the bool instead of calling this.
func (s *Server) entitlementsForNamespace(ctx context.Context, ns string) plans.Entitlements {
	ent, _ := s.entitlementsForDisplay(ctx, ns)
	return ent
}

// entitlementsForDisplay is the tier's entitlements for ns plus the one bit a
// gate has no use for: whether the tier behind the numbers was actually READ.
// It asks the billing resolver, so a namespace in a grace period
// keeps its pre-downgrade entitlements. With no resolver wired it is free's
// entitlements, not read.
//
// Both seams resolve entitlements HERE, gate and display alike, so the cap a
// row prints and the cap its gate refuses on can never come from two different
// fallbacks. The count rows (count_usage.go) and the storage row
// (storage_usage.go) are the callers that need the second return.
func (s *Server) entitlementsForDisplay(ctx context.Context, ns string) (plans.Entitlements, bool) {
	if s.resolver == nil {
		return plans.For(plans.TierFree), false
	}
	eff := s.resolver.Effective(ctx, ns)
	return eff.Ent, !eff.TierUnknown
}

// writePlanRequired emits a 402 with an upgrade hint the UI can route on.
// A fair-use feature (plans.Feature.FairUse) carries contact_email instead
// of upgrade_url, because buying Pro is not the remedy; it stays a 402
// plan_required so clients that route on the code keep working.
//
// ns is the namespace the refusal is about and feature is the gate that fired.
// Both ride the upgrade URL as query params (plans.UpgradeURL) so /buy can
// preselect the right namespace and lead with the right next step instead of
// showing a bare Pro purchase form to someone whose namespace is already
// paid. The "feature" detail keeps its own copy of the gate name because
// API clients already route on that field; the URL param is additive.
func writePlanRequired(w http.ResponseWriter, ns string, feature plans.Feature, msg string) {
	writeErrDetails(w, http.StatusPaymentRequired, "plan_required", msg, planRequiredDetails(ns, feature))
}

// planRequiredRefusal is writePlanRequired's refusal for the GitHub import
// and create, which the web forms also have to word.
func planRequiredRefusal(ns string, feature plans.Feature, msg string) *uiserver.GitHubRepoError {
	return &uiserver.GitHubRepoError{
		Status: http.StatusPaymentRequired, Code: "plan_required", Message: msg,
		Details: planRequiredDetails(ns, feature),
	}
}

func planRequiredDetails(ns string, feature plans.Feature) map[string]any {
	if feature.FairUse() {
		return map[string]any{"feature": string(feature), "contact_email": plans.ContactEmail}
	}
	return map[string]any{"feature": string(feature), "upgrade_url": plans.UpgradeURL(ns, feature)}
}

// repoLimitMsg is the refusal for a repo create or import past the
// namespace's fair-use repo ceiling.
const repoLimitMsg = "This namespace has reached its fair-use repository limit. Email " + plans.ContactEmail + " to raise it."

// fairUseRemedy is the remedy line every storage refusal ends with.
const fairUseRemedy = "email " + plans.ContactEmail + " to raise the limit"

// memberCounter is this server's namespace member counter. The value is
// rebuilt per call because it is nothing but its dependencies: the counter
// holds no state and no cache, so there is nothing to keep alive
// between calls.
func (s *Server) memberCounter() members.Counter {
	return members.Counter{
		Repos:      s.repos,
		Users:      s.users,
		OrgMembers: s.orgMembers,
	}
}

// namespaceMemberSet is members(ns), with flipping (may be nil) folded in as
// if it were private — see members.NamespaceMembersWith.
//
// ok=false means the count is incomplete, and every caller must treat that as
// ALLOW. A namespace must never lose a collaborator add or its write access
// because a read failed. This is the
// same fail-open posture as NamespaceWritable below.
func (s *Server) namespaceMemberSet(ctx context.Context, ns string, flipping *registry.Repo) (map[string]struct{}, bool) {
	set, err := s.memberCounter().NamespaceMembersWith(ctx, ns, flipping)
	if err != nil {
		log.WarnContext(ctx, "member count incomplete; gate fails open", "ns", ns, "err", err)
		return set, false
	}
	return set, true
}

// isSiteAdminULID reports whether ulid belongs to a site admin. Staff are not
// billable members, so they neither consume a slot nor get refused one.
func (s *Server) isSiteAdminULID(ctx context.Context, ulid string) bool {
	if s.users == nil || ulid == "" {
		return false
	}
	u, ok := s.users.ByULID(ctx, ulid)
	return ok && u.IsAdmin
}

// countNamespaceRepos counts repos owned by ns in the given list.
func countNamespaceRepos(all []registry.Repo, ns string) int {
	n := 0
	for i := range all {
		if all[i].Namespace == ns {
			n++
		}
	}
	return n
}

// repoQuotaExceeded reports whether ns is at/over its plan's repo cap. Always
// false when enforcement is off.
func (s *Server) repoQuotaExceeded(ctx context.Context, ns string) bool {
	if !s.planEnforced() {
		return false
	}
	ent := s.entitlementsForNamespace(ctx, ns)
	return !ent.AllowsAnotherRepo(countNamespaceRepos(s.repos.List(ctx), ns))
}

// The two member gates below (collabQuotaExceeded, seatQuotaExceeded) both cap
// at the single plans.Entitlements.MaxMembers number, but they COUNT AT
// DIFFERENT SEAMS on purpose:
//
//   - collabQuotaExceeded counts the NAMESPACE's members: every account that
//     can reach any of the namespace's private repos, unioned across repos and
//     including org-membership-derived access (members.NamespaceMembers).
//     Public repos are excluded from it entirely.
//   - seatQuotaExceeded counts ORG MEMBERS (CountByOrg). This is the billing
//     seam: the same count Stripe is charged for (billing_seats.go).
//
// The two counts can legitimately disagree: a repo collaborator who is not
// an org member consumes private-repo access but is not billed. Do not "fix"
// that by pointing one gate at the other's count; that would change what we
// invoice. Only the cap is shared.
//
// DO NOT DELETE seatQuotaExceeded AS REDUNDANT. Now that the access count
// includes org members, it is a superset of the org member count on any org
// that has at least one private repo, so the access gate would already refuse
// everything seatQuotaExceeded refuses there. Both are kept on purpose:
// seatQuotaExceeded fires on the ORG SETTINGS add-member surface, where the
// user is adding a seat and not touching a repo, and it produces the message
// that belongs there. It is also the only gate on a public-only org, where the
// access count is deliberately zero.

// collabQuotaExceeded reports whether granting ulid access to rec would push
// the NAMESPACE past its plan's member cap. This is namespace-wide, not
// per repo: 10 members means 10 distinct accounts across all of the
// namespace's private repos, so granting repo B to someone who already has
// repo A consumes no new slot. Public repos are never gated on any tier, and
// site admins are staff rather than members. Always false when enforcement is
// off, and false whenever the count could not be completed (fail open).
//
// rec should be the OWNERS-hydrated record the authz middleware built; it is
// folded into the namespace scan in place of that repo's own row, so a grant
// in flight is counted from the caller's fresher copy.
func (s *Server) collabQuotaExceeded(ctx context.Context, rec *registry.Repo, ulid string) bool {
	if !s.planEnforced() || rec.Visibility != registry.VisibilityPrivate || s.isSiteAdminULID(ctx, ulid) {
		return false
	}
	set, ok := s.namespaceMemberSet(ctx, rec.Namespace, rec)
	if !ok {
		return false
	}
	if _, already := set[ulid]; already {
		return false
	}
	return !s.entitlementsForNamespace(ctx, rec.Namespace).AllowsAnotherMember(len(set))
}

// CollabQuotaExceededFunc exposes the private-collaborator gate as a
// predicate for the SSR UI handlers (ui/server), which manage collaborators
// through the same registry but outside this package's HTTP handlers — same
// pattern as SeatQuotaExceededFunc. The method value reads s.plans and s.cfg
// at call time, so it can be wired before WithPlans runs.
func (s *Server) CollabQuotaExceededFunc() func(ctx context.Context, rec *registry.Repo, ulid string) bool {
	return s.collabQuotaExceeded
}

// seatQuotaExceeded reports whether ns is at/over its plan's member cap counted
// at the billing seam (org members, the same count Stripe bills as seats): Free
// 3, Pro 10, Enterprise unlimited. Always false when enforcement is off. Only
// orgs have members, so this only ever fires for an org namespace. It gates
// both the MANUAL add-member surface (the org settings UI) and the automatic
// GitHub-installation membership sync, which skips a new member while the org
// is at its cap rather than growing the bill past what the plan allows.
func (s *Server) seatQuotaExceeded(ctx context.Context, ns string) bool {
	if !s.planEnforced() {
		return false
	}
	count, err := s.orgMembers.CountByOrg(ctx, ns)
	if err != nil {
		// Errors must not widen quota (see namespaceTier above): a failed
		// read gates like the cap was already hit rather than skipping
		// enforcement.
		log.ErrorContext(ctx, "seat quota: count org members", "ns", ns, "err", err)
		return true
	}
	ent := s.entitlementsForNamespace(ctx, ns)
	return !ent.AllowsAnotherMember(count)
}

// SeatQuotaExceededFunc exposes the member-cap gate as a predicate for the SSR
// UI org-settings handler, which adds org members outside this package's HTTP
// handlers. The method value reads s.plans and s.cfg at call time, so it can
// be wired before WithPlans runs.
func (s *Server) SeatQuotaExceededFunc() func(ctx context.Context, ns string) bool {
	return s.seatQuotaExceeded
}

// NamespaceStorageBytes implements billing.UsageSource: the namespace's
// storage pool consumption, summed over every repo it owns. PUBLIC REPOS
// COUNT — unlike the member count, storage is blind to visibility, because a
// public repo occupies the same volume as a private one.
//
// This runs on every git push via NamespaceWritable, so it reads the sizes
// the git side reports, falling back for a repo with no report to the
// counter's TTL cache (and the per-repo cache under it, which pushes already
// invalidate). An incomplete measurement returns 0 — the fail-open answer at
// this seam: the only consumer is the read-only downgrade, and a failed
// directory read must never freeze a namespace.
func (s *Server) NamespaceStorageBytes(ctx context.Context, ns string) int64 {
	n, err := s.storageCounter().NamespaceBytes(ctx, ns)
	if err != nil {
		log.WarnContext(ctx, "namespace storage incomplete; read-only check fails open", "ns", ns, "err", err)
		return 0
	}
	return n
}

// namespaceReadOnlyReason names the limit that makes ns read-only, for the
// refusal messages. Nil means writable, including whenever enforcement is
// off or no resolver is wired.
//
// A plan the resolver could not read fails OPEN (nil, permit writes; see
// billing.Resolver.ReadOnlyReason), deliberately the opposite of
// namespaceTier/entitlementsForNamespace, which fail CLOSED (degrade to
// TierFree) on the same unreadable plan. Both are individually correct:
// never lock a namespace out of writes over an internal lookup failure, but
// never widen quota over one either.
func (s *Server) namespaceReadOnlyReason(ctx context.Context, ns string) *billing.ReadOnlyReason {
	if !s.planEnforced() || s.resolver == nil {
		return nil
	}
	return s.resolver.ReadOnlyReason(ctx, ns, s)
}

// NamespaceReadOnlyReasonFunc exposes the named read-only verdict as a
// predicate for the SSR UI handlers (ui/server), which render the console
// read-only banner outside this package's HTTP handlers — same method-value
// pattern as SeatQuotaExceededFunc, so it can be wired before WithPlans runs.
//
// The UI seam takes the REASON rather than the bool NamespaceWritable
// returns: the banner has to name which quota was hit and by how much, and
// a bool cannot carry that. Nil still means writable, so the
// caller's branch reads the same as before.
func (s *Server) NamespaceReadOnlyReasonFunc() func(ctx context.Context, ns string) *billing.ReadOnlyReason {
	return s.namespaceReadOnlyReason
}

// NamespaceWritable is the bool form of namespaceReadOnlyReason, used by the
// admin billing view. True when enforcement is off, no resolver is wired or
// the lookup fails (fail open); otherwise true iff ns is not read-only given
// current usage.
func (s *Server) NamespaceWritable(ctx context.Context, ns string) bool {
	return s.namespaceReadOnlyReason(ctx, ns) == nil
}

// isSiteAdmin reports whether the request's authenticated caller is a site
// admin. Site admins are the universal bypass for every read-only-namespace
// gate this issue adds (git transport, review landing): NamespaceWritable
// itself is identity-agnostic (a pure namespace-over-quota check), so the
// admin exemption lives here, at each call site, instead.
//
// A site admin's scoped token is no site admin: it is a narrow credential
// the admin handed to a job, and carries none of the staff bypasses.
func (s *Server) isSiteAdmin(r *http.Request) bool {
	if _, scoped := scopedOf(r); scoped {
		return false
	}
	u := ctxUser(r)
	return u != nil && u.IsAdmin
}

// planReadOnlyMsg is the plain-text 403 body the git transport layer
// (handleInfoRefs, handleRPC) serves for a receive-pack request against a
// namespace that is over its plan limits. Plain text, not JSON: the git CLI
// surfaces a plain response body verbatim, the same precedent as the
// too-many-concurrent-operations 503 in acquireGitSlot.
//
// reason may be nil (a refusal recorded before the limit was identified, or
// a namespace whose reason lookup failed), in which case the message keeps
// its original generic wording.
func (s *Server) planReadOnlyMsg(reason *billing.ReadOnlyReason) string {
	if reason.Trial() {
		return s.trialPushMsg(reason)
	}
	return readOnlyLimitLine(reason) +
		"To get writable again, " + fairUseRemedy + ", or export or delete repos to get under it.\n"
}

// readOnlyLimitLine names the quota that was hit and by how much.
//
// The wording is COMPOSED from billing.ReadOnlyReason rather than switched on
// here. Four surfaces refuse with this fact (this transport 403, the
// pre-receive hook rejection in hooks/socket, the landing 402 below, and the
// analytics property), and socket cannot import httpapi anyway, so a switch
// per site would be four wordings that drift apart independently. Both
// methods are nil-receiver safe: a nil reason yields the generic sentence
// and no detail line.
func readOnlyLimitLine(reason *billing.ReadOnlyReason) string {
	line := "This namespace is " + reason.Clause() + " and is read-only.\n"
	if d := reason.Detail(); d != "" {
		line += d + ".\n"
	}
	return line
}

// landReadOnlyMsg is the JSON-API phrasing of the same refusal, for review
// landing. One sentence rather than the transport's two lines, since it lands
// in a JSON "message" field the CLI and UI render inline, which is why it
// composes DetailInline rather than Detail.
func landReadOnlyMsg(reason *billing.ReadOnlyReason) string {
	msg := "this namespace is " + reason.Clause() + " and is read-only"
	if d := reason.DetailInline(); d != "" {
		msg += ": " + d
	}
	return msg
}

// writePlanReadOnly writes the 403 read-only-namespace rejection for a git
// transport request, naming the quota that was hit.
func (s *Server) writePlanReadOnly(w http.ResponseWriter, reason *billing.ReadOnlyReason) {
	http.Error(w, s.planReadOnlyMsg(reason), http.StatusForbidden)
}

// captureReadOnlyRejection records a plan_readonly_rejection event when the git
// transport refuses a push against an over-quota, read-only namespace. The
// info/refs advertise and the receive-pack RPC re-check are mutually exclusive
// per push attempt (the git CLI aborts at the 403 advertise and never reaches
// the RPC; a client that skips advertise hits only the RPC), so calling this
// from both refusal sites counts one event per rejected push, not two. Distinct
// id is the pushing user's ULID, falling back to the namespace handle so the
// event is never dropped for an empty id.
func (s *Server) captureReadOnlyRejection(r *http.Request, ns string, reason *billing.ReadOnlyReason) {
	distinct := ns
	if u := ctxUser(r); u != nil && u.ULID != "" {
		distinct = u.ULID
	}
	props := map[string]any{"namespace_kind": s.namespaceKind(r.Context(), ns)}
	if reason != nil {
		// Which limit produced the freeze. Only the storage pool can, so
		// this is "storage" on every event today. It is still recorded
		// rather than assumed, so the funnel keeps working if a future
		// limit ever freezes a namespace and so a nil reason stays
		// distinguishable (no property at all). Count overages are refused
		// at the action and never reach this event.
		props["limit"] = string(reason.Limit)
	}
	s.analytics.Capture(distinct, "plan_readonly_rejection", props)
}
