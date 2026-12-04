// Package billing is the seam for "what plan does this namespace effectively
// have, and is it writable". Every enforcement site (git receive-pack, the
// JSON API, UI write paths, review landing, GitHub sync gating) asks
// Resolver rather than re-deriving it. Resolver reads a namespace's owner,
// stored tier and grace deadline in one read of a StateSource (the Store)
// and folds them into an Effective plan; ReadOnlyReason and the trial
// checks (trial.go) build on that. The package also holds the Stripe
// client, the billing tables' Store and the webhook and reconcile paths
// that write them.
package billing

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// StateSource reads, in one read, everything Effective needs for a
// namespace. Implemented by *billing.Store over the app database.
type StateSource interface {
	PlanState(ctx context.Context, ns string) (PlanState, error)
}

// PlanState is a namespace's plan as one read gives it.
type PlanState struct {
	// OwnerFound is whether a user or an org has the namespace's handle;
	// a namespace that is neither is free (plans.ErrNamespaceNotFound).
	OwnerFound bool
	// Tier is the stored tier of the namespace's owner, TierFree with
	// none or with no owner.
	Tier plans.Tier
	// GraceEnds is the payment-failure grace deadline of the subscriptions
	// billed to the namespace's current customer: zero for no window.
	GraceEnds time.Time
}

// Effective is the resolved plan state for a namespace.
type Effective struct {
	Tier      plans.Tier
	Ent       plans.Entitlements
	InGrace   bool      // payment failed, entitlements still held
	GraceEnds time.Time // zero unless InGrace
	// TierUnknown is true when the stored tier could not be READ (a real
	// lookup failure, not an unprovisioned namespace, which is a legitimate
	// free). Ent still carries the free entitlements, so a gate that ignores
	// this field keeps its fail-closed-to-free behaviour unchanged, which is
	// what every WIDENING gate wants: an unreadable plan must not let a
	// namespace create a 6th repo or add an 11th member.
	//
	// TWO CALLERS DO CONSULT IT, and both are cases where a free-shaped
	// answer would be a confident lie rather than a safe default: a DISPLAY
	// declines to print a cap the server could not verify (#229), and
	// ReadOnlyReason declines to freeze a namespace whose plan it could not
	// read (#234).
	TierUnknown bool
}

// Resolver computes a namespace's effective plan state from one read of
// its StateSource.
type Resolver struct {
	// state answers the owner, the tier and the grace deadline; the
	// deadline counts only with grace.
	state StateSource
	grace bool
	// memo makes Effective answer a request's repeats from its memo
	// (Memoized).
	memo bool
	// cache, when set, keeps Effective's answers across requests (Cached).
	cache *entitycache.Cache
	// trials, when set (WithTrials), holds the private-repo trial clock
	// PrivateRepoReadOnlyReason reads; trialOn is the admin's switch for
	// it (settings.PrivateTrial), read on every check.
	trials  TrialSource
	trialOn func() bool
	// id names the resolver's sources in the cache: its copies share it,
	// another resolver (the hook node's, which reads no grace) does not.
	id uint64
}

// resolverIDs hands each NewResolver its id.
var resolverIDs atomic.Uint64

// NewResolver resolves a namespace with one read of s. The grace deadline
// that read returns counts only with grace, so the hook node's resolver,
// built without it, ignores the deadline.
func NewResolver(s StateSource, grace bool) *Resolver {
	return &Resolver{state: s, grace: grace, id: resolverIDs.Add(1)}
}

// Cached returns a copy of r whose Effective, in a request, keeps each
// namespace's answer in the process's cache of app entities
// (entitycache), under the request memo when r is Memoized. A write to the
// tables the answer is read from (the user or org that owns the
// namespace, its plan row, its billing customer and subscriptions) drops
// it, a payment grace that runs out drops it when it does, and an answer
// with a read that failed is not kept. The state source must be the Store,
// whose reads those are. A nil cache returns r.
func (r *Resolver) Cached(c *entitycache.Cache) *Resolver {
	if c == nil {
		return r
	}
	cp := *r
	cp.cache = c
	return &cp
}

