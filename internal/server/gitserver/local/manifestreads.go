package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// BranchManifest implements gitserver.ReviewReads. It reads in the order
// the manifest endpoint always has, and stops at the first failure, so a
// refused read costs what it did.
func (s *Server) BranchManifest(ctx context.Context, req gitserver.BranchManifestRequest) (gitserver.BranchManifest, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.BranchManifest")
	defer endSpan()
	return readBare(ctx, s, req.Repo, func(bare string) (gitserver.BranchManifest, error) {
		branch := req.Branch
		// The branch is checked as a stack name before git reads its ref,
		// so a request's branch never reaches git as a revision.
		mRef, err := refs.ManifestRef(branch)
		if err != nil {
			return gitserver.BranchManifest{}, &gitserver.Refusal{Code: "bad_request", Message: err.Error()}
		}
		if _, found, err := revParseVerify(ctx, bare, refs.StackTipRef(branch)); err != nil || !found {
			return gitserver.BranchManifest{}, gitserver.ErrBranchNotFound
		}
		var out gitserver.BranchManifest
		// One handle serves the description and the records. A handle that
		// cannot be opened costs the description here and fails the read at
		// the records, where it always has.
		h, openErr := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
		if openErr != nil {
			out.DescriptionErr = openErr
		} else {
			defer h.Close()
			if d, _, err := h.LoadBranchDescription(ctx, branch); err == nil {
				out.Description = d.Description
			} else if !errors.Is(err, store.ErrNotFound) {
				out.DescriptionErr = err
			}
		}
		blobSHA, err := refs.GitOut(ctx, bare, "rev-parse", "--verify", "--quiet", mRef)
		if err != nil {
			return out, nil // the branch exists with no manifest
		}
		body, err := gitCommand(ctx, bare, "cat-file", "-p", blobSHA).Output()
		if err != nil {
			return gitserver.BranchManifest{}, &gitserver.StepError{Step: "read_manifest", Err: err}
		}
		var m manifest.Manifest
		if err := json.Unmarshal(body, &m); err != nil {
			return gitserver.BranchManifest{}, &gitserver.StepError{Step: "parse_manifest", Err: err}
		}
		if openErr != nil {
			return gitserver.BranchManifest{}, &gitserver.StepError{Step: "load_review", Err: openErr}
		}
		canon, recs, err := store.CanonicalManifest(ctx, h, &m)
		if err != nil {
			step := "load_review"
			var missing *store.MissingRowError
			if errors.As(err, &missing) {
				step = "manifest_inconsistent"
			}
			return gitserver.BranchManifest{}, &gitserver.StepError{Step: step, Err: err}
		}
		out.Reviews = make([]store.Review, len(recs))
		for i, r := range recs {
			out.Reviews[i] = *r
		}
		if canon == nil {
			return out, nil // whole stack landed
		}
		if out.ReadyThrough, err = readyThroughOf(ctx, h, branch, out.Reviews); err != nil {
			return gitserver.BranchManifest{}, &gitserver.StepError{Step: "ready_line", Err: err}
		}
		// A manifest pushed by a client that drops the base field (an older gs)
		// still lands into the base its reviews carry: hand that base back,
		// when it is one a manifest could carry (a valid branch name other than
		// the default, which no base means) and it still exists.
		if canon.Base == "" {
			stored, err := store.StoredStackBase(ctx, h, bare, branch)
			if err != nil {
				return gitserver.BranchManifest{}, &gitserver.StepError{Step: "stack_base", Err: err}
			}
			if stored != "" && stored != req.DefaultBranch && stored != branch && refs.ValidBranchName(stored) == nil {
				if _, err := refs.ReadTip(ctx, bare, "refs/heads/"+stored); err == nil {
					canon.Base = stored
				}
			}
		}
		out.Manifest = canon
		bodies, err := reviewpolicy.ReadConfigAt(ctx, bare, "refs/heads/"+req.DefaultBranch)
		if err != nil {
			return gitserver.BranchManifest{}, &gitserver.StepError{Step: "checks_state", Err: err}
		}
		out.Config = gitserver.ConfigFiles{}
		for i, p := range reviewpolicy.ConfigPaths {
			if bodies[i] != nil {
				out.Config[p] = bodies[i]
			}
		}
		if !req.Signals {
			return out, nil
		}
		// The open reviews' signals, from one batched read of their LGTM and
		// thread ops (projection.SignalStates), which folds them as the review
		// page's projection does. A review whose author names no op log is
		// refused as its projection is; a read that fails fails every review.
		out.Signals = map[string]gitserver.ReviewSignals{}
		out.SignalsErr = map[string]error{}
		var open []string
		for _, rev := range out.Reviews {
			if rev.Status != store.StatusOpen {
				continue
			}
			if rev.AuthorULID != "" {
				if err := store.CheckOpAuthor(rev.ReviewID, rev.AuthorULID); err != nil {
					out.SignalsErr[rev.ReviewID] = fmt.Errorf("user_ref: %w", err)
					continue
				}
			}
			open = append(open, rev.ReviewID)
		}
		if len(open) == 0 {
			return out, nil
		}
		states, err := projection.SignalStates(ctx, h, open)
		for _, id := range open {
			if err != nil {
				out.SignalsErr[id] = err
				continue
			}
			out.Signals[id] = gitserver.ReviewSignals{LGTMs: states[id].LGTMs, OpenThreads: states[id].OpenThreads}
		}
		return out, nil
	})
}

// Manifest implements gitserver.ReviewReads.
func (s *Server) Manifest(ctx context.Context, repo gitserver.RepoID, branch string) (*manifest.Manifest, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Manifest", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (*manifest.Manifest, error) {
		ref, err := refs.ManifestRef(branch)
		if err != nil {
			return nil, err
		}
		blobSHA, err := refs.ReadTip(ctx, bare, ref)
		if errors.Is(err, refs.ErrNoSuchRef) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		body, err := gitCommand(ctx, bare, "cat-file", "-p", blobSHA).Output()
		if err != nil {
			return nil, err
		}
		return manifest.UnmarshalBlob(body)
	})
}
