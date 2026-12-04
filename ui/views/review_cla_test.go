package views_test

import (
	"testing"

	"github.com/alethi-dev/gitstack/ui/views"
)

// The CLA strip under an open lane review's title is for the one person
// who must act, the lane's owner while they have not agreed: they read the
// CLA and agree, and an author the land refuses is named with their way
// to their emails. Everyone else reads the CLA check in the review bar.
func TestReviewPageCLAStrip(t *testing.T) {
	base := views.ReviewPageData{
		Repo: "dev/sandbox", Namespace: "dev", Name: "sandbox",
		ReviewID: "R5", PatchsetNum: 1, Status: "open", Title: "fix the typo",
	}
	renderReviewPage(t, base).AssertNone(`[data-testid="review-cla-strip"]`)
	cla := views.ReviewCLA{Path: "CLA.md", URL: "/dev/sandbox/blob/main/CLA.md", Owner: "eve",
		AgreeURL: "/dev/sandbox/reviews/R5/cla", Blob: "b1", Base: "main"}

	// Anyone else reads whom the land waits on, with nothing to act on.
	others := base
	others.CLA = &cla
	page := renderReviewPage(t, others)
	page.AssertNone(`[data-testid="review-cla-strip"]`)
	waiting := page.One(`[data-testid="review-notices"] > [data-testid="review-cla-waiting"]:first-child`)
	waiting.AssertText(`.txt`, "eve hasn't agreed to CLA.md · landing waits for it")
	waiting.Assert(`a[href="/dev/sandbox/blob/main/CLA.md"]`)
	waiting.AssertNone(`form`, `button`, `details`)

	owner := base
	mine := cla
	mine.CanAgree, mine.Mine, mine.Changed, mine.HTML = true, true, true, "<p>I license my work.</p>"
	owner.CLA = &mine
	strip := renderReviewPage(t, owner).One(`[data-testid="review-cla-strip"]`)
	strip.AssertText(`[data-cla-line]`, "Agree to CLA.md to land this")
	if href := strip.One(`[data-testid="review-cla-file"]`).Attr("href"); href != "/dev/sandbox/blob/main/CLA.md" {
		t.Errorf("CLA link = %q", href)
	}
	strip.AssertText(`[data-testid="review-cla-changed"]`, "changed since you read it")
	strip.AssertText(`[data-testid="review-cla-text"] article`, "I license my work.")
	form := strip.One(`[data-testid="review-cla-agree-form"]`)
	if form.Attr("hx-post") != "/dev/sandbox/reviews/R5/cla" || form.One(`input[name="blob"]`).Attr("value") != "b1" {
		t.Errorf("agree form posts %q with blob %q", form.Attr("hx-post"), form.One(`input[name="blob"]`).Attr("value"))
	}

	stranger := mine
	stranger.UnknownAuthor = "someone@else.test"
	owner.CLA = &stranger
	// A commit authored as someone else's email is a row of its own.
	strip = renderReviewPage(t, owner).One(`[data-testid="review-notices"] [data-testid="review-cla-author"]`)
	strip.AssertText(`[data-cla-author-line]`, "A commit is authored as someone@else.test, not one of @eve's emails")
	if href := strip.One(`[data-testid="review-cla-emails"]`).Attr("href"); href != "/settings#account" {
		t.Errorf("emails link = %q", href)
	}

	// Once they agreed, the strip goes, whatever else the check reads.
	agreed := stranger
	agreed.Agreed, agreed.CanAgree = true, false
	owner.CLA = &agreed
	renderReviewPage(t, owner).AssertNone(`[data-testid="review-cla-strip"]`, `[data-testid="review-cla-waiting"]`)
}
