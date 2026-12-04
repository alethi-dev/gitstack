package views

import (
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
)

// BillingState is the settings pages' view of a namespace's billing
// lifecycle: tier, who manages it, seat count, and Stripe portal
// availability. Populated by httpapi.Server.BillingState (composing the
// effective-plan resolver, plans.Store.Info, and the billing store) --
// kept as a plain DTO so no Stripe SDK types ever reach ui/views.
type BillingState struct {
	Tier        string // "free" | "pro" | "max"
	ManagedBy   string // "manual" | "stripe"
	Seats       int    // current billable seats (1 for personal)
	InGrace     bool
	GraceEnds   string // human date, e.g. "July 31, 2026"; "" unless InGrace
	PeriodEnd   string // "" when unknown
	HasCustomer bool   // portal available
}

// StorageUsage is the namespace storage pool figure the settings pages show
// (#229). A repo-count or member-count freeze is self-evident from lists the
// console already renders; a storage freeze is invisible, so without this the
// only way to learn how full the pool is was to attempt a git push and read
// stderr.
//
// Used and Limit arrive PREFORMATTED from the server, rendered by
// billing.FormatBytes -- the same helper that writes the transport 403's
// numbers -- so one measurement can never be printed two ways. ui/views does
// no byte arithmetic.
//
// KNOWN IS THE LOAD-BEARING FIELD. The storage counter is fail-open: a
// degraded directory read returns a partial total rather than an error, and
// an errored rollup returns a partial total ALONGSIDE one. The gate reads a
// failed measurement as zero (which allows the push); a settings page cannot
// do that, because "0 B of 2.0 GiB" is a confident lie to someone deciding
// what to delete. So a failed measurement sets Known=false and the whole row
// renders nothing. No number beats a wrong number here.
type StorageUsage struct {
	// Known is false when the measurement could not be completed. The row is
	// then omitted entirely rather than shown with a placeholder.
	Known bool
	// Used is the pool consumption, e.g. "1.2 GiB".
	Used string
	// Limit is the tier's pool cap, e.g. "2.0 GiB". Empty on an unlimited
	// tier (Enterprise), which renders the used figure with no denominator
	// and no meter.
	Limit string
	// Percent is Used/Limit CLAMPED TO 100 for the meter's width. It is a
	// display value only: read Over, never Percent, to ask whether the
	// namespace is past its cap.
	Percent int
	// Over is true when consumption strictly exceeds the cap -- the same
	// direction plans.Entitlements.AllowsStorageBytes uses, so a namespace
	// sitting exactly at its cap reads as not over here and stays writable
	// there.
	Over bool
}

// NamespaceCounts is the count half of the settings usage rows (#241): the
// repo, private-repo-member, and org-seat figures a namespace is measured
// against by the gates that refuse a repo create or a member add.
//
// The three are separate rows because they are separate gates over separate
// populations, not three views of one number. Members and Seats even share a
// cap (plans.Entitlements.MaxMembers) while counting different accounts; see
// the block comment above collabQuotaExceeded for why that split is
// load-bearing. Any row may be Known false on its own.
type NamespaceCounts struct {
	// Repos is every repo under the namespace, public and private, against
	// the tier's MaxRepos.
	Repos CountUsage
	// Members is the distinct accounts that can reach any of the namespace's
	// PRIVATE repos, against MaxMembers. Public-repo participation is never
	// counted, on any tier.
	Members CountUsage
	// Seats is org membership rows against the same MaxMembers, the count
	// billing invoices. Known is false on a personal namespace, which has no
	// membership rows and no seat gate.
	Seats CountUsage
	// SyncOps is this calendar month's sync operations (pushes plus inbound
	// mirror events, both kinds summed the way the ceiling charges them)
	// against MonthlySyncOps. Used and Limit are grouped for reading
	// ("18,420" of "200k"). Known is false when no meter is wired or the
	// read failed.
	SyncOps CountUsage
}

// CountUsage is one count row: a namespace count against its plan ceiling.
// It is the counting sibling of StorageUsage and follows the same three rules,
// which were argued for there and hold here for the same reasons:
//
//   - Used and Limit arrive PREFORMATTED. ui/views does no arithmetic.
//   - Known false renders NO row. A count that could not be completed is worse
//     than absent: "2 of 3" invents a free slot that may not exist.
//   - An unverifiable CAP drops the denominator and renders like no ceiling,
//     never like the free ceiling.
//
// Where it deliberately DIFFERS from StorageUsage: the boundary. Storage trips
// strictly over its pool, so a namespace sitting exactly at the cap is fine.
// The count gates trip AT the cap (plans.Entitlements.AllowsAnotherRepo is a
// strict `current < max`), so a namespace exactly at its repo ceiling is
// already refused the next one. Hence AtLimit rather than Over.
//
// It differs in what reaching the ceiling MEANS, too, and this is the
// canonical statement of that: since #223 a count overage refuses the
// offending action (a repo create, a member add) and leaves the namespace
// writable. Storage is the only limit that still freezes anything. So nothing
// on this surface -- no row, no note, no test asserting either -- may borrow
// the read-only banner's vocabulary. #223 removed that banner from the count
// path precisely because it was false.
type CountUsage struct {
	// Known is false when the count could not be completed, or when the rail
	// does not apply to this namespace (seats on a personal namespace). The
	// row is then omitted entirely.
	Known bool
	// Used is the count, e.g. "7".
	Used string
	// Limit is the tier's ceiling, e.g. "10". Empty on an unlimited tier and
	// on a tier the server could not read, both of which render the count
	// with no denominator and no meter.
	Limit string
	// AtLimit is true when the count has REACHED the ceiling, which is when
	// the gate starts refusing: it mirrors !AllowsAnotherRepo /
	// !AllowsAnotherMember rather than restating the comparison. It stays
	// false whenever there is no denominator to compare against.
	AtLimit bool
	// Over is true when the count is strictly PAST the ceiling (a downgrade
	// can leave a namespace there). It only recolors the meter; the copy
	// still speaks through AtLimit, which is also true whenever Over is.
	Over bool
	// Percent is Used/Limit clamped to [0,100] for the meter's width. Display
	// only: read AtLimit, never Percent, to ask whether the ceiling is reached.
	Percent int
	// Enforced reports whether this server actually applies plan limits
	// (GITSTACK_PLAN_ENFORCE). It gates the WORDING, never the figures, and
	// this is the canonical statement of why: the counts and the ceilings are
	// true on either side of the flip, so a surface that appeared only once
	// enforcement started would leave a namespace blind for exactly as long as
	// the blindness mattered. A row may still only say an action is refused
	// where it really is.
	Enforced bool
}

