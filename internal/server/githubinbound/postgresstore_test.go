package githubinbound_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func seedRepo(t *testing.T, q *db.Queries) {
	t.Helper()
	if err := q.InsertRepo(context.Background(), db.InsertRepoParams{
		ID:        repotest.ID("acme", "site"),
		Namespace: "acme", Name: "site", OwnerULID: "01OWNER",
		CreatedAt: "2026-06-13T00:00:00Z", Visibility: "private", DefaultBranch: "main",
		GHRepoID: 4242,
	}); err != nil {
		t.Fatalf("seed repo: %v", err)
	}
}

func TestUpsertIssueAndList(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)

	in := githubinbound.Issue{
		Namespace: "acme", Name: "site", Number: 7, GitHubID: 1001,
		Title: "Bug", State: "open", AuthorLogin: "octocat",
		Labels: []githubinbound.Label{{Name: "bug", Color: "d73a4a"}, {Name: "p1"}}, HTMLURL: "https://github.com/acme/site/issues/7",
		CreatedAt: "2026-06-13T01:00:00Z", UpdatedAt: "2026-06-13T01:00:00Z",
	}
	if err := s.UpsertIssue(ctx, in); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, err := s.ListIssues(ctx, "acme", "site", githubinbound.IssueQuery{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 || got[0].Number != 7 || got[0].Title != "Bug" {
		t.Fatalf("unexpected list: %+v", got)
	}
	if len(got[0].Labels) != 2 || got[0].Labels[0] != (githubinbound.Label{Name: "bug", Color: "d73a4a"}) || got[0].Labels[1] != (githubinbound.Label{Name: "p1"}) {
		t.Fatalf("labels not round-tripped: %+v", got[0].Labels)
	}
}

// A row stored before label colors were kept holds a plain array of names;
// it reads back as labels with no color.
func TestIssueLabelsStoredAsNamesReadBack(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)
	if err := s.UpsertIssue(ctx, githubinbound.Issue{
		Namespace: "acme", Name: "site", Number: 7, GitHubID: 1001, Title: "Bug", State: "open",
		CreatedAt: "2026-06-13T01:00:00Z", UpdatedAt: "2026-06-13T01:00:00Z",
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `UPDATE gh_issues SET labels = '["bug","p1"]' WHERE number = 7`); err != nil {
		t.Fatalf("write old labels: %v", err)
	}
	got, ok, err := s.GetIssue(ctx, "acme", "site", 7)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	want := []githubinbound.Label{{Name: "bug"}, {Name: "p1"}}
	if len(got.Labels) != 2 || got.Labels[0] != want[0] || got.Labels[1] != want[1] {
		t.Fatalf("labels = %+v, want %+v", got.Labels, want)
	}
}

func TestGetCheckRoundTripAndAbsent(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)

	if _, found, err := s.GetCheck(ctx, "acme", "site", "deadbeef", "build"); err != nil || found {
		t.Fatalf("GetCheck absent = (found %v, err %v); want (false, nil)", found, err)
	}

	in := githubinbound.Check{
		Namespace: "acme", Name: "site", CommitSHA: "deadbeef", CheckName: "build",
		Kind: "check_run", Status: "completed", Conclusion: "success",
		UpdatedAt: "2026-06-13T02:00:00Z",
	}
	if err := s.UpsertCheck(ctx, in); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, found, err := s.GetCheck(ctx, "acme", "site", "deadbeef", "build")
	if err != nil || !found {
		t.Fatalf("GetCheck = (found %v, err %v); want (true, nil)", found, err)
	}
	if got.Status != "completed" || got.Conclusion != "success" || got.Kind != "check_run" {
		t.Errorf("GetCheck row = %+v; want completed/success/check_run", got)
	}
}

