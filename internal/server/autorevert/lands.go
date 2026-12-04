package autorevert

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Git is the part of the git side the watcher reads: which review landed a
// commit, a land's reviews, commit parents, branch tips and first-parent
// history, and the landing policy files.
type Git interface {
	ResolveRev(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.ResolvedRev, error)
	BranchLog(ctx context.Context, repo gitserver.RepoID, rev string, max int) (gitserver.BranchLog, error)
	ReviewForCommit(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.CommitReview, error)
	ListReviews(ctx context.Context, repo gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error)
	Commits(ctx context.Context, repo gitserver.RepoID, revs []string) ([]gitserver.Commit, error)
	FirstParentNeighbors(ctx context.Context, repo gitserver.RepoID, rev, sha string, max int) (gitserver.Neighbors, error)
	ReadConfig(ctx context.Context, repo gitserver.RepoID, rev string, paths []string) (gitserver.ConfigFiles, error)
	// FileList lists the files a range changes: a red land's, to tell
	// whether it changed what CI setup reads.
	FileList(ctx context.Context, repo gitserver.RepoID, rng gitserver.DiffRange) (gitserver.FileList, error)
}

// Land is one land operation's commits on a base branch, or, with ID ""
// and no Reviews, a commit no land made (pushed to the branch directly,
// or synced from GitHub).
type Land struct {
	ID         string
	BaseBranch string
	// Top is the land's newest commit; Base is the commit before its
	// first.
	Top  string
	Base string
	// Reviews are the reviews it landed, bottom first.
	Reviews []store.Review
	// Revert: every review it landed is a revert (the watcher's own, or a
	// person's gs revert).
	Revert bool
}

// ReviewIDs are the land's reviews, bottom first.
func (l Land) ReviewIDs() []string {
	ids := make([]string, len(l.Reviews))
	for i, r := range l.Reviews {
		ids[i] = r.ReviewID
	}
	return ids
}

// Checks are the required checks the land gate held the land to under a
// policy.star (store.Review.LandedChecks), the union over its reviews,
// which each record alike.
func (l Land) Checks() []string {
	var out []string
	for _, r := range l.Reviews {
		for _, name := range r.LandedChecks {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// isRevert reports whether rev is a revert review: one the watcher authored,
// or one gs revert titled.
func isRevert(rev store.Review) bool {
	return rev.AuthorULID == refs.AutorevertULID || strings.HasPrefix(rev.Title, revertplan.ReviewTitle(""))
}

// landOf is the land that made sha, or a land of sha alone when no land
// did. A review that records no base branch is taken to have landed on
// the repo's base branch (rec.BaseBranch()).
func landOf(ctx context.Context, git Git, rec *registry.Repo, sha string) (Land, error) {
	cr, err := git.ReviewForCommit(ctx, rec.RepoID(), sha)
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		parent, err := firstParent(ctx, git, rec, sha, 1)
		if err != nil {
			return Land{}, err
		}
		return Land{Top: sha, Base: parent}, nil
	case err != nil:
		return Land{}, err
	}
	rev := cr.Record.Review
	reviews := []store.Review{rev}
	if rev.LandID != "" {
		recs, err := git.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: rec.QualifiedName(), Branch: rev.BranchName, Status: store.StatusLanded})
		if err != nil {
			return Land{}, err
		}
		reviews = reviews[:0]
		for _, r := range recs {
			if r.Review.LandID == rev.LandID {
				reviews = append(reviews, r.Review)
			}
		}
		if len(reviews) == 0 {
			reviews = []store.Review{rev}
		}
	}
	sort.SliceStable(reviews, func(i, j int) bool { return reviews[i].PositionInStack < reviews[j].PositionInStack })
	l := Land{ID: rev.LandID, BaseBranch: rev.BaseBranch, Reviews: reviews, Revert: true}
	if l.BaseBranch == "" {
		l.BaseBranch = rec.BaseBranch()
	}
	commits := 0
	for _, r := range reviews {
		if !isRevert(r) {
			l.Revert = false
		}
		if r.LandedMergeKind == store.MergeKindRebase {
			if n := len(r.Patchsets); n > 0 && len(r.Patchsets[n-1].CommitSHAs) > 0 {
				commits += len(r.Patchsets[n-1].CommitSHAs)
				continue
			}
		}
		commits++
	}
	l.Top = reviews[len(reviews)-1].LandedCommitSHA
	if l.Top == "" {
		return Land{}, fmt.Errorf("autorevert: %s records no landed commit", reviews[len(reviews)-1].ReviewID)
	}
	// A land records the base each review went onto; the bottom review's
	// is the land's. Older lands count their commits back from the top.
	if l.Base = reviews[0].LandedBaseSHA; l.Base != "" {
		return l, nil
	}
	if l.Base, err = firstParent(ctx, git, rec, l.Top, commits); err != nil {
		return Land{}, err
	}
	return l, nil
}

// firstParent walks n first parents back from sha; "" past a root.
func firstParent(ctx context.Context, git Git, rec *registry.Repo, sha string, n int) (string, error) {
	cur := sha
	for i := 0; i < n && cur != ""; i++ {
		cs, err := git.Commits(ctx, rec.RepoID(), []string{cur})
		if err != nil {
			return "", err
		}
		if len(cs) == 0 || len(cs[0].Parents) == 0 {
			return "", nil
		}
		cur = cs[0].Parents[0]
	}
	return cur, nil
}

// onBranch reports whether sha is on branch's first-parent history, within
// the commits a red could reasonably sit below the tip.
func onBranch(ctx context.Context, git Git, rec *registry.Repo, branch, sha string) (bool, error) {
	n, err := git.FirstParentNeighbors(ctx, rec.RepoID(), "refs/heads/"+branch, sha, 2000)
	return n.Found, err
}

// newerOnBranch lists the commits on branch above sha, newest first, in
// one log of at most max commits. None when sha is not among them: off the
// branch, or further back than max.
func newerOnBranch(ctx context.Context, git Git, rec *registry.Repo, branch, sha string, max int) ([]string, error) {
	log, err := git.BranchLog(ctx, rec.RepoID(), "refs/heads/"+branch, max+1)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range log.Commits {
		if c.SHA == sha {
			return out, nil
		}
		out = append(out, c.SHA)
	}
	return nil, nil
}
