package local

import (
	"context"
	"errors"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// UncoveredDiff implements gitserver.Diffs.
func (s *Server) UncoveredDiff(ctx context.Context, repo gitserver.RepoID, branch string) (gitserver.UncoveredDiff, bool, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.UncoveredDiff", attribute.String("repo", repo.String()))
	defer endSpan()
	var (
		diff  gitserver.UncoveredDiff
		found bool
	)
	err := s.readRepo(ctx, repo, func(bare string) error {
		var err error
		diff, found, err = uncoveredDiff(ctx, bare, branch)
		return err
	})
	return diff, found, err
}

// uncoveredDiff is UncoveredDiff in the bare repo at bare.
func uncoveredDiff(ctx context.Context, bare, branch string) (gitserver.UncoveredDiff, bool, error) {
	seg, found, err := uncoveredTarget(ctx, bare, branch)
	if err != nil || !found {
		return gitserver.UncoveredDiff{}, false, err
	}
	return gitserver.UncoveredDiff{
		Segment:     gitserver.Segment{BaseSHA: seg.baseSHA, TipSHA: seg.tipSHA, Commits: seg.commits, Subject: seg.subject},
		BaseTreeSHA: seg.baseTreeSHA,
		BaseReview:  seg.baseReview,
	}, true, nil
}

// UncoveredSegment implements gitserver.Diffs.
func (s *Server) UncoveredSegment(ctx context.Context, repo gitserver.RepoID, branch, base string) (*gitserver.Segment, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.UncoveredSegment", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (*gitserver.Segment, error) {
		if branch == "" || strings.TrimSpace(base) == "" {
			return nil, nil
		}
		head, found, err := revParseVerify(ctx, bare, refs.StackTipRef(branch))
		if err != nil || !found {
			return nil, err
		}
		return segmentAbove(ctx, bare, base, head)
	})
}

// segmentAbove is the run of commits base..tip, nil when there is none.
// Its Subject is the tip's.
func segmentAbove(ctx context.Context, bare, base, tip string) (*gitserver.Segment, error) {
	base, tip = strings.TrimSpace(base), strings.TrimSpace(tip)
	if base == "" || tip == "" || tip == base {
		return nil, nil
	}
	body, err := gitBytes(ctx, bare, "rev-list", "--reverse", base+".."+tip)
	if err != nil {
		return nil, err
	}
	n := len(nonEmptyLines(string(body)))
	if n == 0 {
		return nil, nil
	}
	subject, err := gitBytes(ctx, bare, "show", "-s", "--format=%s", tip)
	if err != nil {
		return nil, err
	}
	return &gitserver.Segment{BaseSHA: base, TipSHA: tip, Commits: n, Subject: strings.TrimSpace(string(subject))}, nil
}

// StackDescription implements gitserver.ReviewReads.
func (s *Server) StackDescription(ctx context.Context, repo gitserver.RepoID, branch string) (string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.StackDescription", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (string, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			return "", err
		}
		defer h.Close()
		d, _, err := h.LoadBranchDescription(ctx, branch)
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return d.Description, nil
	})
}

// StackReviewers implements gitserver.Reviews.
func (s *Server) StackReviewers(ctx context.Context, repo gitserver.RepoID, branch string) ([]store.StackReviewer, error) {
	return readBare(ctx, s, repo, func(bare string) ([]store.StackReviewer, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			return nil, err
		}
		defer h.Close()
		return h.StackReviewers(ctx, branch)
	})
}

// FrequentReviewers implements gitserver.Reviews.
func (s *Server) FrequentReviewers(ctx context.Context, repo gitserver.RepoID, authorULID string, n int) (store.FrequentReviewers, error) {
	return readBare(ctx, s, repo, func(bare string) (store.FrequentReviewers, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			return store.FrequentReviewers{}, err
		}
		defer h.Close()
		return h.FrequentReviewers(ctx, authorULID, n)
	})
}