// countFigure is the count line: "7 of 10", or a bare "7" when there is no
// ceiling to show.
func countFigure(u CountUsage) string {
	if u.Limit == "" {
		return u.Used
	}
	return u.Used + " of " + u.Limit
}

// The notes below are the copy a row shows once its count reaches the
// ceiling. Each names the ONE action its own gate refuses and says plainly
// that nothing else changes, which is what CountUsage's not-a-freeze rule
// demands of every note on this surface.
//
// countLimitNote also refuses to claim a refusal on a server that does not
// enforce plans. The figures render either way (see CountUsage.Enforced), but
// "new repositories are refused" is simply untrue while GITSTACK_PLAN_ENFORCE
// is off, so an unenforcing server states the fact and stops there.
//
// The unenforced branch takes a REMEDY rather than stopping at the fact.
// It is the only note that ships today (GITSTACK_PLAN_ENFORCE is off
// everywhere), so it is the one users actually read, and a note that
// states a position with no action is the one shape the storage row
// never took. "Make room", not "get back under it": at the cap the
// namespace is not over anything.
func countLimitNote(u CountUsage, refused, remedy string) string {
	if !u.AtLimit {
		return ""
	}
	if !u.Enforced {
		return "At the plan limit. " + remedy
	}
	return refused
}

func repoCountNote(u CountUsage) string {
	return countLimitNote(u,
		"New repositories are refused until you delete one. Email dev@alethi.dev to raise the limit. Repos you already have keep working.",
		"Delete a repository, or email dev@alethi.dev to raise the limit.")
}

// memberSubtitle is the member rail's permanent explanatory line. The member
// count includes the namespace owner unconditionally (the Free story is
// "you plus 2"), so it reads 1 even on an account with no private repos;
// naming the baseline stops that 1 from being misread as a repo count.
func memberSubtitle(personal bool) string {
	if personal {
		return "You always count as one."
	}
	return "The organization owner always counts as one."
}

func memberCountNote(u CountUsage) string {
	return countLimitNote(u,
		"New access to private repos is refused until you remove someone or upgrade. Everyone who has access now keeps it.",
		"Remove someone from a private repo or upgrade to make room.")
}

// storageFigure is the usage line: "1.2 GiB of 2.0 GiB", or "1.2 GiB used"
// when the tier has no cap. The capped form matches the phrasing of
// billing.ReadOnlyReason.Detail ("Storage used: 1.2 GiB of 2.0 GiB"), so the
// settings page and the read-only banner read as one voice.
func storageFigure(u StorageUsage) string {
	if u.Limit == "" {
		return u.Used + " used"
	}
	return u.Used + " of " + u.Limit
}

// IsFree reports whether the namespace is on the free tier.
func (b BillingState) IsFree() bool { return b.Tier == "free" }

// IsStripeManaged reports whether the namespace's plan follows its Stripe
// subscription (as opposed to a manual/comped grant).
func (b BillingState) IsStripeManaged() bool { return b.ManagedBy == "stripe" }

// billingUpgradeURL is where the free-tier "Upgrade to Pro" button sends the
// caller: /buy with the namespace preselected. No reason param, because these
// are voluntary upgrade buttons rather than a refusal handing the viewer off,
// so there is no limit to name.
//
// Delegates to plans.UpgradeURL, the single builder every /buy link on the
// product goes through, so this can never disagree with the refusal path's URL
// (#224).
func billingUpgradeURL(ns string) string {
	return plans.UpgradeURL(ns, "")
}

// billingSeatWord pluralizes the seat count.
func billingSeatWord(n int) string {
	if n == 1 {
		return "seat"
	}
	return "seats"
}

// planTierLabel maps a stored plan tier to its user-facing label. The internal
// "max" tier is presented as "Enterprise" everywhere in the UI, matching the
// public pricing page; the stored/internal tier string stays "max".
func planTierLabel(tier string) string {
	switch tier {
	case "pro":
		return "Pro"
	case "max":
		return "Enterprise"
	default:
		return "Free"
	}
}
