// Package autostack turns a branch's committed work into a clean stack of
// gitstack reviews using the decomposition engine.
package autostack

import (
	"context"
	"io"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
	"github.com/alethi-dev/gitstack/internal/autostack/review"
)

type Options struct {
	RepoName string
	Workdir  string
	Remote   string
	Reset    bool
	Stdout   io.Writer
	// Server is the profile's server URL, for the review links the report
	// prints; RunWithDeps fills it from the config when empty.
	Server string
}

type CreateReviewRequest struct {
	Repo, Branch, Title, MergeKind, SliceBaseSHA, SliceTipSHA string
	// Base is the branch the stack lands into; "" lets the server default it.
	Base string
}

type CreateReviewResult struct {
	ReviewID string
}

// ReviewClient is the server surface the orchestrator needs.
type ReviewClient interface {
	CreateReview(ctx context.Context, req CreateReviewRequest) (CreateReviewResult, error)
	AbandonReview(ctx context.Context, repo, reviewID, reason string) error
	PostReviewComment(ctx context.Context, repo, reviewID, body string) error
}

// Deps is the dependency-injection seam for the validate-and-fix loop.
type Deps struct {
	Proposer  decompose.Proposer
	Reviewer  review.Reviewer
	BuildCmd  []string // per-prefix build, e.g. ["go","build","./..."]
	TestCmd   []string // tip-only test suite, e.g. ["go","test","./..."]
	FormatCmd []string // deterministic formatter, e.g. ["golangci-lint","fmt"]
	MaxRounds int      // default 3 when 0
}
