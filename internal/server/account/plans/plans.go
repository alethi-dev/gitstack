// Package plans holds GitStack's billing tiers, the entitlement policy each
// tier grants, and the namespace→tier store. A plan attaches to a namespace
// (a user handle or an org handle — the entity that owns a repo).
package plans

// Tier is a billing tier. The zero value is treated as TierFree.
type Tier string

const (
	TierFree Tier = "free"
	TierPro  Tier = "pro"
	TierMax  Tier = "max"
)

// Valid reports whether t is a known tier.
func (t Tier) Valid() bool {
	switch t {
	case TierFree, TierPro, TierMax:
		return true
	}
	return false
}

// Unlimited is the sentinel for "no cap" on a numeric entitlement.
const Unlimited = -1

// Entitlements is what a tier grants. Numeric fields use Unlimited for no cap.
//
// MaxMembers is the only number we SELL: pricing is per private
// collaborator, and public-repo participation is free on every tier. Every
// other number here (repos, storage, sync ops, API rate) is a FAIR-USE
// ceiling: still enforced, so one namespace cannot eat a shared disk or the
// GitHub quota, but never advertised as a tier feature or used to upsell.
// Copy that reports hitting one of them says "contact us", not "upgrade".
type Entitlements struct {
	MaxRepos int // repos per namespace; fair use
	// MaxMembers is the single member entitlement: a member is an account
	// granted access to a namespace's private repos. Free=3 means owner + 2,
	// Pro=10, Enterprise (max) is Unlimited. Personal namespaces never add org
	// members, so on a user namespace this only ever caps private-repo access.
	//
	// This one number is read at two different counting seams on purpose, and
	// the split is load-bearing:
	//
	//   - BILLING counts org members (registry.OrgMemberStore.CountByOrg) and
	//     bills that as the Stripe seat quantity. A repo collaborator who is
	//     not an org member is not billed.
	//   - ACCESS counts the NAMESPACE's members: every distinct account that
	//     can reach ANY of the namespace's PRIVATE repos, unioned across all
	//     of them (account/members.Counter). Ten members means ten accounts
	//     across the namespace, not ten per repo. It covers the namespace
	//     owner, the grants on each private repo (readers
	//     included), and org members, who reach every org private repo
	//     through authz.isOrgMember without appearing in any collab list.
	//     Site admins are staff and never count. Public-repo participation is
	//     never counted, on any tier.
	//
	// Both seams cap at MaxMembers, so the product story stays "N members".
	// The counts can still disagree: a repo collaborator who is not an org
	// member consumes access without being billed. On an org with at least
	// one private repo the access count is a superset of the billing count,
	// so the org add-member gate is logically implied by the access gate;
	// both are kept because they fire on different surfaces. Merging them
	// into one count would change what we bill.
	MaxMembers int

	// MaxStorageBytes is the namespace-wide storage POOL: the sum of every
	// repo's on-disk bytes under the namespace. Free 1 GiB, Pro 20 GiB
	// pooled across its repos, Enterprise Unlimited. Fair use: sized to the
	// disk we run on, not a selling point.
	//
	// MaxRepoStorageBytes is the cap ONE repo may reach on its own: Free
	// 500 MiB, Pro 2 GiB, Enterprise Unlimited. Fair use, like the pool.
	//
	// Both count git objects and, once the server grows an LFS store, LFS
	// objects: account/storage measures whatever is on disk under the bare
	// repo, and the standard LFS layout puts its objects there.
	//
	// NEITHER IMPLIES THE OTHER. Each catches a case the other misses:
	//
	//   - Three 400 MiB repos on Free are 1.2 GiB pooled (over the 1 GiB
	//     pool) while no single repo is near the 500 MiB per-repo cap.
	//   - One 700 MiB repo on Free is over the 500 MiB per-repo cap while
	//     the namespace is still inside its 1 GiB pool.
	//
	// They also differ in BLAST RADIUS, which is why they are enforced at
	// different seams rather than merged into one number. Busting the pool
	// makes the whole namespace read-only (it rides the billing read-only
	// rail, so it also lights the console banner); busting one repo's cap
	// refuses pushes to that repo only and leaves its siblings writable.
	//
	// UNITS: these are binary units (GiB/MiB) while the published table says
	// "GB"/"MB". 1 GiB > 1 GB and 500 MiB > 500 MB, so every tier gets at
	// least the advertised allowance and nobody is shortchanged by the
	// rounding; it also keeps these numbers in the units the refusal
	// messages print.
	//
	// BOUNDARY SEMANTICS DIFFER ON PURPOSE. The POOL trips STRICTLY over: a
	// namespace sitting exactly at MaxStorageBytes stays writable, which is
	// what AllowsStorageBytes encodes and what matches the repo-count and
	// member-count rails. The PER-REPO cap trips AT OR OVER: a repo sitting
	// exactly at MaxRepoStorageBytes can no longer accept a content push.
	// There is no predicate for the per-repo side because that gate is not a
	// yes/no, it is budget arithmetic in httpapi.receivePackCap, which
	// computes the REMAINING budget as cap minus current size and refuses
	// once that budget reaches zero. Read receivePackCap for the
	// enforcement; do not add a predicate here that restates it, because a
	// bool cannot carry the budget the pack-size ceiling is tightened to.
	MaxStorageBytes     int64
	MaxRepoStorageBytes int64

	// MonthlySyncOps caps SYNC OPERATIONS per namespace per calendar month
	// (UTC), the ceiling published on /docs/limits: Free 10,000, Pro 200,000,
	// Enterprise (max) custom, modelled as Unlimited.
	//
	// A sync operation is one unit of inbound history movement. The docs
	// enumerate two, and the meter counts both against this one number
	// (account/syncmeter):
	//
	//   - one push        — one successful git-receive-pack
	//   - one mirror event — one inbound GitHub webhook that resolves to a
	//     repo in this namespace
	//
	// NOT a meter, a CEILING. Crossing it throttles further sync operations
	// until the month bucket rolls; it is never billed as overage, and
	// nothing is deleted. READS ARE NEVER GATED by it — clone, fetch, and
	// every JSON read stay available on an over-quota namespace, because the
	// point of the cap is to bound write amplification, not to hold source
	// hostage.
	//
	// SIZING, worth stating because the unit is coarser than it looks:
	// one gs push is ONE operation regardless of how many reviews it
	// carves or how many patchsets it uploads, so Free's 10,000 is
	// 10,000 pushes a month for every workflow shape, stacked or not.
	// Inbound GitHub mirror events draw on the same number, and on a
	// busy mirrored repo they are the larger share.
	MonthlySyncOps int

	// APIRequestsPerMinute caps JSON API requests per minute, the rate
	// published on /docs/limits: Free 60, Pro 300, Enterprise (max) custom,
	// modelled as Unlimited. Burst equals the per-minute number: a client may
	// spend the whole minute's budget at once and then refills at the
	// per-minute rate.
	//
	// UNLIKE every other entitlement here, this one is keyed by the ACCOUNT
	// (the acting user), not by the namespace a request touches: the rate is
	// the most generous among the account's own personal namespace and every
	// org it is a member of (any role), with Unlimited beating any number.
	// So a free account in a Pro org gets Pro's rate for all of its token
	// traffic, whichever namespace a request touches. All of an account's
	// tokens draw from the one pool, so minting a second token buys no extra
	// throughput. See httpapi.Server.apiEntitlements.
	//
	// SCOPE, load-bearing: it applies ONLY to requests authenticated by a
	// token credential (Bearer / Basic, i.e. the gs CLI and agent tokens).
	// Cookie-session browser traffic is exempt on purpose: the web UI's diff
	// viewer fans out one request per changed file and must not drain the
	// account's CLI budget. The git smart-HTTP transport is also exempt; it
	// is bounded by its own concurrency governor (httpapi.gitGovernor), and
	// the auth surfaces keep their per-IP limiters. Enforced by httpapi's
	// apiRateLimit middleware behind GITSTACK_PLAN_ENFORCE and the
	// site-admin bypass, like every other plan gate.
	APIRequestsPerMinute int
}

