package httpapi

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// syncTagFromGitHub follows a tag push webhook. A tag created on GitHub is
// fetched into GitStack, objects included, when GitStack lacks it; one
// GitStack already has at the same object is nothing to do (the echo of
// GitStack's own tag push lands here); one GitStack has at another object
// stays as GitStack has it, since tags never move. A tag deleted on GitHub
// is not deleted in GitStack: a stray click there must not lose a release
// marker. Best effort: `gs repo pull-github --tags` backstops a delivery
// this missed.
func (s *Server) syncTagFromGitHub(ctx context.Context, ns, name, tag, after string) {
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok || !rec.GitHubLink.Configured() || s.ghAppProvider == nil {
		return
	}
	if after == githubapp.ZeroSHA {
		log.InfoContext(ctx, "tag sync (push): tag deleted on GitHub; GitStack keeps its copy", "repo", rec.QualifiedName(), "tag", tag)
		// A conflict recorded for the tag is over: GitHub no longer has
		// another version of it.
		s.mirror.RecordTags(ctx, *rec, []gitserver.TagAction{{Tag: tag, Action: gitserver.TagLocalOnly}}, s.mirror.MarkOutcomes(ctx, *rec))
		return
	}
	if err := s.admitInboundFetch(ctx, ns, name, "tag sync (push)"); err != nil {
		return
	}
	if _, err := s.pullTags(ctx, rec, []string{tag}, map[string]string{tag: after}, false); err != nil {
		log.WarnContext(ctx, "tag sync (push)", "repo", rec.QualifiedName(), "tag", tag, "err", stepCause(err))
	}
}

// pullTags pulls tags (none: every tag) from rec's GitHub mirror, logs each
// conflict and, unless dryRun, records what it saw for mirror-status
// (githubapp.Mirror.RecordTags). reported is GitHub's object per tag as a
// webhook reported it (see gitserver.PullTagsRequest). The caller has
// admitted the fetch.
func (s *Server) pullTags(ctx context.Context, rec *registry.Repo, tags []string, reported map[string]string, dryRun bool) ([]gitserver.TagAction, error) {
	mark := s.mirror.MarkOutcomes(ctx, *rec)
	acts, err := s.github.PullTags(ctx, gitserver.PullTagsRequest{Repo: rec.RepoID(), Tags: tags, Reported: reported, DryRun: dryRun})
	// Fetched objects invalidate the cached repo size (#197); see
	// handleRepoPull for why this must happen even on error.
	s.storageCounter().Invalidate(rec.Namespace, rec.Name)
	if err != nil {
		return nil, err
	}
	if !dryRun {
		s.mirror.RecordTags(ctx, *rec, acts, mark)
	}
	for _, a := range acts {
		switch a.Action {
		case gitserver.TagConflict:
			log.WarnContext(ctx, "tag sync: GitHub has the tag at another object; GitStack keeps its own",
				"repo", rec.QualifiedName(), "tag", a.Tag, "local", a.Local, "github", a.GitHub)
		case gitserver.TagCreated:
			if !dryRun {
				log.InfoContext(ctx, "tag sync: created tag from GitHub", "repo", rec.QualifiedName(), "tag", a.Tag, "object", a.GitHub)
			}
		}
	}
	return acts, nil
}
