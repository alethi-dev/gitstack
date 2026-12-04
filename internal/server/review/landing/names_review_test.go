package landing

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// A Reviewed-on trailer names the review by its path; the repo name in it
// may be one the repo had before a rename, in the same namespace.
func TestNamesReviewAcrossRename(t *testing.T) {
	rev := &store.Review{Repo: "acme/web-archive", ReviewID: "R12"}
	for v, want := range map[string]bool{
		"https://gitstack.example/acme/web-archive/reviews/R12": true,
		"https://gitstack.example/acme/web/reviews/R12":         true, // the name before the rename
		"https://gitstack.example/sub/acme/web/reviews/R12":     true, // a public URL with a path
		"https://gitstack.example/other/web/reviews/R12":        false,
		"https://gitstack.example/acme/web/reviews/R1":          false,
		"https://gitstack.example/acme/web/reviews/R120":        false,
		"https://gitstack.example/acme//reviews/R12":            false,
		"https://gitstack.example/acme/web/reviews/R12?x=1":     false,
		"https://gitstack.example/reviews/R12":                  false,
	} {
		if got := namesReview([]string{v}, rev); got != want {
			t.Errorf("namesReview(%q) = %v, want %v", v, got, want)
		}
	}
}
