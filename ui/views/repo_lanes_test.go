package views_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/views"
)

const laneOwnerULID = "01HPABCDEFGHJKMNPQRSTVWXYZ"

// laneCtx is a request's context whose lane owner laneOwnerULID is @eve.
func laneCtx(t *testing.T) context.Context {
	return views.WithLaneOwners(t.Context(), func(ulid string) string {
		if ulid == laneOwnerULID {
			return "eve"
		}
		return ""
	})
}

// A contributor's lane is a stack on the repo home: its row names the
// contributor where a branch row has its eye button, its card names it
// @handle/branch, and the branch switcher never offers it. A maintainer
// gets the Lanes card.
func TestRepoHomeLaneStack(t *testing.T) {
	lane := "@" + laneOwnerULID + "/fix-typo"
	data := views.RepoHomeData{
		Namespace: "dev", Name: "sandbox", ReadmeBranch: "main", PrimaryBranch: "main",
		BranchGroups: []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/dev/sandbox?branch=main", Selected: true, IsDefault: true},
			{BranchName: "feature", BranchURL: "/dev/sandbox?branch=feature"},
			{BranchName: lane, Active: true, OpenReviewCount: 1, Reviews: []views.RepoHomeReview{
				{ReviewID: "R3", Title: "docs: fix the typo", URL: "/dev/sandbox/reviews/R3", Status: "open"}}},
		},
		Lanes: []views.RepoHomeLane{
			{Key: lane, URL: "/dev/sandbox/reviews/R3", OpenReviews: 1},
			{Key: "@" + laneOwnerULID + "/old"},
		},
	}
	page, cards := parseRepoHomeWithCards(t, data)
	row := page.One(`[data-testid="repo-stack-row"][data-branch="` + lane + `"]`)
	row.AssertText(`[data-lane-owner]`, "@eve")
	if row.Count(`a[title^="show files"]`) != 0 {
		t.Error("a lane's stack row offers to switch the view to it")
	}
	cards.One(`[data-stack-card="`+lane+`"]`).AssertText(`[data-stack-card-branch]`, "@eve/fix-typo")
	if page.Count(`[data-testid="repo-current-branch"] a[title*="@"]`) != 0 {
		t.Error("the branch switcher offers a lane")
	}
	lanes := page.One(`[data-testid="repo-lanes"]`)
	lanes.AssertText(`a[data-lane="@eve/fix-typo"]`, "@eve/fix-typo 1 open")
	lanes.AssertText(`div[data-lane="@eve/old"]`, "@eve/old idle")
}

// Everyone gets the same two clone commands; someone who cannot write a
// public repo also gets links to install gs and to the lane guide.
func TestRepoHomeContribute(t *testing.T) {
	data := views.RepoHomeData{Namespace: "dev", Name: "sandbox", CloneURL: "https://x/dev/sandbox.git", Contribute: true}
	for _, contribute := range []bool{true, false} {
		data.Contribute = contribute
		page := parseRepoHome(t, data)
		if n := page.Count(`[data-copy-text]`); n != 2 {
			t.Errorf("contribute=%v: the clone menu has %d commands, want 2", contribute, n)
		}
		for _, cmd := range []string{"gs clone dev/sandbox", "https://x/dev/sandbox.git"} {
			if page.Count(`[data-copy-text="`+cmd+`"]`) != 1 {
				t.Errorf("contribute=%v: the clone menu lacks %q", contribute, cmd)
			}
		}
		if !contribute {
			if page.Count(`[data-testid="repo-contribute"]`) != 0 {
				t.Error("a writer sees the contributor links")
			}
			continue
		}
		if href := page.One(`[data-testid="repo-contribute-install"]`).Attr("href"); href != "/docs/getting-started" {
			t.Errorf("install link = %q", href)
		}
		if href := page.One(`[data-testid="repo-contribute-guide"]`).Attr("href"); href != "/docs/contributing-through-a-lane" {
			t.Errorf("guide link = %q", href)
		}
	}
}
