package autostack

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// reviewClientAdapter implements ReviewClient against the real server.
type reviewClientAdapter struct{ c *reviewclient.Client }

func newReviewClient(c *reviewclient.Client) ReviewClient { return &reviewClientAdapter{c: c} }

func (a *reviewClientAdapter) CreateReview(ctx context.Context, req CreateReviewRequest) (CreateReviewResult, error) {
	body := map[string]any{
		"branch":         lane.Key(ctx, req.Branch),
		"title":          req.Title,
		"merge_kind":     req.MergeKind,
		"slice_base_sha": req.SliceBaseSHA,
		"slice_tip_sha":  req.SliceTipSHA,
	}
	if req.Base != "" {
		body["base"] = req.Base
	}
	var out struct {
		ReviewID string `json:"review_id"`
	}
	if err := a.c.Do(ctx, "POST", "/repos/"+req.Repo+"/reviews", body, &out); err != nil {
		return CreateReviewResult{}, err
	}
	return CreateReviewResult{ReviewID: out.ReviewID}, nil
}

func (a *reviewClientAdapter) AbandonReview(ctx context.Context, repo, reviewID, reason string) error {
	return a.c.Do(ctx, "POST", "/repos/"+repo+"/reviews/"+reviewID+"/abandon", map[string]any{"reason": reason}, nil)
}

func (a *reviewClientAdapter) PostReviewComment(ctx context.Context, repo, reviewID, body string) error {
	cmtID, err := ulid.New()
	if err != nil {
		return fmt.Errorf("generate comment_id: %w", err)
	}
	reqBody := map[string]any{
		"ops": []map[string]any{
			{"op": "comment_created", "comment_id": cmtID, "body": body, "anchor": map[string]any{"kind": "review"}},
		},
	}
	return a.c.Do(ctx, "POST", "/repos/"+repo+"/reviews/"+reviewID+"/submit", reqBody, nil)
}
