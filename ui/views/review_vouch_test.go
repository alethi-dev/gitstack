package views_test

import (
	"testing"

	"github.com/alethi-dev/gitstack/ui/views"
)

// A writer on a lane review sees the author's standing in a strip under
// the title: its one action (Vouch for the unvouched and the denounced,
// none for the vouched), and the rest in its menu, with each reason form
// inside the strip. A denounce imported from another repo offers no Vouch,
// only its source; a waiting change offers its review. Nothing rides in
// the byline, and no script in the swapped header.
func TestReviewPageVouchStrip(t *testing.T) {
	base := views.ReviewPageData{
		Repo: "dev/sandbox", Namespace: "dev", Name: "sandbox", AuthorHandle: "eve",
		ReviewID: "R5", PatchsetNum: 1, Status: "open", Title: "fix the typo",
	}
	page := renderReviewPage(t, base)
	page.AssertNone(`[data-testid="review-vouch"]`, `[data-testid="review-vouch-self"]`)

	strip := func(v views.ReviewVouch) views.ReviewPageData {
		v.Author, v.Action, v.PageURL, v.File, v.FileURL = "eve", "/dev/sandbox/reviews/R5/vouch", "/dev/sandbox/reviews/R5", ".github/VOUCHED.td", "/dev/sandbox/blob/main/.github/VOUCHED.td"
		d := base
		d.Vouch = &v
		return d
	}
	for status, want := range map[string]struct {
		primary bool
		forms   []string
		none    []string
	}{
		"unvouched": {true, []string{"vouch", "denounce"}, []string{"review-vouch-remove"}},
		"vouched":   {false, []string{"denounce"}, []string{"review-vouch-vouch", "review-vouch-form-vouch"}},
		"denounced": {true, []string{"vouch"}, []string{"review-vouch-denounce", "review-vouch-form-denounce"}},
	} {
		page := renderReviewPage(t, strip(views.ReviewVouch{Status: status, Details: "first PR"}))
		s := page.One(`[data-testid="review-vouch"]`)
		if s.Attr("data-vouch-status") != status {
			t.Errorf("%s: strip status %q", status, s.Attr("data-vouch-status"))
		}
		if want.primary {
			s.One(`[data-testid="review-vouch-vouch"][data-vouch-open="vouch"]`)
		}
		for _, a := range want.forms {
			form := s.One(`[data-testid="review-vouch-form-` + a + `"]`)
			if form.Attr("hx-post") != "/dev/sandbox/reviews/R5/vouch" || form.One(`input[name="action"]`).Attr("value") != a {
				t.Errorf("%s: %s form posts %q", status, a, form.Attr("hx-post"))
			}
		}
		for _, id := range want.none {
			s.AssertNone(`[data-testid="` + id + `"]`)
		}
		s.One(`[data-testid="review-vouch-menu"][role="menu"]`)
		page.AssertNone(`[data-testid="review-vouch-chip"]`)
		page.One(`#rv-header`).AssertNone("script")
	}

	// An open form renders open (?vouch=, for a browser without script).
	open := renderReviewPage(t, strip(views.ReviewVouch{Status: "unvouched", Open: "vouch"}))
	if got := open.One(`[data-testid="review-vouch"]`).Attr("data-open"); got != "vouch" {
		t.Errorf("open form = %q", got)
	}

	imported := renderReviewPage(t, strip(views.ReviewVouch{Status: "denounced", Source: "dev/shared-trust", SourceURL: "/dev/shared-trust"}))
	s := imported.One(`[data-testid="review-vouch"]`)
	s.AssertText(`[data-vouch-line]`, "eve is denounced in dev/shared-trust")
	s.One(`a[data-testid="review-vouch-source"][href="/dev/shared-trust"]`)
	s.AssertNone(`[data-testid="review-vouch-vouch"]`, `[data-testid="review-vouch-menu"]`, `form`)

	pending := renderReviewPage(t, strip(views.ReviewVouch{Status: "unvouched", Pending: "R15", PendingURL: "/dev/sandbox/reviews/R15", PendingWhat: "vouch"}))
	s = pending.One(`[data-testid="review-vouch"]`)
	s.AssertText(`[data-vouch-line]`, "eve is not vouched · vouch waiting in R15")
	s.One(`a[data-testid="review-vouch-pending"][href="/dev/sandbox/reviews/R15"]`)
	s.AssertNone(`[data-testid="review-vouch-vouch"]`, `form`)
}

// A contributor sees their own standing: denounced, before they type; or
// on their own lane, that lane stacks here need a vouch and where to ask.
func TestReviewPageVouchSelf(t *testing.T) {
	data := views.ReviewPageData{Repo: "dev/sandbox", Namespace: "dev", Name: "sandbox", ReviewID: "R5", PatchsetNum: 1, Status: "open", Title: "t"}
	data.VouchSelf = &views.ReviewVouchSelf{Denounced: true, Where: ".github/VOUCHED.td"}
	renderReviewPage(t, data).AssertText(`[data-testid="review-vouch-self"]`, "You are denounced in .github/VOUCHED.td")
	data.VouchSelf = &views.ReviewVouchSelf{Request: "#1", RequestURL: "/dev/sandbox/issues/1"}
	page := renderReviewPage(t, data)
	page.AssertText(`[data-testid="review-vouch-self"]`, "Lane stacks here need a vouch from a maintainer Ask in #1")
	page.AssertText(`a[data-testid="review-vouch-ask"][href="/dev/sandbox/issues/1"]`, "Ask in #1")
}
