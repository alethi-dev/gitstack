package views

// BranchStack is a branch's stack read from its manifest: the stack
// overview's rows when no review in it is open. Reviews are ordered
// bottom-up (position 1 first, HEAD last). HasManifest is false when the
// branch has no manifest ref yet (newly pushed, no `gs review create`).
type BranchStack struct {
	BranchName  string
	BaseBranch  string
	Reviews     []OpenReviewRow
	Uncovered   UncoveredCommitSegment
	HasManifest bool
	// Description is the stack-level description for this branch's review
	// stack (issue #104): raw markdown plus its sanitized rendering. It is
	// branch-scoped server state, independent of any single review, so
	// split/fold/reorder never lose it.
	Description     string
	DescriptionHTML string
	// ReadyThrough is the stack's top ready review, "" when nothing is
	// ready; each row's Ready says whether it is at or below that line
	// (docs/design/2026-12-05-policy-star-checks.md, The ready line).
	ReadyThrough string
}

// Draft reports whether r shows as a draft on the stack pages: an open
// review above its stack's ready line.
func (r OpenReviewRow) Draft() bool { return r.Status == "open" && !r.Ready }
