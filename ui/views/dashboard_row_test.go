package views_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestDashboardRepoRowClickTargets pins the repo row's click targets: the repo
// link stretches over the whole row, while the GitHub mark and stack chips sit
// above it so they keep their own destinations.
func TestDashboardRepoRowClickTargets(t *testing.T) {
	list := views.DashboardRepoList{
		BaseURL: "/dev",
		Page:    1, TotalPages: 1, Total: 2, From: 1, To: 2,
		Rows: []views.DashboardRepoRow{
			{
				Namespace: "dev", Name: "linked", URL: "/dev/linked", Visibility: "private",
				GitHubURL: "https://github.com/dev/linked",
				Stacks: []views.DashboardStackChip{
					{Branch: "feature", URL: "/dev/linked/reviews/R1", Status: views.DashboardStackNeedsYou, Tooltip: "t"},
				},
			},
			{Namespace: "dev", Name: "plain", URL: "/dev/plain", Visibility: "public"},
		},
	}
	var buf bytes.Buffer
	if err := views.DashboardReposFragment(list).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	doc := htmltest.Parse(t, buf.String())
	row := doc.One(`[data-dashboard-repo="dev/linked"]`)
	link := row.One(`a[data-dashboard-repo-link][href="/dev/linked"]`)
	if got := link.Text(); got != "dev/linked" {
		t.Errorf("repo link text = %q; want dev/linked", got)
	}
	github := row.One(`a[href="https://github.com/dev/linked"][data-tip="Synced with GitHub"][target="_blank"]`)
	chip := row.One(`a[data-dashboard-stack][href="/dev/linked/reviews/R1"]`)
	if n := doc.Count(`[data-tip="Synced with GitHub"]`); n != 1 {
		t.Errorf("GitHub mark count = %d, want 1 (linked repo only)", n)
	}

	// Whether a click lands on the repo or on a mark above it is decided
	// only by CSS: the repo link's ::after box covers the row, and the other
	// links stack over it. These class tokens are that click-target contract,
	// not styling.
	has := func(n htmltest.Node, tokens ...string) bool {
		classes := strings.Fields(n.Attr("class"))
		for _, tok := range tokens {
			if !slices.Contains(classes, tok) {
				return false
			}
		}
		return true
	}
	if !has(link, "after:absolute", "after:inset-0") {
		t.Errorf("repo link should stretch over the row (after:inset-0): class=%q", link.Attr("class"))
	}
	for name, n := range map[string]htmltest.Node{"GitHub mark": github, "stack chip": chip} {
		if !has(n, "relative", "z-[1]") {
			t.Errorf("%s should sit above the stretched repo link (relative z-[1]): class=%q", name, n.Attr("class"))
		}
	}
	// The row reads as one target: a pointer cursor and a trailing chevron.
	if !has(row, "cursor-pointer", "group/drow") {
		t.Errorf("repo row should show a pointer: class=%q", row.Attr("class"))
	}
	row.Assert(`[data-dashboard-row-chevron][aria-hidden="true"] svg`)
}

// TestDashboardRepoRowNamespaceAvatar pins the namespace square: the owner's
// GitHub avatar sits over the initials, and a namespace without one keeps
// the initials alone.
func TestDashboardRepoRowNamespaceAvatar(t *testing.T) {
	const avatar = "https://avatars.githubusercontent.com/u/262333907?v=4"
	list := views.DashboardRepoList{
		BaseURL: "/dev",
		Page:    1, TotalPages: 1, Total: 2, From: 1, To: 2,
		Rows: []views.DashboardRepoRow{
			{Namespace: "acme", Name: "web", URL: "/acme/web", Visibility: "public", AvatarURL: avatar},
			{Namespace: "dev", Name: "plain", URL: "/dev/plain", Visibility: "public"},
		},
	}
	var buf bytes.Buffer
	if err := views.DashboardReposFragment(list).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	doc := htmltest.Parse(t, buf.String())
	img := doc.One(`[data-dashboard-repo="acme/web"] img`)
	if got := img.Attr("src"); got != avatar {
		t.Errorf("avatar src = %q, want %q", got, avatar)
	}
	if n := doc.Count(`[data-dashboard-repo="dev/plain"] img`); n != 0 {
		t.Errorf("namespace without an avatar drew %d images, want 0", n)
	}
}
