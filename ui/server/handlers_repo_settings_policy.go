package server

import (
	"context"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/proposal"
)

// The repo settings page's Landing policy section shows the script: what a
// review needs comes from .gitstack/policy.star, changed in a review like
// any file (repoSettingsPolicy). Without one, it offers the starting
// policies (repo_settings_policy_starters.go).

// enqueueProposalMirror tells the GitHub mirror about a proposal's branch
// move. The proposal moved refs/heads/<res.Branch> with no client push and
// no hook, so nothing else will (issue #243). A creation ("" old tip)
// carries the zero-SHA pre-image, matching what a hook-observed branch
// creation would.
func (s *Server) enqueueProposalMirror(ctx context.Context, rec *registry.Repo, res proposal.Result) {
	if s.opts.Mirror == nil {
		return
	}
	old := res.OldBranchTip
	if old == "" {
		old = githubapp.ZeroSHA
	}
	s.opts.Mirror.EnqueueRepo(ctx, *rec, []githubapp.RefUpdate{{Old: old, New: res.NewBranchTip, Ref: "refs/heads/" + res.Branch}})
}

func repoSettingsPath(ns, name string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/settings"
}

// policyFileAt is the landing policy at rev (reviewpolicy.LoadFileAt)
// through the git side's config read, policy.star included.
func (s *Server) policyFileAt(ctx context.Context, rec *registry.Repo, rev string) (reviewpolicy.File, error) {
	files, err := s.opts.Settings.ReadConfig(ctx, rec.RepoID(), rev, reviewpolicy.ConfigPaths)
	if err != nil {
		return reviewpolicy.File{}, err
	}
	return reviewpolicy.FileFromConfig(files, rec), nil
}
