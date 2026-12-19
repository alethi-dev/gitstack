package server

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestRepoHomeBranchGroupsIncludesInactiveBranches pins that every branch
// appears in the Stacks panel's data — even one with no open reviews and no
// uncovered commits — so the idle-branches footer can still reach it.
func TestRepoHomeBranchGroupsIncludesInactiveBranches(t *testing.T) {
	t.Parallel()
	branchRows := []views.RepoHomeBranch{
		{Name: "main"},
		{Name: "feat/no-activity"},
	}
	groups := repoHomeBranchGroups("ns", "name", "main", "main", branchRows, nil, nil, nil)
	if len(groups) != len(branchRows) {
		t.Fatalf("got %d groups, want %d (one per branch): %+v", len(groups), len(branchRows), groups)
	}
	for _, g := range groups {
		if g.Active {
			t.Errorf("%s has nothing open but is Active", g.BranchName)
		}
	}
}

// TestRepoHomeBranchGroupsStackRows pins the stack-row data: Active for
// branches with reviews or uncovered commits, per-review LGTM verdicts, and
// ordering by most recent push after the current branch.
func TestRepoHomeBranchGroupsStackRows(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	branchRows := []views.RepoHomeBranch{{Name: "main"}, {Name: "feat/old"}, {Name: "feat/new"}, {Name: "wip"}}
	agg := &views.OpenReviewsByBranch{Branches: []views.BranchGroup{
		{BranchName: "feat/new", Reviews: []views.OpenReviewRow{
			{ReviewID: "R3", BranchName: "feat/new", UpdatedAt: at(2 * time.Hour)},
			{ReviewID: "R4", BranchName: "feat/new", UpdatedAt: at(time.Hour)},
		}},
		{BranchName: "feat/old", Reviews: []views.OpenReviewRow{
			{ReviewID: "R1", BranchName: "feat/old", UpdatedAt: at(72 * time.Hour)},
		}},
	}}
	uncovered := map[string]views.UncoveredCommitSegment{"wip": {BranchName: "wip", CommitCount: 2}}
	groups := repoHomeBranchGroups("ns", "name", "main", "main", branchRows, agg, map[string]reviewpolicy.ApprovalStatus{
		"R3": {LGTMs: 1, Needed: 1},
		"R4": {Code: reviewpolicy.CodeNoLGTM, LGTMs: 1, Needed: 2, Script: true, Unmet: []reviewpolicy.UnmetRequirement{{Code: reviewpolicy.CodeNoLGTM, Phrase: "needs 1 more LGTM (1 of 2)"}}},
	}, uncovered)

	var order []string
	for _, g := range groups {
		order = append(order, g.BranchName)
	}
	want := []string{"main", "feat/new", "feat/old", "wip"}
	if len(order) != len(want) {
		t.Fatalf("order = %v; want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v; want %v (selected, then most recent push)", order, want)
		}
	}
	byName := map[string]views.RepoHomeBranchGroup{}
	for _, g := range groups {
		byName[g.BranchName] = g
	}
	if g := byName["main"]; g.Active || !g.Selected || !g.IsDefault {
		t.Errorf("main = %+v; want selected, default, not active", g)
	}
	fresh := byName["feat/new"]
	if !fresh.Active || fresh.LastActivity == "" {
		t.Errorf("feat/new = %+v; want active with last activity", fresh)
	}
	if !fresh.Reviews[0].HasLGTM || fresh.Reviews[1].HasLGTM {
		t.Errorf("feat/new LGTM = %v, %v; want R3 approved, R4 not", fresh.Reviews[0].HasLGTM, fresh.Reviews[1].HasLGTM)
	}
	if got := fresh.Reviews[1].Approval; got != "needs 1 more LGTM (1 of 2)" {
		t.Errorf("R4 approval = %q; want what the policy still needs", got)
	}
	if old := byName["feat/old"]; old.Reviews[0].HasLGTM {
		t.Errorf("R1 with no verdict = approved; want unapproved")
	}
	if g := byName["wip"]; !g.Active || g.OpenReviewCount != 0 {
		t.Errorf("wip = %+v; want active from uncovered commits alone", g)
	}
}

