package httpapi

import (
	"context"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
)

// laneAuthorEmails are the author emails of the commits a land of agg
// would carry, from its base branch to its tip, lowercased ("" for a
// commit with none), as the land plan reads them for the gate.
func (s *Server) laneAuthorEmails(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate) ([]string, error) {
	if len(agg.Patchsets) == 0 {
		return nil, nil
	}
	return s.commitAuthorEmails(ctx, rec, agg.BaseBranch, agg.Patchsets[len(agg.Patchsets)-1].TipSHA)
}

// commitAuthorEmails are the author emails of the commits from base (""
// for rec's base branch) to tip, lowercased ("" for a commit with none).
func (s *Server) commitAuthorEmails(ctx context.Context, rec *registry.Repo, base, tip string) ([]string, error) {
	if base == "" {
		base = rec.BaseBranch()
	}
	n, err := s.git.CountCommits(ctx, repoID(rec), []gitserver.CommitRange{{Include: tip, Exclude: "refs/heads/" + base}})
	if err != nil || len(n) == 0 || n[0] <= 0 {
		return nil, err
	}
	commits, err := s.git.Log(ctx, gitserver.LogRequest{Repo: repoID(rec), From: tip, Limit: n[0]})
	if err != nil {
		return nil, err
	}
	emails := make([]string, 0, len(commits))
	for _, c := range commits {
		emails = append(emails, strings.ToLower(strings.TrimSpace(c.AuthorEmail)))
	}
	return emails, nil
}
