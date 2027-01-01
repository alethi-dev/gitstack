package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// ReviewForCommit implements gitserver.ReviewReads.
//
// A squash or merge land records its new commit as the review's landed
// commit, and a rebase land its tip, so most lookups end at that match.
// Any other commit belongs to the first landed review (in land order) whose
// landed commit descends from it, if it sits inside that review's landed
// range rather than in the base the review landed onto. A commit pushed
// straight to the base branch sits in the base of every later land, so it
// matches none. The whole search costs a fixed handful of git processes:
// the review scan (all a landed commit's full id costs), then a rev-parse,
// one rev-list over every landed commit, and one or two checks on the
// review it picks. A full id is looked up by the landed commit first, an
// index lookup, and the scan runs only when that misses
// (docs/design/2026-10-20-review-data-in-postgres.md, Reads).
func (s *Server) ReviewForCommit(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.CommitReview, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ReviewForCommit", attribute.String("repo", repo.String()))
	defer endSpan()
	res, err := s.reviewForCommit(ctx, repo, rev)
	if errors.Is(err, gitserver.ErrUnknownRev) {
		// A commit a history rewrite replaced still answers with its review.
		now, nerr := s.CurrentRev(ctx, repo, rev)
		if nerr != nil {
			return gitserver.CommitReview{}, nerr
		}
		if now != "" {
			return s.reviewForCommit(ctx, repo, now)
		}
	}
	return res, err
}

func (s *Server) reviewForCommit(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.CommitReview, error) {
	return readBare(ctx, s, repo, func(bare string) (gitserver.CommitReview, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			return gitserver.CommitReview{}, err
		}
		defer h.Close()
		if isFullSHA(rev) {
			exact, err := h.ListReviewRecords(ctx, store.Filter{Status: store.StatusLanded, LandedCommitSHA: rev})
			if err != nil {
				return gitserver.CommitReview{}, err
			}
			if len(exact) > 0 {
				return commitReview(rev, exact[0], true), nil
			}
		}
		recs, err := h.ListReviewRecords(ctx, store.Filter{Status: store.StatusLanded})
		if err != nil {
			return gitserver.CommitReview{}, err
		}
		landed := make([]store.Record, 0, len(recs))
		for _, r := range recs {
			if r.Review.LandedCommitSHA != "" {
				landed = append(landed, r)
			}
		}
		// A full id that is a landed commit needs no git at all past the scan:
		// the common case on the pages that ask about one commit.
		for _, r := range landed {
			if r.Review.LandedCommitSHA == rev {
				return commitReview(rev, r, true), nil
			}
		}
		// With nothing landed no commit can match, whether rev names one or
		// not; skip the rev-parse.
		if len(landed) == 0 {
			return gitserver.CommitReview{}, gitserver.ErrReviewNotFound
		}
		sha, err := resolveCommitRev(ctx, bare, rev)
		if err != nil {
			return gitserver.CommitReview{}, err
		}
		for _, r := range landed {
			if r.Review.LandedCommitSHA == sha {
				return commitReview(sha, r, true), nil
			}
		}
		descendants, err := landedDescendants(ctx, bare, sha, landed)
		if err != nil {
			return gitserver.CommitReview{}, err
		}
		var candidates []store.Record
		for _, r := range landed {
			if descendants[r.Review.LandedCommitSHA] {
				candidates = append(candidates, r)
			}
		}
		if len(candidates) == 0 {
			return gitserver.CommitReview{}, gitserver.ErrReviewNotFound
		}
		sortLandOrder(candidates)
		first := candidates[0]
		in, err := inLandedRange(ctx, bare, sha, first.Review, landed)
		if err != nil {
			return gitserver.CommitReview{}, err
		}
		if !in {
			return gitserver.CommitReview{}, gitserver.ErrReviewNotFound
		}
		return commitReview(sha, first, false), nil
	})
}

func commitReview(sha string, r store.Record, exact bool) gitserver.CommitReview {
	return gitserver.CommitReview{
		SHA:    sha,
		Record: gitserver.ReviewRecord{Review: *r.Review, Version: r.Version},
		Exact:  exact,
	}
}