// TestUpsertCheckNewestRunWins pins how two runs of one check on one commit
// share its row: the run with the larger GitHub id holds it, so the push
// run's cancellation, arriving after the dispatched run that cancelled it
// started, leaves the newer run's row alone.
func TestUpsertCheckNewestRunWins(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)
	run := func(id int64, status, conclusion, updated string) githubinbound.Check {
		return githubinbound.Check{
			Namespace: "acme", Name: "site", CommitSHA: "deadbeef", CheckName: "build",
			GitHubID: id, Kind: "check_run", Status: status, Conclusion: conclusion, UpdatedAt: updated,
		}
	}
	upsert := func(c githubinbound.Check) {
		t.Helper()
		if err := s.UpsertCheck(ctx, c); err != nil {
			t.Fatalf("upsert: %v", err)
		}
	}
	want := func(id int64, status, conclusion string) {
		t.Helper()
		got, found, err := s.GetCheck(ctx, "acme", "site", "deadbeef", "build")
		if err != nil || !found {
			t.Fatalf("GetCheck = (found %v, err %v)", found, err)
		}
		if got.GitHubID != id || got.Status != status || got.Conclusion != conclusion {
			t.Fatalf("row = id %d %s/%s; want id %d %s/%s", got.GitHubID, got.Status, got.Conclusion, id, status, conclusion)
		}
	}

	upsert(run(10, "in_progress", "", "2026-10-18T10:00:00Z")) // push run
	upsert(run(20, "queued", "", "2026-10-18T10:00:05Z"))      // dispatched run
	upsert(run(10, "completed", "cancelled", "2026-10-18T10:00:06Z"))
	want(20, "queued", "")

	// The same run moves forward by updated_at.
	upsert(run(20, "in_progress", "", "2026-10-18T10:00:30Z"))
	want(20, "in_progress", "")
	upsert(run(20, "queued", "", "2026-10-18T10:00:05Z")) // a late, older event of the same run
	want(20, "in_progress", "")

	// A newer run replaces the row even when its updated_at is empty (the
	// reconcile sends completed_at, which a running check lacks).
	upsert(run(30, "in_progress", "", ""))
	want(30, "in_progress", "")

	// Rows without an id fall back to updated_at.
	upsert(run(0, "completed", "success", "2026-10-18T11:00:00Z"))
	want(0, "completed", "success")
}

func TestUpsertPullRequestAndList(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)

	in := githubinbound.PullRequest{
		Namespace: "acme", Name: "site", Number: 12, GitHubID: 9001,
		Title: "Add widget", State: "open", AuthorLogin: "octocat", AuthorID: 583231,
		Labels: []string{"feature"}, HeadRef: "feature/widget", HeadSHA: "abc123",
		BaseRef: "main", HTMLURL: "https://github.com/acme/site/pull/12",
		CreatedAt: "2026-06-13T01:00:00Z", UpdatedAt: "2026-06-13T01:00:00Z",
	}
	if err := s.UpsertPullRequest(ctx, in); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, err := s.ListPullRequests(ctx, "acme", "site", "open")
	if err != nil || len(got) != 1 || got[0].Number != 12 || got[0].HeadSHA != "abc123" {
		t.Fatalf("list: %+v err=%v", got, err)
	}
	if len(got[0].Labels) != 1 || got[0].Labels[0] != "feature" {
		t.Fatalf("labels not round-tripped: %+v", got[0].Labels)
	}
	if got[0].AuthorID != 583231 {
		t.Fatalf("author id not round-tripped: %d", got[0].AuthorID)
	}

	if err := s.SetPullRequestReviewID(ctx, "acme", "site", 12, "R7"); err != nil {
		t.Fatal(err)
	}
	byID, ok, err := s.GetPullRequestByReviewID(ctx, "acme", "site", "R7")
	if err != nil || !ok || byID.Number != 12 {
		t.Fatalf("by review id: %+v ok=%v err=%v", byID, ok, err)
	}

	// stale event must not regress head.
	stale := in
	stale.HeadSHA = "stale"
	stale.UpdatedAt = "2026-06-12T00:00:00Z"
	if err := s.UpsertPullRequest(ctx, stale); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := s.GetPullRequest(ctx, "acme", "site", 12)
	if cur.HeadSHA != "abc123" {
		t.Fatalf("stale event regressed head: %+v", cur)
	}
}

