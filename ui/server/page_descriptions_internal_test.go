package server

import (
	"testing"

	"github.com/alethi-dev/gitstack/ui/views"
)

func TestRepoHomeDescription(t *testing.T) {
	t.Parallel()
	cases := []struct {
		open   int
		branch string
		want   string
	}{
		{6, "main", "demo/acme-pay: 6 open reviews, recently landed reviews, and the code on main."},
		{1, "main", "demo/acme-pay: 1 open review, recently landed reviews, and the code on main."},
		{0, "", "demo/acme-pay: no open reviews, recently landed reviews, and the code."},
	}
	for _, c := range cases {
		if got := repoHomeDescription("demo", "acme-pay", c.open, c.branch); got != c.want {
			t.Errorf("repoHomeDescription(%d, %q) =\n%q\nwant\n%q", c.open, c.branch, got, c.want)
		}
	}
}

func TestReviewPageDescription(t *testing.T) {
	t.Parallel()
	d := views.ReviewPageData{
		ReviewID: "R7", Repo: "demo/acme-pay", Title: "customers: customer model",
		Status: "landed", PositionInStack: 2, StackSize: 4,
		DiffSummary: views.ReviewLineSummary{Files: 6},
	}
	want := "Review R7 in demo/acme-pay: customers: customer model. Landed, review 2 of 4 in its stack, 6 files changed."
	if got := reviewPageDescription(d); got != want {
		t.Errorf("reviewPageDescription =\n%q\nwant\n%q", got, want)
	}
	// A one-review stack and an empty diff leave those facts out.
	d.StackSize, d.PositionInStack, d.DiffSummary.Files, d.Status = 1, 1, 0, "open"
	want = "Review R7 in demo/acme-pay: customers: customer model. Open."
	if got := reviewPageDescription(d); got != want {
		t.Errorf("reviewPageDescription =\n%q\nwant\n%q", got, want)
	}
}
