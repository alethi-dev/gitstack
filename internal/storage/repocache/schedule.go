package repocache

import (
	"context"
	"log/slog"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// runIfDue runs run when job's claim wins: more than every has passed
// since job last ran, by the run kept in Postgres (refstore.ClaimSchedule),
// so a server restarted more often than every still runs it on time, and
// two servers do not both run it. When run returns an error (it did not
// finish) the claim goes back, so the next look, on this server or the
// next one, runs it again. It reports whether run ran.
func runIfDue(ctx context.Context, refs *refstore.Store, job refstore.Schedule, every time.Duration,
	logger *slog.Logger, run func(context.Context) error) bool {
	won, prev, err := refs.ClaimSchedule(ctx, job, every)
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("repocache: a scheduled job's last run cannot be read", "job", string(job), "err", err)
		}
		return false
	}
	if !won {
		return false
	}
	if err := run(ctx); err != nil {
		if rerr := refs.ReleaseSchedule(context.WithoutCancel(ctx), job, prev); rerr != nil {
			logger.Warn("repocache: an unfinished job's claim was not released; it runs again after its interval",
				"job", string(job), "why", err, "err", rerr)
		} else {
			logger.Info("repocache: a scheduled job did not finish; its next look runs it again", "job", string(job), "why", err)
		}
	}
	return true
}
