package aggregate

// PatchsetRef holds the SHAs needed to compute and ETag a per-file diff for a
// single patchset, resolved without building the full review aggregate.
// BaseBranch carries the review's base branch so a bottom-of-stack patchset
// (BaseSHA="") can resolve its effective base as merge-base(tip, base branch).
type PatchsetRef struct {
	BaseSHA     string
	TipSHA      string
	BaseTreeSHA string
	TipTreeSHA  string
	BaseBranch  string
}