// Byte-size shorthands for the storage entitlements below.
const (
	gib int64 = 1 << 30
	mib int64 = 1 << 20
)

// For returns the entitlements for a tier. Unknown tiers fall back to free.
func For(t Tier) Entitlements {
	switch t {
	case TierPro:
		return Entitlements{
			MaxRepos: 1000, MaxMembers: 10,
			MaxStorageBytes: 20 * gib, MaxRepoStorageBytes: 2 * gib,
			MonthlySyncOps: 200_000, APIRequestsPerMinute: 300,
		}
	case TierMax:
		return Entitlements{
			MaxRepos: Unlimited, MaxMembers: Unlimited,
			MaxStorageBytes: Unlimited, MaxRepoStorageBytes: Unlimited,
			MonthlySyncOps: Unlimited, APIRequestsPerMinute: Unlimited,
		}
	default:
		return Entitlements{
			MaxRepos: 100, MaxMembers: 3,
			MaxStorageBytes: 1 * gib, MaxRepoStorageBytes: 500 * mib,
			MonthlySyncOps: 10_000, APIRequestsPerMinute: 60,
		}
	}
}

// AllowsStorageBytes reports whether `used` bytes fit inside the namespace
// storage pool. Sitting exactly AT the pool still fits: like the repo and
// member caps, the read-only rail trips only STRICTLY over (see
// billing.Resolver.ReadOnly), so landing precisely on the number does not
// freeze a namespace.
func (e Entitlements) AllowsStorageBytes(used int64) bool {
	return e.MaxStorageBytes == Unlimited || used <= e.MaxStorageBytes
}

// AllowsAnotherRepo reports whether a namespace that currently owns `current`
// repos may create one more.
func (e Entitlements) AllowsAnotherRepo(current int) bool {
	return e.MaxRepos == Unlimited || current < e.MaxRepos
}

// AllowsAnotherMember reports whether a namespace that currently has `current`
// members may add one more. Callers supply the count from whichever seam they
// gate: org membership for the billing-facing add-member surfaces, distinct
// private-repo users (owner included) for the access-facing ones. See the
// MaxMembers doc for why one entitlement serves both.
func (e Entitlements) AllowsAnotherMember(current int) bool {
	return e.MaxMembers == Unlimited || current < e.MaxMembers
}

// AllowsAnotherSyncOp reports whether a namespace that has already spent
// `used` sync operations this month may perform one more. Deliberately shaped
// like AllowsAnotherRepo (strict <) rather than <=: the caller asks BEFORE
// doing the work, so at used == MonthlySyncOps the ceiling is already spent
// and the answer is no.
func (e Entitlements) AllowsAnotherSyncOp(used int) bool {
	return e.MonthlySyncOps == Unlimited || used < e.MonthlySyncOps
}

// AllowsMemberCount reports whether `count` members may coexist. Unlike
// AllowsAnotherMember, this is the "does the current set fit" check used when
// an existing set of users comes under the cap all at once (a public repo being
// flipped private), rather than when adding one more.
func (e Entitlements) AllowsMemberCount(count int) bool {
	return e.MaxMembers == Unlimited || count <= e.MaxMembers
}
