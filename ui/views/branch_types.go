package views

// BranchStack is the branch-view aggregate consumed by branch.templ. Reviews
// are ordered bottom-up (position 1 first, HEAD last), mirroring the deleted
// React BranchStackView. HasManifest is false when the branch has no manifest
// ref yet (newly pushed, no `gs review create`).
type BranchStack struct {
	BranchName  string
	BaseBranch  string
	Reviews     []OpenReviewRow
	Uncovered   UncoveredCommitSegment
	HasManifest bool
	// Description is the stack-level description for this branch's review
	// stack (issue #104): raw markdown plus its sanitized rendering. It is
	// branch-scoped server state, independent of any single review, so
	// split/fold/reorder never lose it. CanEditDescription gates the edit
	// affordance to viewers with write access.
	Description        string
	DescriptionHTML    string
	CanEditDescription bool
	// ReadyThrough is the stack's top ready review, "" when nothing is
	// ready; each row's Ready says whether it is at or below that line
	// (docs/design/2026-12-05-policy-star-checks.md, The ready line).
	ReadyThrough string
}
