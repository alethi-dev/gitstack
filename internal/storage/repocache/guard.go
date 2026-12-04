package repocache

import (
	"context"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The delete pause (docs/design/2026-10-17-cloud-storage.md, "Deletion
// safety"). The deleting jobs decide what to delete by asking Postgres,
// so a database restored to an earlier time is dangerous: its rows may be
// wrong about the bucket. An operator pauses every deleting job
// (refstore.PauseDeletes, gsadmin storage pause-deletes) before pointing
// servers at a restored database, and resumes them once the rows are
// checked. Each job checks the pause right before it deletes, and a
// paused job deletes nothing and logs what it would have deleted.

// ErrDeletesPaused is a deleting job held back by the pause.
var ErrDeletesPaused = refstore.ErrDeletesPaused

// pauseStands fails with ErrDeletesPaused, wrapped with who paused, when
// and why, while the pause stands.
func pauseStands(ctx context.Context, refs *refstore.Store) error {
	p, err := refs.DeletesPause(ctx)
	if err != nil {
		return err
	}
	if p.Paused {
		return fmt.Errorf("%w by %s since %s: %s", ErrDeletesPaused, p.By, p.At.UTC().Format(time.RFC3339), p.Reason)
	}
	return nil
}
