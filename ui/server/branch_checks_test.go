package server

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/pushpolicy"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestBranchChecksView(t *testing.T) {
	v := branchChecksView([]checks.Check{
		{Integration: "github", Kind: "github", CheckName: "lint", Outcome: checks.OutcomePass},
		{Integration: "01BK", Kind: "buildkite", CheckName: "api/test", Outcome: checks.OutcomeRunning, Summary: "3 of 9"},
		{Integration: "01BK", Kind: "buildkite", CheckName: "api", Outcome: checks.OutcomeFail, URL: "https://bk/1"},
	}, "/acme/api?checks=open")
	if v.State != "failure" || v.ListURL != "/acme/api?checks=open" || len(v.Checks) != 3 {
		t.Fatalf("view = %+v", v)
	}
	if v.Checks[0].Name != "buildkite:api" || v.Checks[1].Name != "buildkite:api/test" || v.Checks[1].Summary != "3 of 9" || v.Checks[2].Name != "lint" {
		t.Fatalf("order = %+v; want failing, running, then the rest, kinds pinned except GitHub", v.Checks)
	}
	if got := branchChecksView(nil, ""); got.State != "" || len(got.Checks) != 0 {
		t.Fatalf("no checks = %+v", got)
	}
}

type fakePolicyBroken map[string]pushpolicy.Evaluation

func (f fakePolicyBroken) BrokenBases(_ context.Context, ids []string) (map[string]pushpolicy.Evaluation, error) {
	out := map[string]pushpolicy.Evaluation{}
	for _, id := range ids {
		if e, ok := f[id]; ok {
			out[id] = e
		}
	}
	return out, nil
}

func TestPolicyBrokenData(t *testing.T) {
	broken := pushpolicy.Evaluation{RepoID: "01API", Commit: "c0ffee", PolicySHA: "abc123", ReviewID: "R9",
		Broken: pushpolicy.Broken{Error: ".gitstack/policy.star:5:29: unknown binary op", Pos: "5:29", Line: "    return x + None"}}
	s := &Server{opts: Options{PolicyBroken: fakePolicyBroken{"01API": broken}}}
	got := s.repoHomePolicyBroken(context.Background(), &registry.Repo{ID: "01API", Namespace: "acme", Name: "api"})
	want := views.PolicyBroken{Error: broken.Broken.Error, Line: 5, Source: "    return x + None", SHA: "c0ffee",
		FileURL: "/acme/api/blob/abc123/.gitstack/policy.star#L5", ReviewID: "R9", ReviewURL: "/acme/api/reviews/R9",
		ListURL: "/acme/api?checks=open"}
	if got == nil || *got != want {
		t.Fatalf("repo home = %+v, want %+v", got, want)
	}
	if got := s.repoHomePolicyBroken(context.Background(), &registry.Repo{ID: "01WEB", Namespace: "acme", Name: "web"}); got != nil {
		t.Fatalf("a fine base = %+v", got)
	}

	list := views.DashboardRepoList{Rows: []views.DashboardRepoRow{{Namespace: "acme", Name: "api"}, {Namespace: "acme", Name: "web"}}}
	s.dashboardPolicyBroken(context.Background(), &list, []registry.Repo{{ID: "01API", Namespace: "acme", Name: "api"}, {ID: "01WEB", Namespace: "acme", Name: "web"}})
	if list.Rows[0].PolicyBroken == nil || list.Rows[0].PolicyBroken.ReviewURL != "/acme/api/reviews/R9" || list.Rows[1].PolicyBroken != nil {
		t.Fatalf("dashboard rows = %+v", list.Rows)
	}
}

// fakeCommitChecks serves checks by commit, the same for every repo.
type fakeCommitChecks map[string][]checks.Check

func (f fakeCommitChecks) ChecksForCommits(_ context.Context, _, _ string, shas []string) (map[string][]checks.Check, error) {
	out := map[string][]checks.Check{}
	for _, sha := range shas {
		if cs, ok := f[sha]; ok {
			out[sha] = cs
		}
	}
	return out, nil
}

func (f fakeCommitChecks) ChecksForRepoCommits(ctx context.Context, reqs []checks.RepoCommits) ([]map[string][]checks.Check, error) {
	out := make([]map[string][]checks.Check, len(reqs))
	for i, r := range reqs {
		out[i], _ = f.ChecksForCommits(ctx, r.Namespace, r.Name, r.SHAs)
	}
	return out, nil
}

// fakeLandedReviews answers the landed review whose landed commit a
// filter names.
type fakeLandedReviews struct {
	gitserver.ReviewReads
	landed []store.Review
}

