package httpapi

// The namespace storage pool figure the console settings pages render
// (#229). #215 gave the CLI-facing refusals a number; this gives the web
// console one BEFORE the refusal, so a user can see the pool filling instead
// of discovering it from a failed push.

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/ui/views"
)

// NamespaceStorage is ns's storage pool consumption against its plan's cap.
//
// IT MEASURES WITH THE GATE'S OWN COUNTER, not a second estimate: the same
// s.storageCounter() (so the same reported sizes, the same walk and cache for
// a repo with none, the same registry enumeration) that NamespaceStorageBytes
// feeds into the read-only check. A settings page that disagreed with the gate by even one repo would
// send a user to delete the wrong thing.
//
// It does NOT consult planEnforced. The bytes on disk and the tier's
// published cap are both true whether or not GITSTACK_PLAN_ENFORCE is on, and
// this surface exists to be readable BEFORE the flip -- a figure that
// appeared only once enforcement started would repeat exactly the blindness
// this fixes. Whether writes are actually frozen is the read-only banner's
// claim to make, and only it consults the flag.
//
// ERROR HANDLING DIVERGES FROM THE GATE ON PURPOSE. NamespaceStorageBytes
// swallows a failed rollup and returns 0, which reads as "under quota" and
// permits the push -- the correct fail-open answer for an admission check. A
// display cannot borrow that: "0 B of 2.0 GiB" is a confident lie to someone
// deciding which repo to delete. So a failed measurement propagates the error
// and the caller renders no row at all (see views.StorageUsage.Known).
//
// The counter is fail-open in a subtler way too: RepoBytes skips unreadable
// entries and reports (total, nil), so a permission hiccup inside one repo
// yields a silently LOW number with no error. That case is undetectable here
// and is accepted, exactly as the gate accepts it -- undercounting is the
// allowing direction.
func (s *Server) NamespaceStorage(ctx context.Context, ns string) (views.StorageUsage, error) {
	used, err := s.storageCounter().NamespaceBytes(ctx, ns)
	if err != nil {
		return views.StorageUsage{}, err
	}
	u := views.StorageUsage{Known: true, Used: billing.FormatBytes(used)}
	max, known := s.storageCap(ctx, ns)
	if !known || max == plans.Unlimited {
		// No denominator and no meter. For an Enterprise namespace "1.2 GiB
		// used" is the whole truth. For a cap we could not verify it is the
		// only thing still true: the bytes are measured, the ceiling is not,
		// and an unverifiable ceiling renders like NO ceiling, never like the
		// free ceiling -- printing "40.0 GiB of 2.0 GiB" with a red meter and
		// an upgrade CTA at a Pro namespace whose tier read hiccupped is the
		// wrong-but-plausible number #229 exists to refuse.
		return u, nil
	}
	u.Limit = billing.FormatBytes(max)
	u.Percent = storagePercent(used, max)
	// Strictly over, matching plans.Entitlements.AllowsStorageBytes: a
	// namespace sitting exactly at its cap is not over and stays writable.
	u.Over = used > max
	return u, nil
}

// storageCap is entitlementsForNamespace's MaxStorageBytes plus the one
// bit that seam swallows: whether the tier behind it was actually read.
// A cap we could not verify is not rendered as a denominator (#229).
func (s *Server) storageCap(ctx context.Context, ns string) (int64, bool) {
	ent, known := s.entitlementsForDisplay(ctx, ns)
	return ent.MaxStorageBytes, known
}

// storagePercent is used/max as a whole percent, clamped to [0,100] because
// the value only ever sets a meter's width. The overage itself is carried by
// StorageUsage.Over, so clamping loses nothing a caller needs. A zero or
// negative cap yields 100 rather than dividing by zero: no configured tier
// has one, and a namespace whose cap is zero is full by definition.
func storagePercent(used, max int64) int {
	if max <= 0 {
		return 100
	}
	if used <= 0 {
		return 0
	}
	pct := int(used * 100 / max)
	if pct > 100 {
		return 100
	}
	return pct
}
