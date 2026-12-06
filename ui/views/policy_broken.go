package views

// PolicyBroken is a base branch whose policy.star push(p) failed on its
// newest update (docs/design/2026-12-05-policy-star-checks.md, "Policy
// broken"). While it shows, nothing ran on that update and no failure on
// the branch reverts anything; the next good evaluation clears it. Nil on
// a page means the branch is fine.
type PolicyBroken struct {
	// Error is the script's error as policyscript renders it
	// (".gitstack/policy.star:5:29: unknown binary op: list + NoneType").
	Error string
	// Line is the failing line's number in .gitstack/policy.star, 0 when
	// the error names none; Source is that line's text.
	Line   int
	Source string
	// FileURL is the code browser's page of .gitstack/policy.star at the
	// commit whose script failed, at Line's anchor when there is one.
	FileURL string
	// SHA is the commit the update moved the branch to.
	SHA string
	// ReviewID and ReviewURL are the review that landed the broken script,
	// "" when no review did (a direct push).
	ReviewID  string
	ReviewURL string
}
