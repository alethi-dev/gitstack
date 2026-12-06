package server

import (
	"context"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// The repo settings page's Landing policy section is read only: what a
// review needs comes from .gitstack/policy.star, changed in a review like
// any file (repoSettingsPolicy).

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