// landedDescendants reports which landed commits descend from sha: one
// rev-list of the commits on an ancestry path from sha to any of them. A
// landed commit the repo no longer has is skipped.
func landedDescendants(ctx context.Context, bare, sha string, landed []store.Record) (map[string]bool, error) {
	var in bytes.Buffer
	in.WriteString("^" + sha + "\n")
	want := make(map[string]bool, len(landed))
	for _, r := range landed {
		c := r.Review.LandedCommitSHA
		if !store.ValidSHA(c) || want[c] {
			continue
		}
		want[c] = false
		in.WriteString(c + "\n")
	}
	cmd := gitCommand(ctx, bare, "rev-list", "--ancestry-path", "--ignore-missing", "--stdin")
	cmd.Stdin = &in
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("rev-list --ancestry-path from %s: %w: %s", sha, err, strings.TrimSpace(stderr.String()))
	}
	out := make(map[string]bool)
	for _, line := range strings.Split(stdout.String(), "\n") {
		if _, ok := want[line]; ok {
			out[line] = true
		}
	}
	return out, nil
}

// sortLandOrder orders landed reviews by when they landed: land time, then
// the land's ULID, then stack position (one land lands bottom-up).
func sortLandOrder(recs []store.Record) {
	sort.SliceStable(recs, func(i, j int) bool {
		a, b := recs[i].Review, recs[j].Review
		if a.LandedAt != b.LandedAt {
			return a.LandedAt < b.LandedAt
		}
		if a.LandID != b.LandID {
			return a.LandID < b.LandID
		}
		return a.PositionInStack < b.PositionInStack
	})
}

// inLandedRange reports whether sha, an ancestor of rev's landed commit,
// came in with rev rather than sitting in the base rev landed onto.
//
//   - A squash or merge land's base is its landed commit's first parent:
//     what descends from sha but not from that parent is the merged side.
//   - A rebase land that records its base landed what descends from sha
//     but not from that base.
//   - A rebase land that fast-forwarded landed the review's own commits.
//   - A rebase land that rewrote them (above a squash or merge of the same
//     land) landed onto the landed commit of the review below it in that
//     land, or, with none, onto the commit as many first parents back as
//     the review had commits.
func inLandedRange(ctx context.Context, bare, sha string, rev *store.Review, landed []store.Record) (bool, error) {
	tip := rev.LandedCommitSHA
	if rev.LandedMergeKind != store.MergeKindRebase {
		return notAncestorOfRev(ctx, bare, sha, tip+"^1")
	}
	if rev.LandedBaseSHA != "" {
		return notAncestorOfRev(ctx, bare, sha, rev.LandedBaseSHA)
	}
	if len(rev.Patchsets) == 0 {
		return false, nil
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]
	if tip == ps.TipSHA {
		for _, c := range ps.CommitSHAs {
			if c == sha {
				return true, nil
			}
		}
		return false, nil
	}
	if below := landedBelow(rev, landed); below != "" {
		return notAncestorOfRev(ctx, bare, sha, below)
	}
	if len(ps.CommitSHAs) == 0 {
		return false, nil
	}
	return notAncestorOfRev(ctx, bare, sha, tip+"~"+strconv.Itoa(len(ps.CommitSHAs)))
}

// landedBelow is the landed commit of the review that landed just below rev
// in the same land, "" when rev was the land's first.
func landedBelow(rev *store.Review, landed []store.Record) string {
	if rev.LandID == "" {
		return ""
	}
	best, bestPos := "", 0
	for _, r := range landed {
		o := r.Review
		if o.LandID != rev.LandID || o.ReviewID == rev.ReviewID || o.PositionInStack >= rev.PositionInStack {
			continue
		}
		if best == "" || o.PositionInStack > bestPos {
			best, bestPos = o.LandedCommitSHA, o.PositionInStack
		}
	}
	return best
}

// notAncestorOfRev reports whether sha is not an ancestor of base (a rev
// expression). A base that names no commit (a root's parent) holds nothing.
func notAncestorOfRev(ctx context.Context, bare, sha, base string) (bool, error) {
	baseSHA, err := refs.GitOut(ctx, bare, "rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}")
	if err != nil || baseSHA == "" {
		return true, nil
	}
	anc, err := landing.GitIsAncestor(ctx, bare, sha, baseSHA)
	if err != nil {
		return false, err
	}
	return !anc, nil
}
