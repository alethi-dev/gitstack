package store

// History on every base branch is linear: a land puts commits on top of the
// base, never a merge commit. Two land kinds remain, squash (the default)
// and rebase. MergeKindMerge survives only to read the reviews that landed
// with a merge commit before that, which still revert with `git revert -m 1`.

// MergeKindRemoved is the refusal code for a request that names the merge
// kind: a land, a review create, or a split.
const MergeKindRemoved = "merge_kind_removed"

// MergeKindRemovedMsg is the refusal message for MergeKindRemoved.
const MergeKindRemovedMsg = "GitStack no longer lands with a merge commit: history on every base branch is linear. " +
	"Use --squash (the default) or --rebase"

// LandKind is the kind a review lands with when the request names none: its
// stored default, except that a review stored with the retired merge kind,
// or with no kind, lands as squash.
func LandKind(stored string) string {
	if stored == MergeKindRebase {
		return MergeKindRebase
	}
	return MergeKindSquash
}

// CheckMergeKind validates a merge kind a request names. "" (each review's
// own kind) and the two land kinds pass. Merge returns MergeKindRemoved, and
// any other value "bad_request", each with its message.
func CheckMergeKind(kind string) (code, msg string, ok bool) {
	switch kind {
	case "", MergeKindSquash, MergeKindRebase:
		return "", "", true
	case MergeKindMerge:
		return MergeKindRemoved, MergeKindRemovedMsg, false
	default:
		return "bad_request", "merge_kind must be squash or rebase", false
	}
}
