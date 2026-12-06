package store

import (
	"context"
	"sync/atomic"
)

// A repo's review rows as a whole: its counters and its delete
// (docs/design/2026-10-20-review-data-in-postgres.md). The review database
// implements RepoAdmin, and the server installs it beside its Chooser
// (UseRepoAdmin) for the operations that act on a repo's rows rather than
// through one handle: a repo's delete and raise-counters after a Postgres
// restore.

// RepoState is a repo's row in the review database.
type RepoState struct {
	// NextReview and NextPush are the review database's counters: the last
	// review and push numbers it handed out (or raised them to).
	NextReview, NextPush int
}

// RepoAdmin is the review database's half of the operations on a repo's
// rows as a whole. Every method is keyed by the repo's ID; a repo with no
// row reads as a zero RepoState.
type RepoAdmin interface {
	// State reads the repo's row.
	State(ctx context.Context, repo Repo) (RepoState, error)
	// DeleteRepo deletes every review row the repo has, its row in
	// review_repos included.
	DeleteRepo(ctx context.Context, repo Repo) error
	// RaiseCounters raises the repo's counters to at least review and push.
	RaiseCounters(ctx context.Context, repo Repo, review, push int) error
	// RenameRecords stamps qual ("ns/name") into every review record of the
	// repo that names another repo, and moves its records version, so
	// readers keyed on it read again: a rename's part in the review data.
	// It reports how many records it changed.
	RenameRecords(ctx context.Context, repo Repo, qual string) (int, error)
	// RecordsVersions returns each repo's Reader.RecordsVersion, in the
	// order asked, in one read for them all: the fingerprint read of a page
	// that shows many repos (the dashboard's facts, search's review index).
	RecordsVersions(ctx context.Context, repos []Repo) ([]string, error)
	// OpenRecords returns each repo's open records (ListReviewRecords with
	// Filter{Status: StatusOpen}), in the order asked, in one read for
	// them all.
	OpenRecords(ctx context.Context, repos []Repo) ([][]Record, error)
	// BranchDescriptionsOf returns each repo's Reader.BranchDescriptions,
	// in the order asked, in one read for them all.
	BranchDescriptionsOf(ctx context.Context, repos []Repo) ([]map[string]*BranchDescription, error)
	// ReadyLinesOf returns each repo's Reader.ReadyLines, in the order
	// asked, in one read for them all.
	ReadyLinesOf(ctx context.Context, repos []Repo) ([]map[string]string, error)
	// ReviewSummariesOf returns, for each repo, Reader.ReviewSummaries of
	// the review ids at the same index, in one read for them all.
	ReviewSummariesOf(ctx context.Context, repos []Repo, reviewIDs [][]string) ([]map[string]Summary, error)
	// LandedRecordsOf returns, for each repo, the records of its reviews
	// that landed as the commit at the same index (ListReviewRecords with
	// Filter{Status: StatusLanded, LandedCommitSHA}), in one read for
	// them all.
	LandedRecordsOf(ctx context.Context, repos []Repo, shas []string) ([][]Record, error)
}

// repoAdmin is the installed RepoAdmin.
var repoAdmin atomic.Pointer[RepoAdmin]

// UseRepoAdmin installs a, and returns a release that puts back the one it
// replaced. The server installs one beside its Chooser; tests install one
// around a package's run.
func UseRepoAdmin(a RepoAdmin) (release func()) {
	prev := repoAdmin.Swap(&a)
	return func() { repoAdmin.CompareAndSwap(&a, prev) }
}

// RepoAdmins returns the installed RepoAdmin, nil when none is: the server
// has no review database wired.
func RepoAdmins() RepoAdmin {
	if a := repoAdmin.Load(); a != nil {
		return *a
	}
	return nil
}