// effectiveReads are the tables a plan resolution reads: the namespace's
// owner (users or org_namespaces), its plan and its billing.
var effectiveReads = entitycache.Of(entitycache.Users, entitycache.OrgNamespaces, entitycache.AccountPlans,
	entitycache.BillingCustomers, entitycache.BillingSubscriptions)

// cachedEffectiveKind keys a resolver's cached answers by its id.
type cachedEffectiveKind struct{ id uint64 }

// Memoized returns a copy of r whose Effective, in a request that carries
// a memo (reqmemo), resolves each namespace once: the plan's reads (the
// owner, the tier, the grace deadline) run on the first ask and repeats
// get its answer, unless the tier could not be read. A write to the app
// database clears the memo, so a plan changed within the request reads
// fresh. Outside a request it is r.
func (r *Resolver) Memoized() *Resolver {
	c := *r
	c.memo = true
	return &c
}

// effectiveKind keys a resolver's memoized answers, so two resolvers over
// different sources never share one.
type effectiveKind struct{ r *Resolver }

// Effective resolves ns to its stored tier, then folds in grace-period
// state. A failed read degrades to TierFree with TierUnknown set (log and
// never fail the request): a lookup failure must gate like a free account,
// not skip enforcement.
//
// Deterministic semantics:
//
//	stored tier | GraceEnds                | now vs GraceEnds | Effective.Tier | InGrace
//	any         | zero, or grace not read  | -                | stored tier    | false
//	any         | non-zero                 | now < GraceEnds  | stored tier    | true
//	any         | non-zero                 | now >= GraceEnds | free           | false
//
// The grace-expired row is defensive only: the grace sweeper normally flips
// the stored tier to free before this matters.
func (r *Resolver) Effective(ctx context.Context, ns string) Effective {
	if !r.memo {
		return r.cachedEffective(ctx, ns)
	}
	// Effective holds no pointers, slices or maps: it is its own copy. A
	// tier that could not be read is not kept, so the next ask retries it.
	return reqmemo.Load(ctx, reqmemo.Key{Kind: effectiveKind{r}, ID: ns}, func(e Effective) Effective { return e }, func() (Effective, bool) {
		eff := r.cachedEffective(ctx, ns)
		return eff, !eff.TierUnknown
	}, nil)
}

// cachedEffective is effective through the cache, when r has one. An
// answer whose read failed is not kept; one in grace is kept until the
// grace runs out.
func (r *Resolver) cachedEffective(ctx context.Context, ns string) Effective {
	if r.cache == nil {
		return r.effective(ctx, ns)
	}
	return entitycache.Load(ctx, r.cache, entitycache.Lookup[Effective]{
		Key:   entitycache.Key{Kind: cachedEffectiveKind{r.id}, ID: ns},
		Reads: effectiveReads,
		Clone: func(e Effective) Effective { return e },
		Load: func() (Effective, bool) {
			eff := r.effective(ctx, ns)
			return eff, !eff.TierUnknown
		},
		Until: func(e Effective) time.Time {
			if e.InGrace {
				return e.GraceEnds
			}
			return time.Time{}
		},
	})
}

// effective resolves ns from one read of r.state. A failed read is a tier
// that could not be read: free, with TierUnknown set. A namespace no user
// or org owns is a known free (PlanState reads it as TierFree).
func (r *Resolver) effective(ctx context.Context, ns string) Effective {
	st, err := r.state.PlanState(ctx, ns)
	if err != nil {
		log.ErrorContext(ctx, "billing: plan state", "ns", ns, "err", err)
		return Effective{Tier: plans.TierFree, Ent: plans.For(plans.TierFree), TierUnknown: true}
	}
	if !r.grace {
		return Effective{Tier: st.Tier, Ent: plans.For(st.Tier)}
	}
	return withGrace(st.Tier, st.GraceEnds)
}

