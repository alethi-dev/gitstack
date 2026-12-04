package httpapi

// The namespace COUNT figures the console settings pages render (#241).
//
// #223 split the read-only response by limit type: a count overage no longer
// freezes a namespace, it refuses only the offending action. That removed a
// banner that was lying, and left nothing in its place -- a namespace at its
// repo or member ceiling learned about it by trying to create a repo or add a
// member and getting a 402. This is the passive surface that fills the gap,
// built the same way the storage row was (storage_usage.go).
//
// ONE RULE GOVERNS EVERY RAIL HERE: a row inherits the gate's COUNT and
// never the gate's error policy. A gate may answer an unreadable read with
// allow or with refuse, because a gate decides an action. A display that
// answers with a figure is asserting a fact, so an unreadable read renders
// NO row.
//
// The rule exists to refuse ONE THING, and this is the canonical statement of
// it: the wrong-but-plausible number. "0 of 5" at a namespace that owns five
// repos, or the free ceiling printed beside a Pro namespace's count, is worse
// than no row at all, because a user acts on it. The per-rail comments below
// record only which direction their own gate happens to fail in; none of them
// re-argues this.

import (
	"context"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/ui/views"
)

// NamespaceCounts is ns's repo, private-repo-member, org-seat, and monthly
// sync-operation counts against its plan's caps.
//
// EACH ROW READS THE GATE'S OWN COUNTER, never a second estimate:
//
//   - Repos: the namespace's registry rows (ListByNamespace), the same rows
//     repoQuotaExceeded counts through countNamespaceRepos.
//   - Members: memberCounter().NamespaceMembers, the same account/members walk
//     collabQuotaExceeded consults through namespaceMemberSet.
//   - Seats: orgMembers.CountByOrg, the same read seatQuotaExceeded compares
//     (and the same one billing invoices).
//   - SyncOps: syncMeter.Used, the same month bucket syncQuotaExceeded reads.
//
// THE MEMBER AND SEAT ROWS COUNT DIFFERENT POPULATIONS ON PURPOSE, because the
// two gates do. See the block comment above collabQuotaExceeded in
// plan_gate.go: members are every account that can reach any of the
// namespace's PRIVATE repos, seats are org membership rows. They agree on an
// org whose private repos are shared with nobody outside the org, and they
// legitimately diverge otherwise (an outside collaborator consumes access
// without a seat; a public-only org has seats and zero counted access). Both
// are shown, each labelled as itself, because collapsing them would put a
// number on screen that no gate compares.
//
// It returns no error. Independent reads back independent rows, so a failure
// in one must not blank the others; each row carries its own
// Known and a failed read is logged here rather than propagated (the settings
// page has no useful action to offer for a failed count, and an error banner
// over a usage row would read as a billing problem).
//
// It does NOT gate the FIGURES on planEnforced, for the reason
// NamespaceStorage states in storage_usage.go: the counts and the tier's
// published ceilings are true whether or not GITSTACK_PLAN_ENFORCE is on.
// What enforcement does decide is whether the row may claim an action is
// REFUSED, which is CountUsage.Enforced and nothing else.
func (s *Server) NamespaceCounts(ctx context.Context, ns string) views.NamespaceCounts {
	ent, capKnown := s.entitlementsForDisplay(ctx, ns)
	enforced := s.planEnforced()
	return views.NamespaceCounts{
		Repos:   s.repoCountUsage(ctx, ns, ent, capKnown, enforced),
		Members: s.memberCountUsage(ctx, ns, ent, capKnown, enforced),
		Seats:   s.seatCountUsage(ctx, ns, ent, capKnown, enforced),
		SyncOps: s.syncOpsUsage(ctx, ns, ent, capKnown, enforced),
	}
}

// syncOpsUsage is the monthly sync-operation row: this month's bucket,
// summed across push and mirror events exactly as syncQuotaExceeded sums it,
// against MonthlySyncOps.
//
// The gate FAILS OPEN on a read error (a push is never refused over a counter
// hiccup). The row cannot borrow that answer: "0 of 10k" after a failed read
// would tell a namespace it has its whole month left. An unreadable count, or
// no meter at all, renders no row.
func (s *Server) syncOpsUsage(ctx context.Context, ns string, ent plans.Entitlements, capKnown, enforced bool) views.CountUsage {
	if s.syncMeter == nil {
		return views.CountUsage{}
	}
	used, err := s.syncMeter.Used(ctx, ns)
	if err != nil {
		log.ErrorContext(ctx, "namespace sync usage; no sync row", "ns", ns, "err", err)
		return views.CountUsage{}
	}
	u := countUsage(used, ent.MonthlySyncOps, ent.AllowsAnotherSyncOp, capKnown, enforced)
	u.Used = groupThousands(used)
	if u.Limit != "" {
		u.Limit = abbreviateCount(ent.MonthlySyncOps)
	}
	return u
}

