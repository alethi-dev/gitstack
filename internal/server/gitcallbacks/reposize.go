package gitcallbacks

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// repoSize records a size the git side reported (#303), or drops the row
// of a repo it removed. Storage quota reads these rows (account/storage).
// No store wired means sizes are not kept and quota keeps measuring on
// disk.
func (c *Callbacks) repoSize(ctx context.Context, e gitserver.RepoSize) error {
	if c.d.Sizes == nil {
		return nil
	}
	// The row is keyed by the repo's current name: a report made before a
	// rename and flushed after it records under the new name, never an
	// orphan row under the old one.
	ns, name, ok := c.repoName(ctx, e.Repo)
	if !ok {
		return fmt.Errorf("repo size: malformed repo id %q", e.Repo)
	}
	if e.Deleted {
		return c.d.Sizes.Forget(ctx, ns, name)
	}
	return c.d.Sizes.Record(ctx, ns, name, e.Bytes, e.At)
}
