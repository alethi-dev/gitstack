package store

// A review's summary (docs/design/2026-10-24-storage-performance.md, The
// review data schema): what its op log folds to for the pages that list
// reviews, kept beside the log and rewritten in the transaction of every
// op append, so a page reads it rather than replaying the log. The fold is
// projection.Summarize; the op log stays the truth, and a rebuild from it
// (reviewdb's summary check) fixes a summary that drifts.

// Summary is one review's open-thread count and each reviewer's LGTM, as
// the projection's folds leave them.
type Summary struct {
	// OpenThreads counts the review's unresolved threads, with
	// auto-unresolve applied (projection.OpenThreads).
	OpenThreads int `json:"open_threads"`
	// LGTMs is each reviewer's latest LGTM op, withdrawn ones included,
	// sorted by reviewer.
	LGTMs []SummaryLGTM `json:"lgtms,omitempty"`
}

// SummaryLGTM is one reviewer's current LGTM on a review (projection.LGTM).
type SummaryLGTM struct {
	// Reviewer is whose LGTM it is: the op's author, or the reviewer a
	// system op withdrew it for.
	Reviewer string `json:"reviewer"`
	// Withdrawn is true when the latest LGTM op withdrew it.
	Withdrawn bool `json:"withdrawn"`
	// Patchset is the patchset the latest lgtm_given named, kept through a
	// withdrawal; 0 when none was ever given.
	Patchset int `json:"patchset"`
	// At, OpID and ClientKind are the latest LGTM op's created_at (as
	// written), op_id and client_kind.
	At         string `json:"at"`
	OpID       string `json:"op_id"`
	ClientKind string `json:"client_kind,omitempty"`
}

// PatchsetTip is one patchset row's tip, for the dangling patchset scan.
type PatchsetTip struct {
	ReviewID string
	Num      int
	TipSHA   string
}

// SummaryCheck is what a check of the stored summaries against their op
// logs found (reviewdb's CheckSummaries, `gsadmin reviews check-summaries`).
type SummaryCheck struct {
	// Repos and Reviews count what was compared: every repo with review
	// data, every review with ops or a stored summary.
	Repos   int `json:"repos"`
	Reviews int `json:"reviews"`
	// Drift lists each review whose stored summary is not its op log's
	// fold, in repo then review order.
	Drift []SummaryDrift `json:"drift"`
	// Fixed is true when the check also rewrote every drifted summary
	// from its op log.
	Fixed bool `json:"fixed"`
}

// SummaryDrift is one review whose stored summary differs from the fold
// of its op log.
type SummaryDrift struct {
	// Repo is the repo's id (the key of its review rows); Name its
	// ns/name when the server could tell.
	Repo     string `json:"repo"`
	Name     string `json:"name,omitempty"`
	ReviewID string `json:"review_id"`
	// Want is the op log's fold, nil when the review has no ops (a stored
	// summary is left over); Got is what is stored, nil when nothing is.
	Want *SummaryState `json:"want,omitempty"`
	Got  *SummaryState `json:"got,omitempty"`
}

// SummaryState is a summary with the op version it was taken at.
type SummaryState struct {
	OpsSeq int64 `json:"ops_seq"`
	Summary
}