// withGrace is the effective plan of a stored tier under a grace deadline
// (zero for none).
func withGrace(tier plans.Tier, graceEnds time.Time) Effective {
	if graceEnds.IsZero() {
		return Effective{Tier: tier, Ent: plans.For(tier)}
	}
	if time.Now().Before(graceEnds) {
		return Effective{Tier: tier, Ent: plans.For(tier), InGrace: true, GraceEnds: graceEnds}
	}
	// Grace expired: fall back to free. Defensive: the grace sweeper
	// normally flips the stored tier before this branch is reachable.
	return Effective{Tier: plans.TierFree, Ent: plans.For(plans.TierFree)}
}

// UsageSource reports the consumption the read-only verdict is computed
// from. Implemented by the httpapi server and by the hook node.
//
// IT CARRIES ONE MEASUREMENT, NOT THREE. It used to also report the repo
// count and the namespace member count, back when any over-cap condition
// froze the namespace. Since #223 only the storage pool does (see
// ReadOnlyReason), so a count on this interface would be a number nothing
// reads. The count caps are enforced where the offending action is taken,
// against the registry and the member set directly.
type UsageSource interface {
	// NamespaceStorageBytes is the namespace's storage pool consumption: the
	// on-disk bytes of every repo under it, public and private alike (#215).
	// Implementations return 0 rather than an error when the measurement
	// cannot be completed, so a failed directory read can never freeze a
	// namespace.
	NamespaceStorageBytes(ctx context.Context, ns string) int64
}

// Limit names the entitlement a namespace has outrun.
//
// Storage is the only limit that freezes a whole namespace (#223); the
// trial freezes only its private repos (trial.go). A future "your growth is
// capped" notice is a different fact from "this is frozen" and wants its
// own type, not a count value added here.
type Limit string

const (
	LimitStorage Limit = "storage"
	// LimitTrial: the namespace's trial of private repos ended on the free
	// plan, so its private repos are read-only. Set only by
	// PrivateRepoReadOnlyReason.
	LimitTrial Limit = "trial"
)

// ReadOnlyReason says WHICH entitlement put a namespace into read-only and by
// how much it is over. It exists because a bare "you are over your plan
// limits" is not actionable: a user who is over on storage needs to be told
// storage, and by how much, so they know what to delete or how far to
// upgrade. Overage is Used-Max, always positive for a reason that exists.
type ReadOnlyReason struct {
	Limit Limit
	// Namespace and TrialEnded are set for LimitTrial: whose trial it was
	// and when it ended.
	Namespace  string
	TrialEnded time.Time
	// Used and Max are in the limit's natural unit. Since #223 storage is
	// the only limit that freezes a namespace, so that unit is always
	// bytes. Rendering (and byte formatting) belongs to the caller.
	Used int64
	Max  int64
}

// Over is how far past the limit the namespace is.
func (r ReadOnlyReason) Over() int64 { return r.Used - r.Max }

// Clause is the limit phrase, without a subject or a trailing period, so a
// caller can drop it into whatever sentence its surface needs: "this
// namespace is <Clause()> and is read-only".
//
// It lives here rather than at each refusal site because there are four of
// those (the transport 403, the pre-receive hook rejection, the landing 402
// and the analytics property) and a copy of the switch at each one is four
// wordings of one fact that drift independently. Nil-receiver safe: a nil
// reason renders the generic phrase, which is what a refusal recorded before
// the limit was identified should say.
func (r *ReadOnlyReason) Clause() string {
	if r == nil {
		return "over its plan limits"
	}
	switch r.Limit {
	case LimitStorage:
		return "over its plan storage quota"
	case LimitTrial:
		return "past its trial of private repos"
	default:
		return "over its plan limits"
	}
}

// Detail is the quantified line that follows the clause on a multi-line
// surface: "Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over)". Returns "" for
// a nil reason or an unknown limit, which callers must read as "print no
// detail line" rather than printing an empty one.
func (r *ReadOnlyReason) Detail() string {
	if r == nil {
		return ""
	}
	switch r.Limit {
	case LimitStorage:
		return fmt.Sprintf("Storage used: %s of %s (%s over)",
			FormatBytes(r.Used), FormatBytes(r.Max), FormatBytes(r.Over()))
	default:
		return ""
	}
}