// TestRepoHomeOnlyTopReviewCIColorsAStack pins the stack CI rule on the Open
// stacks card: lower reviews' own tips keep stale runs from when they were the
// top, so only the top review's checks may set the stack's status. A stack
// whose lower tips failed but whose top passes never reads "CI failing"; a
// failing top does, ahead of the missing LGTM below it.
func TestRepoHomeOnlyTopReviewCIColorsAStack(t *testing.T) {
	t.Parallel()
	review := func(id string, lgtm bool) views.RepoHomeReview {
		return views.RepoHomeReview{ReviewID: id, Title: "title " + id, URL: "/dev/sandbox/reviews/" + id, Status: "open", TipSHA: id + "-tip", HasLGTM: lgtm}
	}
	failed := []githubinbound.Check{{CheckName: "lint", Status: "completed", Conclusion: "failure"}}
	passed := []githubinbound.Check{{CheckName: "lint", Status: "completed", Conclusion: "success"}}
	render := func(reviews []views.RepoHomeReview, byCommit map[string][]githubinbound.Check) (views.RepoHomeBranchGroup, string) {
		groups := []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/dev/sandbox?branch=main", Selected: true, IsDefault: true},
			{BranchName: "feat", BranchURL: "/dev/sandbox?branch=feat", Active: true, OpenReviewCount: len(reviews), Reviews: reviews},
		}
		if tips := stackTopTips(groups); len(tips) != 1 || tips[0] != reviews[len(reviews)-1].TipSHA {
			t.Fatalf("top tips = %v; want only the top review's tip", tips)
		}
		applyStackTopChecks(groups, githubinbound.NeutralByCommit(byCommit))
		var buf bytes.Buffer
		data := views.RepoHomeData{Namespace: "dev", Name: "sandbox", ReadmeBranch: "main", PrimaryBranch: "main", BranchGroups: groups}
		if err := views.RepoHome(data).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		// The stack card loads separately (the stack-cards fragment).
		if err := views.RepoStackCards("dev", "sandbox", groups).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render cards: %v", err)
		}
		return groups[1], buf.String()
	}

	t.Run("failing lower tips, passing top", func(t *testing.T) {
		g, html := render(
			[]views.RepoHomeReview{review("R1", true), review("R2", false), review("R3", true)},
			map[string][]githubinbound.Check{"R1-tip": failed, "R2-tip": failed, "R3-tip": passed},
		)
		for i, want := range []string{"", "", "success"} {
			if got := g.Reviews[i].CheckState; got != want {
				t.Errorf("%s CheckState = %q; want %q", g.Reviews[i].ReviewID, got, want)
			}
		}
		if strings.Contains(html, "CI failing") {
			t.Errorf("stale lower-tip failures marked the stack failing\n--- HTML ---\n%s", html)
		}
		// The approved top passed, but R2 still lacks an LGTM: not ready.
		for _, s := range []string{`data-ci="passed" data-lgtm="needed"`, `>Needs an LGTM: R2.</span>`} {
			if !strings.Contains(html, s) {
				t.Errorf("missing %q\n--- HTML ---\n%s", s, html)
			}
		}
	})

	t.Run("failing top", func(t *testing.T) {
		g, html := render(
			[]views.RepoHomeReview{review("R1", true), review("R2", false), review("R3", true)},
			map[string][]githubinbound.Check{"R1-tip": passed, "R2-tip": failed, "R3-tip": failed},
		)
		if g.Reviews[0].CheckState != "" || g.Reviews[1].CheckState != "" || g.Reviews[2].CheckState != "failure" {
			t.Errorf("check states = %q, %q, %q; want only the top failing", g.Reviews[0].CheckState, g.Reviews[1].CheckState, g.Reviews[2].CheckState)
		}
		for _, s := range []string{
			`data-ci="failing" data-lgtm="needed" title="CI failing · needs LGTM">`,
			`>CI failing on R3. It tests the whole stack.</span>`,
			`href="/dev/sandbox/reviews/R3"><span`, // the row opens its top review
		} {
			if !strings.Contains(html, s) {
				t.Errorf("missing %q\n--- HTML ---\n%s", s, html)
			}
		}
	})
}

// prURLReader answers GetPullRequestByReviewID from a review id to PR URL
// map and records the reviews it was asked about.
type prURLReader struct {
	fakeIssueReader
	urls  map[string]string
	asked []string
}

func (f *prURLReader) GetPullRequestByReviewID(_ context.Context, _, _, reviewID string) (githubinbound.PullRequest, bool, error) {
	f.asked = append(f.asked, reviewID)
	u, ok := f.urls[reviewID]
	return githubinbound.PullRequest{HTMLURL: u}, ok, nil
}

