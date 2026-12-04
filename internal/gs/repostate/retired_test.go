package repostate

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func listing(reviews ...reviewclient.ReviewSummary) BranchReviewsFunc {
	return func(context.Context, string) ([]reviewclient.ReviewSummary, error) {
		return reviews, nil
	}
}

func TestManifestRetired(t *testing.T) {
	m := &manifest.Manifest{
		Branch:  "feat",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1"}, {ReviewID: "R2"}},
	}
	landed := reviewclient.ReviewSummary{ReviewID: "R1", Status: "landed"}
	abandoned := reviewclient.ReviewSummary{ReviewID: "R2", Status: "abandoned"}
	open := reviewclient.ReviewSummary{ReviewID: "R2", Status: "open"}
	failing := func(context.Context, string) ([]reviewclient.ReviewSummary, error) {
		return nil, errors.New("server unreachable")
	}

	cases := []struct {
		name string
		list BranchReviewsFunc
		want bool
	}{
		{"every review landed or abandoned", listing(landed, abandoned), true},
		{"one review still open", listing(landed, open), false},
		{"server never saw a review (unpushed carve)", listing(landed), false},
		{"server unreachable", failing, false},
		{"no lister", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ManifestRetired(context.Background(), m, tc.list); got != tc.want {
				t.Fatalf("ManifestRetired = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestManifestDisposable(t *testing.T) {
	wd := initRepoWithCommit(t)
	ctx := context.Background()
	if !ManifestDisposable(ctx, wd, &manifest.Manifest{Branch: "feat"}, nil) {
		t.Fatal("a review-less manifest is always disposable")
	}
	m := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{{ReviewID: "R1"}}}
	// No mirror ref: only the server's word can retire it.
	if ManifestDisposable(ctx, wd, m, nil) {
		t.Fatal("unmirrored manifest with reviews and no server answer must be kept")
	}
	if !ManifestDisposable(ctx, wd, m, listing(reviewclient.ReviewSummary{ReviewID: "R1", Status: "landed"})) {
		t.Fatal("unmirrored manifest whose reviews all landed must be disposable")
	}
}