// DetailInline is the same numbers phrased to sit after a colon inside one
// sentence, for the JSON-API surfaces that render a single "message" field
// inline: "3.0 GiB used of 2.0 GiB (1.0 GiB over)". Same "" contract as
// Detail.
//
// It is a separate method rather than a transformation of Detail because the
// storage phrasing genuinely differs (the unit trails the number inline and
// leads it on its own line), and because these strings are already shipped:
// deriving one from the other by string surgery would be a silent way to
// change wording a user has seen.
func (r *ReadOnlyReason) DetailInline() string {
	if r == nil {
		return ""
	}
	switch r.Limit {
	case LimitStorage:
		return fmt.Sprintf("%s used of %s (%s over)",
			FormatBytes(r.Used), FormatBytes(r.Max), FormatBytes(r.Over()))
	default:
		return ""
	}
}

// FormatBytes renders n as a short binary-unit string ("512.0 MiB").
func FormatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// ReadOnly reports whether the namespace is frozen for writes. STRICTLY
// over: a namespace sitting exactly at its storage pool is not over it and
// stays writable.
func (r *Resolver) ReadOnly(ctx context.Context, ns string, u UsageSource) bool {
	return r.ReadOnlyReason(ctx, ns, u) != nil
}

// ReadOnlyReason is ReadOnly with the offending limit named. Nil means
// writable.
//
// ONLY THE STORAGE POOL FREEZES A NAMESPACE (#223). Being over a COUNT cap
// refuses the action that would grow the count, not every write:
//
//	over this  | what is refused
//	-----------+------------------------------------------------------
//	storage    | pushes. Accepting more bytes is the one thing we
//	           | cannot do, so this is the only true freeze.
//	repo count | creating another repo (httpapi.repoQuotaExceeded).
//	           | Pushes to the repos that exist are untouched.
//	members    | adding another member (seatQuotaExceeded on the org
//	           | settings surface, collabQuotaExceeded on a private
//	           | repo). Existing members keep working.
//
// The rationale is that a cap is there to stop growth past the tier, not to
// revoke access someone already had. A team that adds an 11th member should
// be told it cannot add an 11th member; taking away everyone's ability to
// push is a punishment for a growth event, and on a cap TIGHTENING it is a
// punishment for something the customer never did at all.
//
// The count caps are therefore enforced at the action, against the registry
// and the member set directly, and are deliberately absent from UsageSource.
func (r *Resolver) ReadOnlyReason(ctx context.Context, ns string, u UsageSource) *ReadOnlyReason {
	eff := r.Effective(ctx, ns)
	// A PLAN WE COULD NOT READ NEVER FREEZES A NAMESPACE (#234). Effective
	// degrades to free entitlements when the tier lookup fails, which is the
	// right default for a WIDENING decision -- an unreadable plan must not
	// let someone create a 6th repo or add an 11th member -- but it is the
	// wrong one here. Applied to this gate it means one transient database
	// error evaluates a Pro or Enterprise namespace against FREE numbers and
	// stops a paying customer's pushes, citing a quota they never agreed to.
	//
	// Refusing to widen on an unreadable plan and freezing existing writes on
	// one are different orders of harm, and only the first is defensible. So
	// this fails OPEN, like every other unmeasurable input at this seam:
	// NamespaceStorageBytes returns 0 when the walk fails,
	// NamespaceMemberCount returned 0, importOverNamespacePool answers "not
	// over". A plan we cannot read is exactly as unmeasurable as bytes we
	// cannot count.
	if eff.TierUnknown {
		log.WarnContext(ctx, "billing: tier unreadable; read-only check fails open", "ns", ns)
		return nil
	}
	// Storage pool (#215). Uses the entitlement's own predicate so the
	// at-the-number semantics match the plans package rather than being
	// re-derived here.
	if n := u.NamespaceStorageBytes(ctx, ns); !eff.Ent.AllowsStorageBytes(n) {
		return &ReadOnlyReason{Limit: LimitStorage, Used: n, Max: eff.Ent.MaxStorageBytes}
	}
	return nil
}
