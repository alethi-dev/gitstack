package server

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/ui/views"
	lru "github.com/hashicorp/golang-lru/v2"
)

// The code browser's "last change" bar: the newest commit that touched the
// current path on the browsed revision, the review it landed via, and a
// link into History filtered to that path.

// lastPathCommitKey names one lastPathCommit answer: the history behind a
// commit never changes, so neither does the answer.
type lastPathCommitKey struct{ sha, path string }

type lastPathCommitResult struct {
	bc    branchCommit
	found bool
}

// lastPathCommits caches lastPathCommit answers, which walk history.
var lastPathCommits = newLastPathCommitCache()

func newLastPathCommitCache() *lru.Cache[lastPathCommitKey, lastPathCommitResult] {
	c, err := lru.New[lastPathCommitKey, lastPathCommitResult](4096)
	if err != nil {
		panic("codebrowse: last change cache: " + err.Error())
	}
	gitcaches.Register(c.Purge)
	return c
}

// cachedLastPathCommit is lastPathCommit through the lastPathCommits
// cache; errors are not cached.
func cachedLastPathCommit(ctx context.Context, hist gitserver.History, repo gitserver.RepoID, sha, p string) (branchCommit, bool, error) {
	key := lastPathCommitKey{sha: sha, path: p}
	if r, ok := lastPathCommits.Get(key); ok {
		return r.bc, r.found, nil
	}
	bc, found, err := lastPathCommit(ctx, hist, repo, sha, p)
	if err != nil {
		return bc, false, err
	}
	lastPathCommits.Add(key, lastPathCommitResult{bc: bc, found: found})
	return bc, found, nil
}

// lastPathCommit is the newest commit reachable from sha that touches p
// (the whole tree when p is ""). found=false when there is none, or when p
// is not a clean repository path.
func lastPathCommit(ctx context.Context, hist gitserver.History, repo gitserver.RepoID, sha, p string) (bc branchCommit, found bool, err error) {
	if !isFullSHA(sha) {
		return bc, false, nil
	}
	if p != "" {
		clean, ok := cleanHistoryPath(p)
		if !ok {
			return bc, false, nil
		}
		p = clean
	}
	e, found, err := hist.LastChange(ctx, repo, sha, p)
	if err != nil || !found {
		return bc, false, err
	}
	return branchCommit{SHA: e.SHA, At: e.CommitterTime, Author: e.AuthorName, Subject: commitSubjectOrFallback(e.Subject)}, true, nil
}

// codeLastChange builds the bar for the path p browsed at rev (resolved to
// sha). It is best effort: a failed read leaves the bar out, never the page.
func (s *Server) codeLastChange(ctx context.Context, ns, name, rev, sha, p string) *views.CodeBrowseLastChange {
	repo := s.repoID(ctx, ns, name)
	bc, found, err := cachedLastPathCommit(ctx, s.history(), repo, sha, p)
	if err != nil {
		log.WarnContext(ctx, "ui code last change", "repo", ns+"/"+name, "path", p, "err", err)
		return nil
	}
	if !found {
		return nil
	}
	people := s.historyPeople(ctx)
	out := &views.CodeBrowseLastChange{
		Author:     views.HistoryPerson{Handle: bc.Author},
		Subject:    bc.Subject,
		SHA:        bc.SHA,
		ShortSHA:   historyShortSHA(bc.SHA),
		CommitURL:  "/" + ns + "/" + name + "/commit/" + bc.SHA,
		HistoryURL: codeHistoryURL(ns, name, rev, headBranch(ctx, s.gitReads(), repo), p),
	}
	if !bc.At.IsZero() {
		out.At = bc.At.UTC().Format(time.RFC3339)
		out.When = relativeAgo(out.At)
		_, out.WhenTitle, _ = historyTime(bc.At, time.UTC)
	}
	cr, found, err := landedReviewFor(ctx, s.reviews(), repo, bc.SHA)
	if err != nil {
		log.WarnContext(ctx, "ui code last change reviews", "repo", ns+"/"+name, "err", err)
		return out
	}
	if !found {
		return out
	}
	r := &cr.Record.Review
	out.ReviewID = r.ReviewID
	out.ReviewURL = "/" + ns + "/" + name + "/reviews/" + url.PathEscape(r.ReviewID)
	// A squash or merge land commits as the server: the review's author
	// wrote it. A commit a rebase or merge land carried in keeps its own.
	if cr.Exact {
		if a := people.Author(ctx, r); a.Handle != "" {
			out.Author = a
		}
	}
	return out
}

// landedReviewFor is the landed review sha came in through, by any merge
// kind (a rebase land's lower commits and a merge land's merged-in ones
// included); found is false when no review landed it. It costs one
// ReviewForCommit: a review scan, plus one ancestry walk when sha is not a
// review's landed commit itself (about 20ms over 3k commits), so it is for
// pages about one commit, never a per-row lookup.
func landedReviewFor(ctx context.Context, reviews gitserver.ReviewReads, repo gitserver.RepoID, sha string) (gitserver.CommitReview, bool, error) {
	cr, err := reviews.ReviewForCommit(ctx, repo, sha)
	if errors.Is(err, gitserver.ErrReviewNotFound) || errors.Is(err, gitserver.ErrUnknownRev) {
		return gitserver.CommitReview{}, false, nil
	}
	if err != nil {
		return gitserver.CommitReview{}, false, err
	}
	return cr, true, nil
}

// codeHistoryURL is the History Commits tab filtered to p on rev: the
// branch is left out when it is the default (or rev is not a branch), and
// the path at the repo root.
func codeHistoryURL(ns, name, rev, defaultBranch, p string) string {
	q := url.Values{}
	if rev != defaultBranch && !isFullSHA(rev) && rev != "HEAD" {
		q.Set("branch", rev)
	}
	if clean, ok := cleanHistoryPath(p); ok {
		q.Set("path", clean)
	}
	return historyURL(ns, name, views.HistoryTabCommits, q)
}
