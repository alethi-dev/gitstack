package gitcallbacks

import (
	"context"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

var _ gitserver.RenameCallbacks = (*Callbacks)(nil)

// CommitRename implements gitserver.RenameCallbacks: the registry row takes
// the new name, and the old name redirects to the repo (registry.Rename),
// in one transaction. The git side calls it with the repo's write lease
// held.
func (c *Callbacks) CommitRename(ctx context.Context, repo gitserver.RepoID, newName string) error {
	if c.d.Repos == nil {
		return errors.New("gitcallbacks: rename: no registry wired")
	}
	return c.d.Repos.Rename(ctx, repo.ID, newName, time.Now().UTC().Format(time.RFC3339))
}

var _ gitserver.ArchiveCallbacks = (*Callbacks)(nil)

// CommitArchive implements gitserver.ArchiveCallbacks: the registry row
// records that the repo is archived (now, by actorULID), or that it is
// not. The git side calls it with the repo's write lease held.
func (c *Callbacks) CommitArchive(ctx context.Context, repo gitserver.RepoID, archived bool, actorULID string) error {
	if c.d.Repos == nil {
		return errors.New("gitcallbacks: archive: no registry wired")
	}
	ns, name, ok := c.repoName(ctx, repo)
	if !ok {
		return gitserver.ErrRepoNotFound
	}
	when := ""
	if archived {
		when = time.Now().UTC().Format(time.RFC3339)
	}
	return c.d.Repos.SetArchived(ctx, ns, name, when, actorULID)
}