// TestWithStackPRURL pins the stack card's PR lookup: one query, for the
// topmost synced review, whose URL lands on a copy of the reviews; none for
// a native stack.
func TestWithStackPRURL(t *testing.T) {
	t.Parallel()
	reader := &prURLReader{urls: map[string]string{"R2": "https://github.com/acme/web/pull/12"}}
	s := &Server{opts: Options{Issues: reader}}
	reviews := []views.RepoHomeReview{{ReviewID: "R1", PRNumber: "11"}, {ReviewID: "R2", PRNumber: "12"}, {ReviewID: "R3"}}
	g := s.withStackPRURL(context.Background(), "acme", "web", views.RepoHomeBranchGroup{BranchName: "gh-pr", Reviews: reviews})
	if g.Reviews[1].PRURL != "https://github.com/acme/web/pull/12" || g.Reviews[0].PRURL != "" {
		t.Errorf("PR URLs = %q, %q; want only R2's", g.Reviews[0].PRURL, g.Reviews[1].PRURL)
	}
	if reviews[1].PRURL != "" {
		t.Errorf("lookup wrote through to the caller's reviews")
	}
	if strings.Join(reader.asked, ",") != "R2" {
		t.Errorf("looked up %v; want just R2", reader.asked)
	}

	reader.asked = nil
	s.withStackPRURL(context.Background(), "acme", "web", views.RepoHomeBranchGroup{Reviews: []views.RepoHomeReview{{ReviewID: "R9"}}})
	if len(reader.asked) != 0 {
		t.Errorf("native stack looked up %v", reader.asked)
	}
}

// Two files with the same content (so the same blob) in different folders
// each resolve their relative links and images against their own folder,
// though the render cache has seen the other one.
func TestRepositoryMarkdownCacheKeysOnPath(t *testing.T) {
	t.Parallel()
	const body = "![x](./img.png)\n\n[l](./doc.md)\n"
	const blob = "0123456789abcdef0123456789abcdef01234567"
	ct, err := openFixtureTree(t, seedCodeBrowseFixture(t), "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"a", "b", "a"} {
		out, err := renderRepositoryMarkdownHTML(context.Background(), ct, "ns", "name", dir+"/README.md", blob, body)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{dir + "/img.png", dir + "/doc.md"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s/README.md: output lacks %q:\n%s", dir, want, out)
			}
		}
	}
}

// readmePath picks any root file named readme, or readme with a markdown,
// rst or txt extension, in any case, markdown first; of names that tie,
// the first listed.
func TestReadmePath(t *testing.T) {
	t.Parallel()
	blob := func(name string) TreeEntry { return TreeEntry{Name: name, Kind: TreeEntryKindBlob, Mode: "100644"} }
	for _, c := range []struct {
		name string
		root []TreeEntry
		want string
	}{
		{"none", []TreeEntry{blob("main.go"), blob("readme.go")}, ""},
		{"rst", []TreeEntry{blob("README.rst"), blob("setup.py")}, "README.rst"},
		{"txt", []TreeEntry{blob("readme.txt")}, "readme.txt"},
		{"upper extension", []TreeEntry{blob("README.MD")}, "README.MD"},
		{"markdown over rst", []TreeEntry{blob("README.rst"), blob("readme.markdown")}, "readme.markdown"},
		{"md over markdown", []TreeEntry{blob("README.markdown"), blob("Readme.md")}, "Readme.md"},
		{"bare over txt", []TreeEntry{blob("README"), blob("README.txt")}, "README"},
		{"tie keeps the first", []TreeEntry{blob("README.md"), blob("readme.md")}, "README.md"},
		{"a folder is no readme", []TreeEntry{{Name: "README.md", Kind: TreeEntryKindTree, Mode: "040000"}, blob("README.txt")}, "README.txt"},
		{"a submodule is no readme", []TreeEntry{{Name: "README", Kind: TreeEntryKindBlob, Mode: "160000"}}, ""},
		{"other extensions", []TreeEntry{blob("README.html"), blob("readme.go")}, ""},
	} {
		if got := readmePath(c.root); got != c.want {
			t.Errorf("%s: readmePath = %q; want %q", c.name, got, c.want)
		}
	}
}