// groupThousands is n with comma thousands separators: 18420 -> "18,420".
func groupThousands(n int) string {
	s := strconv.Itoa(n)
	if n < 0 {
		return "-" + groupThousands(-n)
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// abbreviateCount is a round ceiling in the short form the pricing page uses:
// 10000 -> "10k", 200000 -> "200k", 1500000 -> "1.5M". A ceiling that is not
// a whole number of thousands is grouped in full instead, so the figure is
// never rounded.
func abbreviateCount(n int) string {
	switch {
	case n >= 1_000_000 && n%100_000 == 0:
		if n%1_000_000 == 0 {
			return strconv.Itoa(n/1_000_000) + "M"
		}
		return strconv.Itoa(n/1_000_000) + "." + strconv.Itoa(n%1_000_000/100_000) + "M"
	case n >= 1000 && n%1000 == 0:
		return strconv.Itoa(n/1000) + "k"
	default:
		return groupThousands(n)
	}
}

// repoCountUsage is the repo row: the namespace's registry rows against
// MaxRepos.
//
// IT READS ListByNamespace, NOT the gate's own List(). registry.Store.List
// swallows a failed query into an EMPTY slice, which the gate can live
// with because its answer to a swallowed read is ALLOW, a fail-open
// admission decision. A display cannot borrow that answer: "0 of 5"
// rendered to a namespace that owns five repos is an assertion of fact
// that is simply false. ListByNamespace is the same rows from
// the same table (SELECT * FROM repos WHERE namespace = ?), so the figure
// is unchanged whenever the read succeeds; when it fails it says so and
// the row disappears, like its two siblings.
func (s *Server) repoCountUsage(ctx context.Context, ns string, ent plans.Entitlements, capKnown, enforced bool) views.CountUsage {
	if s.repos == nil {
		return views.CountUsage{}
	}
	rows, err := s.repos.ListByNamespace(ctx, ns)
	if err != nil {
		log.ErrorContext(ctx, "namespace repo count; no repo row", "ns", ns, "err", err)
		return views.CountUsage{}
	}
	return countUsage(len(rows), ent.MaxRepos, ent.AllowsAnotherRepo, capKnown, enforced)
}

// memberCountUsage is the private-repo access row, counted by the same
// account/members walk the collaborator gate runs.
//
// ERROR HANDLING DIVERGES FROM THE GATE ON PURPOSE, exactly as
// NamespaceStorage's does. namespaceMemberSet reads an incomplete count as
// ALLOW, because a failed read must never cost someone a collaborator add. A display cannot borrow that: an under-count rendered as
// "2 of 3" tells a namespace it has a slot free when it may not, so an
// incomplete walk renders no row at all.
func (s *Server) memberCountUsage(ctx context.Context, ns string, ent plans.Entitlements, capKnown, enforced bool) views.CountUsage {
	set, err := s.memberCounter().NamespaceMembers(ctx, ns)
	if err != nil {
		log.WarnContext(ctx, "namespace member count incomplete; no member row", "ns", ns, "err", err)
		return views.CountUsage{}
	}
	return countUsage(len(set), ent.MaxMembers, ent.AllowsAnotherMember, capKnown, enforced)
}

// seatCountUsage is the org-membership row, and renders only for an ORG
// namespace: seatQuotaExceeded is the gate on the org settings add-member
// form, and a personal namespace has no membership rows for it to count. A
// user namespace therefore gets no seat row rather than a hardcoded "1".
//
// A failed CountByOrg renders NO row, which is the opposite of the gate's
// answer to the same failure (seatQuotaExceeded treats a failed read as "cap
// reached", so an error cannot widen quota). Both are right at their own seam:
// refusing on doubt is safe, telling a user they are full on doubt is not.
func (s *Server) seatCountUsage(ctx context.Context, ns string, ent plans.Entitlements, capKnown, enforced bool) views.CountUsage {
	if s.orgNamespaces == nil || s.orgMembers == nil {
		return views.CountUsage{}
	}
	if _, found := s.orgNamespaces.ByHandle(ctx, ns); !found {
		return views.CountUsage{}
	}
	n, err := s.orgMembers.CountByOrg(ctx, ns)
	if err != nil {
		log.ErrorContext(ctx, "org seat count; no seat row", "ns", ns, "err", err)
		return views.CountUsage{}
	}
	return countUsage(n, ent.MaxMembers, ent.AllowsAnotherMember, capKnown, enforced)
}

// countUsage assembles one row from a completed count and its cap.
//
// allowsAnother is the tier's OWN predicate (AllowsAnotherRepo,
// AllowsAnotherMember) rather than a comparison restated here, so AtLimit and
// the gate's refusal cannot drift apart. Note the boundary: the count rails
// refuse AT the cap (strict `current < max`), where the storage pool trips
// STRICTLY OVER it -- which is why this field is AtLimit and StorageUsage's is
// Over. They are not the same question.
//
// An unverifiable cap drops the DENOMINATOR, not the row. The count itself was
// really measured and is true under every tier; printing the free ceiling
// beside it because a tier read hiccupped would mark a Pro namespace as full
// on the strength of a DB error. Unlimited lands in the same place, for the
// simpler reason that there is no ceiling to show.
func countUsage(used, max int, allowsAnother func(int) bool, capKnown, enforced bool) views.CountUsage {
	u := views.CountUsage{Known: true, Used: strconv.Itoa(used), Enforced: enforced}
	if !capKnown || max == plans.Unlimited {
		return u
	}
	u.Limit = strconv.Itoa(max)
	u.Percent = countPercent(used, max)
	u.AtLimit = !allowsAnother(used)
	u.Over = used > max
	return u
}

// countPercent is the count rails' meter width. It delegates to
// storagePercent so the clamping rules (over the cap reads as a full bar, a
// non-positive cap reads as full rather than dividing by zero) are written
// once and cannot diverge between the two surfaces.
func countPercent(used, max int) int {
	return storagePercent(int64(used), int64(max))
}
