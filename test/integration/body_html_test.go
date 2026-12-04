//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestAggregateCommentsCarryBodyHTML verifies the Plan-0 promise that every
// comment in the GET /reviews/{id} aggregate carries a rendered body_html
// (sanitized HTML produced by internal/markdown).
func TestAggregateCommentsCarryBodyHTML(t *testing.T) {
	t.Parallel()
	repo, _ := newSingleReviewClone(t, "a.txt", "a\n")

	submitComment(t, bobToken, repo, "R1",
		"this is **bold** markdown",
		map[string]any{"kind": "review"})

	var agg struct {
		Comments []struct {
			CommentID string `json:"comment_id"`
			Body      string `json:"body"`
			BodyHTML  string `json:"body_html"`
		} `json:"comments"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &agg)

	if len(agg.Comments) == 0 {
		t.Fatal("expected at least one comment in aggregate")
	}
	for _, c := range agg.Comments {
		if c.Body == "" {
			continue
		}
		if c.BodyHTML == "" {
			t.Errorf("comment %s: BodyHTML empty for non-empty Body %q", c.CommentID, c.Body)
		}
	}
	// Spot-check: the bold-text rendered through goldmark+bluemonday.
	var found bool
	for _, c := range agg.Comments {
		if strings.Contains(c.BodyHTML, "<strong>bold</strong>") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected <strong>bold</strong> in some BodyHTML; comments=%+v", agg.Comments)
	}
}
