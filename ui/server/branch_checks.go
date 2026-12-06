package server

import (
	"context"
	"net/url"
	"sort"
	"strconv"

	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/pushpolicy"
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
// open when the request asked for the list; a tip with none of its own
// that a squash or rebase land made shows its land's (landedTipChecks).
// Best-effort: a failed read shows none.
func (s *Server) repoHomeBranchChecks(ctx context.Context, rec *registry.Repo, sha string, open bool) views.BranchChecks {
	if s.opts.Checks == nil || sha == "" {
		return views.BranchChecks{}
	}
	by, err := s.opts.Checks.ChecksForCommits(ctx, rec.Namespace, rec.Name, []string{sha})
	if err != nil {
		log.WarnContext(ctx, "repo home: read the branch tip's checks", "repo", rec.QualifiedName(), "err", err)
		return views.BranchChecks{}
	}
	cs, from := by[sha], ""
	if len(cs) == 0 {
		cs, from = s.landedTipChecks(ctx, rec, sha)
	}
	v := branchChecksView(cs, branchChecksListURL(rec.Namespace, rec.Name))
	v.CarriedFrom, v.Open = from, open
	return v
}

// landedTipChecks are the checks of the reviewed tip a squash or rebase
// land made sha from, and that tip, when sha is a land's commit and has
// no checks of its own: such a commit was never checked itself, and the
// land was checked on that tip. A land leaves its base at its top
// review's commit, so a branch tip's own review was reviewed at the
// land's top tip, where its batch checks ran. Nothing for any other
// commit, a fast-forward land's included (it is the reviewed tip).
// Best-effort: a failed read is none.
func (s *Server) landedTipChecks(ctx context.Context, rec *registry.Repo, sha string) ([]checks.Check, string) {
	cs, from := s.landedTipChecksOf(ctx, []registry.Repo{*rec}, []string{sha})
	return cs[0], from[0]
}

// landedTipChecksOf is landedTipChecks of shas[i] in recs[i] for each i,
// at the same index, in two reads however many repos: the reviews that
// landed as the commits (LandedReviewsOf), then their reviewed tips'
// checks.
func (s *Server) landedTipChecksOf(ctx context.Context, recs []registry.Repo, shas []string) ([][]checks.Check, []string) {
	cs, from := make([][]checks.Check, len(recs)), make([]string, len(recs))
	if len(recs) == 0 {
		return cs, from
	}
	reqs := make([]gitserver.LandedRequest, len(recs))
	for i := range recs {
		reqs[i] = gitserver.LandedRequest{Repo: recs[i].RepoID(), SHA: shas[i]}
	}
	landed, err := s.reviews().LandedReviewsOf(ctx, reqs)
	if err != nil || len(landed) != len(recs) {
		if err != nil {
			log.WarnContext(ctx, "read the reviews that landed as branch tips", "repos", len(recs), "err", err)
		}
		return cs, from
	}
	tips := make([]string, len(recs))
	var creqs []checks.RepoCommits
	var at []int
	for i, l := range landed {
		if len(l) == 0 {
			continue
		}
		ps := l[0].Review.Patchsets
		if len(ps) == 0 || ps[len(ps)-1].TipSHA == shas[i] {
			continue
		}
		tips[i] = ps[len(ps)-1].TipSHA
		creqs = append(creqs, checks.RepoCommits{Namespace: recs[i].Namespace, Name: recs[i].Name, SHAs: []string{tips[i]}})
		at = append(at, i)
	}
	if len(creqs) == 0 {
		return cs, from
	}
	got, err := s.opts.Checks.ChecksForRepoCommits(ctx, creqs)
	if err != nil || len(got) != len(creqs) {
		if err != nil {
			log.WarnContext(ctx, "read landed tips' reviewed checks", "repos", len(creqs), "err", err)
		}
		return cs, from
	}
	for k, i := range at {
		if c := got[k][tips[i]]; len(c) > 0 {
			cs[i], from[i] = c, tips[i]
		}
	}
	return cs, from
}

// dashboardTableChecks gives each visible dashboard row its base branch
// tip, which dashboard-live.js matches check events against, and that
// tip's checks: the tips resolve in parallel, and the checks are one read,
// as are the lands behind the tips with none of their own. Best-effort: a
// repo whose tip or checks can't be read shows none. It marks the rows
// whose base is policy broken too.
func (s *Server) dashboardTableChecks(ctx context.Context, list *views.DashboardRepoList, home []registry.Repo) {
	s.dashboardPolicyBroken(ctx, list, home)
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
	baseTips := map[string]string{}
	for i, rec := range recs {
		if tips[i] != "" {
			reqs = append(reqs, checks.RepoCommits{Namespace: rec.Namespace, Name: rec.Name, SHAs: []string{tips[i]}})
			idx = append(idx, i)
			baseTips[rec.QualifiedName()] = tips[i]
		}
	}
	for i := range list.Rows {
		list.Rows[i].BaseTip = baseTips[list.Rows[i].Namespace+"/"+list.Rows[i].Name]
	}
	if len(reqs) == 0 {
		return
	}
	got, err := s.opts.Checks.ChecksForRepoCommits(ctx, reqs)
	if err != nil {
		log.WarnContext(ctx, "dashboard: read the base branches' checks", "err", err)
		return
	}
	// A tip with no checks of its own that a squash or rebase land made
	// shows its land's (landedTipChecks).
	var bare []registry.Repo
	var bareTips []string
	var bareAt []int
	for k, i := range idx {
		if len(got[k][tips[i]]) == 0 {
			bare, bareTips, bareAt = append(bare, recs[i]), append(bareTips, tips[i]), append(bareAt, k)
		}
	}
	carried := make([][]checks.Check, len(idx))
	from := make([]string, len(idx))
	landedCS, landedFrom := s.landedTipChecksOf(ctx, bare, bareTips)
	for j, k := range bareAt {
		carried[k], from[k] = landedCS[j], landedFrom[j]
	}
	byRepo := map[string]views.BranchChecks{}
	for k, i := range idx {
		rec := recs[i]
		cs := got[k][tips[i]]
		if from[k] != "" {
			cs = carried[k]
		}
		v := branchChecksView(cs, branchChecksListURL(rec.Namespace, rec.Name))
		v.CarriedFrom = from[k]
		byRepo[rec.QualifiedName()] = v
	}
	for i := range list.Rows {
		list.Rows[i].Checks = byRepo[list.Rows[i].Namespace+"/"+list.Rows[i].Name]
	}
}

// PolicyBrokenReader reads the base branches whose push(p) failed on their
// newest update (a pushpolicy.Store): repo id to that evaluation, repos
// whose base is fine left out.
type PolicyBrokenReader interface {
	BrokenBases(ctx context.Context, repoIDs []string) (map[string]pushpolicy.Evaluation, error)
}

// policyBrokenView is e, a broken base evaluation of ns/name, for the
// views.
func policyBrokenView(ns, name string, e pushpolicy.Evaluation) *views.PolicyBroken {
	out := &views.PolicyBroken{Error: e.Broken.Error, Line: e.Broken.LineNumber(), Source: e.Broken.Line, SHA: e.Commit,
		ReviewID: e.ReviewID, ListURL: branchChecksListURL(ns, name)}
	if e.PolicySHA != "" {
		out.FileURL = "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/blob/" + url.PathEscape(e.PolicySHA) + "/" + escapePath(policyscript.Path)
		if out.Line > 0 {
			out.FileURL += "#L" + strconv.Itoa(out.Line)
		}
	}
	if e.ReviewID != "" {
		out.ReviewURL = "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/reviews/" + url.PathEscape(e.ReviewID)
	}
	return out
}

// repoHomePolicyBroken is rec's base branch's "policy broken" state, nil
// when it is fine. Best-effort: a failed read shows none.
func (s *Server) repoHomePolicyBroken(ctx context.Context, rec *registry.Repo) *views.PolicyBroken {
	if s.opts.PolicyBroken == nil {
		return nil
	}
	got, err := s.opts.PolicyBroken.BrokenBases(ctx, []string{rec.ID})
	if err != nil {
		log.WarnContext(ctx, "repo home: read the base branch's push(p) state", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	if e, ok := got[rec.ID]; ok {
		return policyBrokenView(rec.Namespace, rec.Name, e)
	}
	return nil
}

// dashboardPolicyBroken marks each visible dashboard row whose base
// branch is policy broken, in one read. Best-effort.
func (s *Server) dashboardPolicyBroken(ctx context.Context, list *views.DashboardRepoList, home []registry.Repo) {
	if s.opts.PolicyBroken == nil || len(list.Rows) == 0 {
		return
	}
	recs := dashboardPageRepos(*list, home)
	ids := make([]string, len(recs))
	for i, rec := range recs {
		ids[i] = rec.ID
	}
	got, err := s.opts.PolicyBroken.BrokenBases(ctx, ids)
	if err != nil {
		log.WarnContext(ctx, "dashboard: read the base branches' push(p) state", "err", err)
		return
	}
	if len(got) == 0 {
		return
	}
	byName := map[string]*views.PolicyBroken{}
	for _, rec := range recs {
		if e, ok := got[rec.ID]; ok {
			byName[rec.QualifiedName()] = policyBrokenView(rec.Namespace, rec.Name, e)
		}
	}
	for i := range list.Rows {
		list.Rows[i].PolicyBroken = byName[list.Rows[i].Namespace+"/"+list.Rows[i].Name]
	}
}
