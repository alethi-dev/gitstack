package server

import (
	"context"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// The global search's Commits group: a query that reads as a commit id
// prefix (navSearchSHAPrefix) finds the commits of the page's repo whose ids
// start with it. The caller has already checked the viewer can read the
// repo (navPageRepo). The query reaches git only after it has been checked
// to be 4 to 40 hex digits, and only as the value of --disambiguate; the
// ids git answers with are the only other arguments.
//
// Three cheap git calls, run only for a hex query: rev-parse lists every
// object whose id has the prefix (an index lookup, no history walk),
// cat-file keeps the commits, and log reads their dates and subjects.

// A commit id prefix is navSearchSHAMin to navSearchSHAMax hex digits.
// Four is the shortest prefix git will disambiguate.
const (
	navSearchSHAMin = 4
	navSearchSHAMax = 40
)

// navSearchCommitsMax caps the Commits group.
const navSearchCommitsMax = navSearchGroupMax

// navSearchSHACandidatesMax caps how many objects of a short prefix get a
// type check; a prefix that matches more is too short to pick a commit.
const navSearchSHACandidatesMax = 256

// navSearchSHAPrefix reports whether q reads as a commit id prefix and
// returns it lowercased.
func navSearchSHAPrefix(q string) (string, bool) {
	if len(q) < navSearchSHAMin || len(q) > navSearchSHAMax {
		return "", false
	}
	for i := 0; i < len(q); i++ {
		switch c := q[i]; {
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f', 'A' <= c && c <= 'F':
		default:
			return "", false
		}
	}
	return strings.ToLower(q), true
}

// navSearchCommit is one commit whose id starts with the query.
type navSearchCommit struct {
	SHA     string
	Subject string
	When    time.Time
	// ReviewID is the landed review this commit landed, if any.
	ReviewID string
	// LandedBy is the handle of whoever landed ReviewID; empty when unknown.
	LandedBy string
}

// navSearchCommits returns the commits of rec whose ids start with prefix
// (already checked by navSearchSHAPrefix), newest first, at most
// navSearchCommitsMax.
func (s *Server) navSearchCommits(ctx context.Context, rec *registry.Repo, prefix string) []navSearchCommit {
	if _, ok := navSearchSHAPrefix(prefix); !ok {
		return nil
	}
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		return nil
	}
	commits, err := navLookupCommits(ctx, s.history(), rec.RepoID(), prefix)
	if err != nil {
		log.WarnContext(ctx, "nav search commits", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	if len(commits) == 0 {
		return nil
	}
	idx, err := s.loadNavReviewIndex(ctx, rec.RepoID(), "")
	if err != nil {
		// The commits still show, just without their reviews.
		log.WarnContext(ctx, "nav search review index", "repo", rec.QualifiedName(), "err", err)
	}
	people := newHistoryPeople(s.opts.Users)
	for i := range commits {
		for _, e := range idx {
			if e.LandedSHA != "" && e.LandedSHA == commits[i].SHA {
				commits[i].ReviewID = e.ReviewID
				commits[i].LandedBy = people.Person(ctx, e.LandedBy).Name()
				break
			}
		}
	}
	return commits
}

// navLookupCommits looks prefix up in repo: the commits among the first
// navSearchSHACandidatesMax objects with the prefix, newest first, at most
// navSearchCommitsMax.
func navLookupCommits(ctx context.Context, hist gitserver.History, repo gitserver.RepoID, prefix string) ([]navSearchCommit, error) {
	shas, err := hist.CommitsByPrefix(ctx, repo, prefix, navSearchSHACandidatesMax, 0)
	if err != nil {
		return nil, err
	}
	if len(shas) == 0 {
		return nil, nil
	}
	// --no-walk shows just the named commits, newest first. It takes no
	// --max-count (that turns the walk back on), so the cap is applied here.
	entries, err := hist.DescribeCommits(ctx, repo, shas, true)
	if err != nil {
		return nil, err
	}
	var commits []navSearchCommit
	for _, e := range entries {
		commits = append(commits, navSearchCommit{SHA: e.SHA, Subject: commitSubjectOrFallback(e.Subject), When: e.CommitterTime})
		if len(commits) == navSearchCommitsMax {
			break
		}
	}
	return commits, nil
}