func TestPullRequestRequestedReviewersRoundTrip(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)
	octocat := githubinbound.PRReviewer{ID: 583231, Login: "octocat"}
	hubot := githubinbound.PRReviewer{ID: 2, Login: "hubot"}

	in := githubinbound.PullRequest{
		Namespace: "acme", Name: "site", Number: 12, State: "open",
		UpdatedAt:          "2026-06-13T02:00:00Z",
		RequestedReviewers: []githubinbound.PRReviewer{octocat, hubot},
	}
	if err := s.UpsertPullRequest(ctx, in); err != nil {
		t.Fatal(err)
	}
	reviewersOf := func() []githubinbound.PRReviewer {
		t.Helper()
		pr, ok, err := s.GetPullRequest(ctx, "acme", "site", 12)
		if err != nil || !ok {
			t.Fatalf("get: ok=%v err=%v", ok, err)
		}
		return pr.RequestedReviewers
	}
	if got := reviewersOf(); len(got) != 2 || got[0] != octocat || got[1] != hubot {
		t.Fatalf("after upsert = %+v; want [octocat hubot]", got)
	}

	// A review event older than the row changes nothing.
	changed, err := s.SetPullRequestRequestedReviewers(ctx, "acme", "site", 12, nil, "2026-06-13T01:00:00Z")
	if err != nil || changed {
		t.Fatalf("stale set: changed=%v err=%v; want unchanged", changed, err)
	}
	// A current one replaces the list and reports the change.
	changed, err = s.SetPullRequestRequestedReviewers(ctx, "acme", "site", 12, []githubinbound.PRReviewer{hubot}, "2026-06-13T02:00:00Z")
	if err != nil || !changed {
		t.Fatalf("set: changed=%v err=%v; want changed", changed, err)
	}
	if got := reviewersOf(); len(got) != 1 || got[0] != hubot {
		t.Fatalf("after set = %+v; want [hubot]", got)
	}
	// The same list again is not a change.
	changed, err = s.SetPullRequestRequestedReviewers(ctx, "acme", "site", 12, []githubinbound.PRReviewer{hubot}, "2026-06-13T03:00:00Z")
	if err != nil || changed {
		t.Fatalf("repeat set: changed=%v err=%v; want unchanged", changed, err)
	}

	// An upsert with nobody requested clears the list.
	in.RequestedReviewers, in.UpdatedAt = nil, "2026-06-13T04:00:00Z"
	if err := s.UpsertPullRequest(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got := reviewersOf(); len(got) != 0 {
		t.Fatalf("after clearing upsert = %+v; want none", got)
	}
}

func TestUpsertIssueMonotonicGuard(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)

	newer := githubinbound.Issue{Namespace: "acme", Name: "site", Number: 7, Title: "Newer", State: "open", UpdatedAt: "2026-06-13T05:00:00Z"}
	if err := s.UpsertIssue(ctx, newer); err != nil {
		t.Fatal(err)
	}
	stale := githubinbound.Issue{Namespace: "acme", Name: "site", Number: 7, Title: "Stale", State: "closed", UpdatedAt: "2026-06-13T01:00:00Z"}
	if err := s.UpsertIssue(ctx, stale); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.GetIssue(ctx, "acme", "site", 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Newer" || got.State != "open" {
		t.Fatalf("stale event clobbered newer row: %+v", got)
	}
}

