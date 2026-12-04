package server

import (
	"context"
	"net/url"
	"sort"

	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The CI of a branch's tip: the repo home's ref bar shows the shown
// branch's, and each dashboard repo row its base branch's, which is where
// the builds after each land report (CI without GitHub Actions, item 1).

// branchChecksOpen is the repo home query that opens the ref bar's checks
// list, the dashboard row's click-through.
const branchChecksOpen = "checks"

// branchChecksListURL is the repo home with its base branch's checks open.
func branchChecksListURL(ns, name string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "?" + branchChecksOpen + "=open"
}

// branchChecksView is cs, one commit's checks, for the views: failing
// first, then running, then the rest, each group by name.
func branchChecksView(cs []checks.Check, listURL string) views.BranchChecks {
	out := views.BranchChecks{State: string(checks.RollUp(cs)), ListURL: listURL}
	rank := func(o checks.Outcome) int {
		switch o {
		case checks.OutcomeFail:
			return 0
		case checks.OutcomeRunning:
			return 1
		}
		return 2
	}
	sorted := append([]checks.Check(nil), cs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if a, b := rank(sorted[i].Outcome), rank(sorted[j].Outcome); a != b {
			return a < b
		}
		return checkDisplayName(sorted[i]) < checkDisplayName(sorted[j])
	})
	for _, c := range sorted {
		out.Checks = append(out.Checks, views.BranchCheck{Name: checkDisplayName(c), Outcome: string(c.Outcome), URL: c.URL, Summary: c.Summary})
	}
	return out
}

// checkDisplayName is c's name as a policy pins it, kind first for any
// service but GitHub.
func checkDisplayName(c checks.Check) string {
	if c.Kind != "" && c.Kind != checks.KindGitHub {
		return c.Kind + ":" + c.CheckName
	}
	return c.CheckName
}

// repoHomeBranchChecks is the ref bar's checks of the shown branch's tip,
// open when the request asked for the list. Best-effort: a failed read
// shows none.
func (s *Server) repoHomeBranchChecks(ctx context.Context, ns, name, sha string, open bool) views.BranchChecks {
	if s.opts.Checks == nil || sha == "" {
		return views.BranchChecks{}
	}
	by, err := s.opts.Checks.ChecksForCommits(ctx, ns, name, []string{sha})
	if err != nil {
		log.WarnContext(ctx, "repo home: read the branch tip's checks", "repo", ns+"/"+name, "err", err)
		return views.BranchChecks{}
	}
	v := branchChecksView(by[sha], branchChecksListURL(ns, name))
	v.Open = open
	return v
}

// dashboardTableChecks gives each visible dashboard row its base branch
// tip's checks: the tips resolve in parallel, and the checks are one read.
// Best-effort: a repo whose tip or checks can't be read shows none.
func (s *Server) dashboardTableChecks(ctx context.Context, list *views.DashboardRepoList, home []registry.Repo) {
	if s.opts.Checks == nil || s.opts.Git == nil || len(list.Rows) == 0 {
		return
	}
	recs := dashboardPageRepos(*list, home)
	tips := make([]string, len(recs))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(dashboardRepoParallelism)
	for i := range recs {
		g.Go(func() error {
			rev, err := s.opts.Git.ResolveRev(gctx, recs[i].RepoID(), "refs/heads/"+recs[i].BaseBranch())
			if err == nil {
				tips[i] = rev.SHA
			}
			return nil
		})
	}
	_ = g.Wait()
	var reqs []checks.RepoCommits
	var idx []int
	for i, rec := range recs {
		if tips[i] != "" {
			reqs = append(reqs, checks.RepoCommits{Namespace: rec.Namespace, Name: rec.Name, SHAs: []string{tips[i]}})
			idx = append(idx, i)
		}
	}
	if len(reqs) == 0 {
		return
	}
	got, err := s.opts.Checks.ChecksForRepoCommits(ctx, reqs)
	if err != nil {
		log.WarnContext(ctx, "dashboard: read the base branches' checks", "err", err)
		return
	}
	byRepo := map[string]views.BranchChecks{}
	for k, i := range idx {
		rec := recs[i]
		byRepo[rec.QualifiedName()] = branchChecksView(got[k][tips[i]], branchChecksListURL(rec.Namespace, rec.Name))
	}
	for i := range list.Rows {
		list.Rows[i].Checks = byRepo[list.Rows[i].Namespace+"/"+list.Rows[i].Name]
	}
}