func (f fakeLandedReviews) ListReviews(_ context.Context, _ gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error) {
	var out []gitserver.ReviewRecord
	for _, r := range f.landed {
		if filter.Status == store.StatusLanded && r.LandedCommitSHA == filter.LandedCommitSHA {
			out = append(out, gitserver.ReviewRecord{Review: r})
		}
	}
	return out, nil
}

func (f fakeLandedReviews) LandedReviewsOf(ctx context.Context, reqs []gitserver.LandedRequest) ([][]gitserver.ReviewRecord, error) {
	out := make([][]gitserver.ReviewRecord, len(reqs))
	for i, req := range reqs {
		out[i], _ = f.ListReviews(ctx, req.Repo, store.Filter{Status: store.StatusLanded, LandedCommitSHA: req.SHA})
	}
	return out, nil
}

// fakeTips resolves each repo's base branch to its tip.
type fakeTips struct {
	gitserver.Reads
	tips map[string]string
}

func (f fakeTips) ResolveRev(_ context.Context, repo gitserver.RepoID, _ string) (gitserver.ResolvedRev, error) {
	return gitserver.ResolvedRev{SHA: f.tips[repo.ID]}, nil
}

// TestBranchChecksCarryTheLand: a branch tip a squash or rebase land made
// has no checks of its own until something runs on it; the ref bar and the
// dashboard row show the checks of the reviewed tip it came from, labeled
// with that tip. Once the tip has its own (a push(p) run), those show; a
// fast-forward land's tip and a commit no land made carry nothing.
func TestBranchChecksCarryTheLand(t *testing.T) {
	const squash, reviewed, own, ff, direct = "5aaaaaaaaa", "7bbbbbbbbb", "0ccccccccc", "fddddddddd", "deeeeeeeee"
	pass := []checks.Check{{CheckName: "build", Kind: checks.KindGitHub, Outcome: checks.OutcomePass}}
	running := []checks.Check{{CheckName: "build", Kind: checks.KindGitHub, Outcome: checks.OutcomeRunning}}
	reviews := fakeLandedReviews{landed: []store.Review{
		{ReviewID: "R1", Status: store.StatusLanded, LandedCommitSHA: squash, Patchsets: []store.Patchset{{TipSHA: reviewed}}},
		{ReviewID: "R2", Status: store.StatusLanded, LandedCommitSHA: own, Patchsets: []store.Patchset{{TipSHA: reviewed}}},
		{ReviewID: "R3", Status: store.StatusLanded, LandedCommitSHA: ff, Patchsets: []store.Patchset{{TipSHA: ff}}},
	}}
	s := &Server{opts: Options{Checks: fakeCommitChecks{reviewed: pass, own: running}, Reviews: reviews}}
	ctx := context.Background()
	rec := &registry.Repo{ID: "01API", Namespace: "acme", Name: "api"}
	for _, tt := range []struct {
		name, sha, state, from string
	}{
		{name: "a squash land's tip", sha: squash, state: "success", from: reviewed},
		{name: "a land's tip with a run of its own", sha: own, state: "pending"},
		{name: "a fast-forward land's tip", sha: ff},
		{name: "a commit no land made", sha: direct},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := s.repoHomeBranchChecks(ctx, rec, tt.sha, false)
			if v.State != tt.state || v.CarriedFrom != tt.from {
				t.Fatalf("ref bar = %+v; want %q from %q", v, tt.state, tt.from)
			}
		})
	}

	s.opts.Git = fakeTips{tips: map[string]string{"01API": squash, "01WEB": own, "01CLI": direct}}
	home := []registry.Repo{{ID: "01API", Namespace: "acme", Name: "api"}, {ID: "01WEB", Namespace: "acme", Name: "web"}, {ID: "01CLI", Namespace: "acme", Name: "cli"}}
	list := views.DashboardRepoList{Rows: []views.DashboardRepoRow{{Namespace: "acme", Name: "api"}, {Namespace: "acme", Name: "web"}, {Namespace: "acme", Name: "cli"}}}
	s.dashboardTableChecks(ctx, &list, home)
	if c := list.Rows[0].Checks; c.State != "success" || c.CarriedFrom != reviewed {
		t.Errorf("dashboard row of a squash tip = %+v; want the reviewed tip's checks", c)
	}
	if c := list.Rows[1].Checks; c.State != "pending" || c.CarriedFrom != "" {
		t.Errorf("dashboard row of a tip with its own run = %+v", c)
	}
	if c := list.Rows[2].Checks; len(c.Checks) != 0 || c.CarriedFrom != "" {
		t.Errorf("dashboard row of a direct push = %+v; want none", c)
	}
	// Each row names its base tip, whose checks a live row follows.
	for i, want := range []string{squash, own, direct} {
		if got := list.Rows[i].BaseTip; got != want {
			t.Errorf("row %d base tip = %q; want %q", i, got, want)
		}
	}
}
