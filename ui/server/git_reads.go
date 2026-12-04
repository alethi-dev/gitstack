package server

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The git side's read operations this server reads repos through. Each
// falls back to the in-process implementation over RepoRoot when the
// option is unset, as a Server built by hand in tests leaves it.

func (s *Server) gitReads() gitserver.Reads {
	if s.opts.Git != nil {
		return s.opts.Git
	}
	return local.New(s.opts.RepoRoot)
}

func (s *Server) history() gitserver.History {
	if s.opts.History != nil {
		return s.opts.History
	}
	return local.New(s.opts.RepoRoot)
}

func (s *Server) diffs() gitserver.Diffs {
	if s.opts.Diffs != nil {
		return s.opts.Diffs
	}
	return local.New(s.opts.RepoRoot)
}

func (s *Server) search() gitserver.Search {
	if s.opts.Search != nil {
		return s.opts.Search
	}
	return local.New(s.opts.RepoRoot)
}

// resolveCommitID resolves rev (in the reads' grammar, gitserver.ParseRev)
// to its full commit id. A branch must name a commit that exists.
// ErrUnknownRev when rev names none, or is outside the grammar.
func resolveCommitID(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, rev string) (string, error) {
	commits, err := git.Commits(ctx, repo, []string{rev})
	if err != nil {
		return "", err
	}
	if len(commits) == 0 || commits[0].SHA == "" {
		return "", ErrUnknownRev
	}
	return commits[0].SHA, nil
}

// repoID names the repo registered as ns/name to the git side, by its
// stable id; an unregistered name reads as gitserver.ErrRepoNotFound.
// Prefer rec.RepoID() where the handler already holds the record.
func (s *Server) repoID(ctx context.Context, ns, name string) gitserver.RepoID {
	return registry.LookupRepoID(ctx, s.opts.Repos, ns, name)
}
