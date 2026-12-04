package plans

import "net/url"

// Feature names the plan gate that refused an action. These strings are wire
// contract twice over: they ride in the 402 plan_required response's "feature"
// detail, which API clients already route on, and in the ?reason= query param
// on the upgrade URL that same response hands back. Renaming one means
// changing both surfaces together, so the constants below are the definition
// and no caller spells a value inline.
type Feature string

const (
	// FeatureRepoLimit: the namespace is at its repo ceiling. A COUNT cap:
	// the offending create is refused and the namespace stays writable.
	FeatureRepoLimit Feature = "repo_limit"
	// FeaturePrivateCollaborators: granting private-repo access would push the
	// namespace past its member cap. Also a COUNT cap, same as above.
	FeaturePrivateCollaborators Feature = "private_collaborators"
	// FeatureNamespaceWritable: the namespace is READ-ONLY because it is over
	// a limit that freezes writes. Since #223 only the storage pool freezes
	// anything, so this is never a count cap, and copy built from it must not
	// claim one. See ui/views.CountUsage for the canonical statement of the
	// count-versus-freeze split.
	FeatureNamespaceWritable Feature = "namespace_writable"
	// FeaturePrivateTrial: the namespace's trial of private repos ended on
	// the free plan, so its private repos are read-only. Sold, not fair use:
	// buying a plan lifts it, and so does making the repo public.
	FeaturePrivateTrial Feature = "private_trial"
)

// FairUse reports whether f is a fair-use ceiling (repo count, storage)
// rather than something a plan sells. Pricing sells members only, so a
// fair-use refusal points at ContactEmail instead of /buy.
func (f Feature) FairUse() bool {
	return f == FeatureRepoLimit || f == FeatureNamespaceWritable
}

// ContactEmail is where a namespace at a fair-use ceiling asks for more.
const ContactEmail = "dev@alethi.dev"

// ParseFeature converts an untrusted string, typically a ?reason= query param,
// into a known Feature. ok is false for anything unrecognized (including ""),
// and the returned Feature is then the zero value. Callers fall back to
// generic copy on !ok; nothing ever renders the string it was handed.
func ParseFeature(s string) (Feature, bool) {
	f := Feature(s)
	switch f {
	case FeatureRepoLimit, FeaturePrivateCollaborators, FeatureNamespaceWritable, FeaturePrivateTrial:
		return f, true
	}
	return "", false
}

// UpgradeURL is the ONE builder for the upgrade destination the product hands
// a blocked or free-tier user: the /buy page, which handles the signed-out
// round trip itself (/login?next=...) so the result is valid regardless of
// auth state.
//
// Both optional halves are HINTS that /buy re-derives rather than trusts. ns
// preselects the namespace picker, and /buy validates it against the viewer's
// own eligible namespaces before honoring it; feature names the limit that was
// hit, and /buy runs it back through ParseFeature before it reaches any copy.
// Empty values are omitted, so UpgradeURL("", "") is a bare "/buy".
//
// Every IN-APP link to /buy routes through here: the API's 402 upgrade_url
// detail, the settings plan card, and the member-cap refusal links. Those were previously hand-built strings kept consistent by a "keep
// in sync" comment, which is exactly the arrangement that drifts.
//
// Fair-use refusals (Feature.FairUse, the git-transport storage and sync
// refusals) never link here: buying Pro is not their remedy, so they name
// ContactEmail instead.
func UpgradeURL(ns string, feature Feature) string {
	q := url.Values{}
	if ns != "" {
		q.Set("ns", ns)
	}
	if feature != "" {
		q.Set("reason", string(feature))
	}
	if len(q) == 0 {
		return "/buy"
	}
	return "/buy?" + q.Encode()
}