// ListIssues filters by state, title, label (in either stored label form)
// and number, keeps only listed numbers when asked, and pages; CountIssues
// counts each state under the same filters.
func TestListIssuesQuery(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)
	for _, in := range []githubinbound.Issue{
		{Number: 1, Title: "Login drops the CSRF token", State: "open", Labels: []githubinbound.Label{{Name: "Bug", Color: "d73a4a"}}, UpdatedAt: "2026-06-13T01:00:00Z"},
		{Number: 2, Title: "Document the webhook payload", State: "open", Labels: []githubinbound.Label{{Name: "docs"}}, UpdatedAt: "2026-06-13T02:00:00Z"},
		{Number: 3, Title: "A retry charged a card twice", State: "closed", StateReason: "completed", UpdatedAt: "2026-06-13T03:00:00Z"},
		{Number: 4, Title: "Login by fax", State: "closed", StateReason: "not_planned", UpdatedAt: "2026-06-13T04:00:00Z"},
	} {
		in.Namespace, in.Name, in.GitHubID = "acme", "site", int64(1000+in.Number)
		if err := s.UpsertIssue(ctx, in); err != nil {
			t.Fatalf("upsert #%d: %v", in.Number, err)
		}
	}
	// #4 keeps its labels the way rows written before colors did.
	if _, err := sqlDB.ExecContext(ctx, `UPDATE gh_issues SET labels = '["bug"]' WHERE number = 4`); err != nil {
		t.Fatalf("write old labels: %v", err)
	}
	numbers := func(issues []githubinbound.Issue) []int {
		out := []int{}
		for _, i := range issues {
			out = append(out, i.Number)
		}
		return out
	}
	for name, tc := range map[string]struct {
		q    githubinbound.IssueQuery
		want []int
		open int
		shut int
	}{
		"all":            {githubinbound.IssueQuery{}, []int{4, 3, 2, 1}, 2, 2},
		"open":           {githubinbound.IssueQuery{State: "open"}, []int{2, 1}, 2, 2},
		"closed":         {githubinbound.IssueQuery{State: "closed"}, []int{4, 3}, 2, 2},
		"title":          {githubinbound.IssueQuery{Title: "LOGIN"}, []int{4, 1}, 1, 1},
		"label":          {githubinbound.IssueQuery{Label: "bug"}, []int{4, 1}, 1, 1},
		"label and open": {githubinbound.IssueQuery{Label: "BUG", State: "open"}, []int{1}, 1, 1},
		"number":         {githubinbound.IssueQuery{Number: 3}, []int{3}, 0, 1},
		"only numbers":   {githubinbound.IssueQuery{OnlyNumbers: true, Numbers: []int{1, 3}}, []int{3, 1}, 1, 1},
		"only none":      {githubinbound.IssueQuery{OnlyNumbers: true}, []int{}, 0, 0},
		"page":           {githubinbound.IssueQuery{Limit: 2, Offset: 1}, []int{3, 2}, 2, 2},
	} {
		got, err := s.ListIssues(ctx, "acme", "site", tc.q)
		if err != nil {
			t.Fatalf("%s: list: %v", name, err)
		}
		if g := numbers(got); !slices.Equal(g, tc.want) {
			t.Errorf("%s: issues = %v, want %v", name, g, tc.want)
		}
		c, err := s.CountIssues(ctx, "acme", "site", tc.q)
		if err != nil {
			t.Fatalf("%s: count: %v", name, err)
		}
		if c.Open != tc.open || c.Closed != tc.shut {
			t.Errorf("%s: counts = %+v, want open %d closed %d", name, c, tc.open, tc.shut)
		}
	}
}

// The repo's labels are listed once per name, each in the color of its
// newest issue that has one; a deleted issue's labels are left out.
func TestListIssueLabels(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)
	for _, in := range []githubinbound.Issue{
		{Number: 1, GitHubID: 1, Labels: []githubinbound.Label{{Name: "bug", Color: "aaaaaa"}, {Name: "later"}}, UpdatedAt: "2026-06-01T00:00:00Z"},
		{Number: 2, GitHubID: 2, Labels: []githubinbound.Label{{Name: "Bug", Color: "d73a4a"}}, UpdatedAt: "2026-06-02T00:00:00Z"},
		{Number: 3, GitHubID: 3, Labels: []githubinbound.Label{{Name: "gone", Color: "000000"}}, UpdatedAt: "2026-06-03T00:00:00Z", Deleted: true},
	} {
		in.Namespace, in.Name, in.Title, in.State, in.CreatedAt = "acme", "site", "x", "open", in.UpdatedAt
		if err := s.UpsertIssue(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListIssueLabels(ctx, "acme", "site")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !strings.EqualFold(got[0].Name, "bug") || got[0].Color != "d73a4a" || got[1].Name != "later" || got[1].Color != "" {
		t.Errorf("labels = %+v", got)
	}
}
