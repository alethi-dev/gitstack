package httpapi

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// The sweep of GitHub's gitstack/ci/ branches: each GitHub Actions check
// request runs on gitstack/ci/<request id> (pushCheckRef), deleted once
// the request no longer needs it (dropCheckRef). A deletion the mirror
// failed, or a restart dropped from its queue, would leave the branch on
// GitHub for good, so the check-deadlines job also lists each linked
// repo's gitstack/ci/ branches through the GitHub App, at most once per
// checkBranchSweepEvery, and deletes those whose request is done, and
// those that name no request of the repo once older than
// checkBranchUnknownAge.

// checkBranchSweepEvery is how often one repo's branches are listed.
const checkBranchSweepEvery = time.Hour

// checkBranchUnknownAge is how old a branch naming no request of its repo
// must be to go: a newer one may be a request whose row the sweep read
// before it was written. A name that is no request id at all (an older
// server's gitstack/ci/R<n> review branch) has no age and goes.
const checkBranchUnknownAge = 24 * time.Hour

// checkBranchSweeps is when each repo's branches were last listed.
type checkBranchSweeps struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// due reports whether repoID's branches are due a listing at now, and if
// so records it.
func (c *checkBranchSweeps) due(repoID string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if at, ok := c.last[repoID]; ok && now.Sub(at) < checkBranchSweepEvery {
		return false
	}
	if c.last == nil {
		c.last = map[string]time.Time{}
	}
	c.last[repoID] = now
	return true
}

// sweepCheckBranches deletes the gitstack/ci/ branches GitStack no longer
// needs from the GitHub mirror of each repo with a GitHub Actions builder
// that is due a sweep. Best effort: a repo it can't list waits for its
// next turn.
func (s *Server) sweepCheckBranches(ctx context.Context, now time.Time) {
	lister, ok := githubapp.Current(s.ghAppProvider).(githubapp.CIBranchLister)
	if !ok || s.integrations == nil || s.ciRequests == nil || s.mirror == nil {
		return
	}
	builders, err := s.integrations.OfKind(ctx, checks.KindGitHub)
	if err != nil {
		log.WarnContext(ctx, "ci: list GitHub builders to sweep", "err", err)
		return
	}
	var repoIDs []string
	for _, in := range builders {
		if !slices.Contains(repoIDs, in.RepoID) {
			repoIDs = append(repoIDs, in.RepoID)
		}
	}
	for _, id := range repoIDs {
		rec, found := s.repoByID(ctx, id)
		if !found || !rec.GitHubLink.Configured() || !s.checkBranchSweeps.due(id, now) {
			continue
		}
		s.sweepRepoCheckBranches(ctx, lister, rec, now)
	}
}

// sweepRepoCheckBranches is sweepCheckBranches for one repo.
func (s *Server) sweepRepoCheckBranches(ctx context.Context, lister githubapp.CIBranchLister, rec *registry.Repo, now time.Time) {
	branches, err := lister.ListCIBranches(ctx, rec.GitHubLink)
	if err != nil {
		log.WarnContext(ctx, "ci: list GitHub's gitstack/ci branches", "repo", rec.QualifiedName(), "err", err)
		return
	}
	var drop []githubapp.RefUpdate
	for _, b := range branches {
		gone, err := s.checkBranchGone(ctx, rec, b.Name, now)
		if err != nil {
			log.WarnContext(ctx, "ci: read a gitstack/ci branch's request", "repo", rec.QualifiedName(), "branch", b.Name, "err", err)
			continue
		}
		if gone {
			drop = append(drop, githubapp.RefUpdate{New: githubapp.ZeroSHA, Ref: githubapp.CheckRequestRef(b.Name)})
		}
	}
	if len(drop) == 0 {
		return
	}
	s.mirror.EnqueueRepo(ctx, *rec, drop)
	log.InfoContext(ctx, "ci: swept gitstack/ci branches from GitHub", "repo", rec.QualifiedName(), "branches", len(drop))
}

// checkBranchGone reports whether GitHub's gitstack/ci/<name> branch of
// rec can go: its request finished (every check it lists reported), was
// cancelled, failed to send for good or is past its deadline, or name is
// no request of rec and the branch is older than checkBranchUnknownAge.
func (s *Server) checkBranchGone(ctx context.Context, rec *registry.Repo, name string, now time.Time) (bool, error) {
	made, isID := ulid.Time(name)
	if !isID {
		return true, nil
	}
	r, ok, err := s.ciRequests.GetCheckRequest(ctx, name)
	if err != nil {
		return false, err
	}
	if !ok || r.RepoID != rec.ID {
		return now.Sub(made) >= checkBranchUnknownAge, nil
	}
	if r.Cancelled() || r.State == cirequests.StateFailed || !r.ExpiredAt.IsZero() || !now.Before(r.Deadline) {
		return true, nil
	}
	results := s.checkResults()
	if results == nil {
		return false, nil
	}
	by, err := results.ResultsForRequests(ctx, []string{r.ID})
	if err != nil {
		return false, err
	}
	for _, c := range r.Checks {
		if !slices.ContainsFunc(by[r.ID], func(x checks.Result) bool { return x.CheckName == c.Name && x.Finished() }) {
			return false, nil
		}
	}
	return len(r.Checks) > 0, nil
}
