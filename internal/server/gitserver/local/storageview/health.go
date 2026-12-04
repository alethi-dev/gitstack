package storageview

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// defaultHealthTimeout is Config.HealthTimeout's default.
const defaultHealthTimeout = 10 * time.Second

// healthTimeout bounds one server_health reading of the storage: a
// reading that runs out of time counts the storage down. A failed read of
// the link gets half of it again to tell the bucket from Postgres.
func (vw *View) healthTimeout() time.Duration {
	if vw.cfg.HealthTimeout > 0 {
		return vw.cfg.HealthTimeout
	}
	return defaultHealthTimeout
}

// healthReading is one StorageHealth reading's verdict, kept for the
// down alarm's window.
type healthReading struct {
	at   time.Time
	down bool
}

// StorageHealth implements gitserver.Storage. It runs every minute on
// every server (the server_health emitter), so it reads only what an
// alert needs: a ping, one query of small tables
// (refstore.HealthCounts), the delete pause, the binding check every
// deleting job runs (the bucket's marker and its row, this database's
// identity, and the bucket's marker), then the replays and the leases.
// It never walks the repos; `gsadmin storage doctor` does that. What it
// cannot read is -1 and marks the storage down. The emitter calls it
// once a minute, which the down alarm's window counts on.
func (vw *View) StorageHealth(ctx context.Context) health.Storage {
	now := time.Now()
	h := health.Storage{
		PostgresDown: -1, BucketDown: -1, NotLinked: -1, DeletesPaused: -1, DeletesPausedSeconds: -1,
		MismatchedRepos: -1, CheckOldestSeconds: -1,
		ReplaysWaiting: -1, ReplayRepos: -1, ReplayOldestSeconds: -1, LeasesHeld: -1,
	}
	rctx, cancel := context.WithTimeout(ctx, vw.healthTimeout())
	down := vw.readStorageHealth(rctx, now, &h)
	if !down {
		if err := vw.readCoreHealth(rctx, &h); err != nil {
			h.PostgresDown, down = 1, true
		}
	}
	cancel()
	streak, readings := vw.noteReading(down, now)
	h.DownSeconds, h.DownReadings = int64(streak/time.Second), readings
	if down {
		h.Down = 1
	}
	return h
}

// readCoreHealth fills the core's own readings: the pushes waiting for
// their replay, and the live leases.
func (vw *View) readCoreHealth(ctx context.Context, h *health.Storage) error {
	rh, err := vw.refs.ReplayHealth(ctx, vw.replayAfter)
	if err != nil {
		return err
	}
	leases, err := vw.refs.HeldLeases(ctx)
	if err != nil {
		return err
	}
	held := 0
	for _, l := range leases {
		if l.LeaseLive {
			held++
		}
	}
	h.ReplaysWaiting, h.ReplayRepos, h.ReplayOldestSeconds = rh.Waiting, rh.Repos, int64(rh.Oldest/time.Second)
	h.LeasesHeld = held
	return nil
}

// readStorageHealth fills the readings that need Postgres and the bucket
// and reports whether either could not be used.
func (vw *View) readStorageHealth(ctx context.Context, now time.Time, h *health.Storage) (down bool) {
	if err := vw.refs.Ping(ctx); err != nil {
		h.PostgresDown = 1
		return true
	}
	c, err := vw.refs.HealthCounts(ctx)
	if err != nil {
		h.PostgresDown = 1
		return true
	}
	pause, err := vw.refs.DeletesPause(ctx)
	if err != nil {
		h.PostgresDown = 1
		return true
	}
	h.PostgresDown = 0
	h.MismatchedRepos = c.Mismatched
	h.CheckOldestSeconds = int64(c.CheckOldest / time.Second)
	h.DeletesPaused, h.DeletesPausedSeconds = 0, 0
	if pause.Paused {
		h.DeletesPaused, h.DeletesPausedSeconds = 1, int64(now.Sub(pause.At)/time.Second)
	}
	// The link, as every deleting job checks it. Its other errors are a
	// read that failed (or ran out of time): the bucket's marker, or
	// Postgres's binding row or identity. A second read of the marker, on
	// a fresh deadline since the first may have used this one up, tells
	// which.
	switch err := repocache.VerifyBinding(ctx, vw.refs, vw.objs); {
	case err == nil:
		h.BucketDown, h.NotLinked = 0, 0
	case errors.Is(err, repocache.ErrUnbound), errors.Is(err, repocache.ErrBindingMismatch):
		h.BucketDown, h.NotLinked = 0, 1
	default:
		if vw.bucketAnswers(context.WithoutCancel(ctx)) {
			h.BucketDown, h.PostgresDown = 0, 1
		} else {
			h.BucketDown = 1
		}
		return true
	}
	return false
}

// bucketAnswers reports whether the bucket's marker reads in full (or is
// absent) within half the health timeout.
func (vw *View) bucketAnswers(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, vw.healthTimeout()/2)
	defer cancel()
	rc, err := vw.objs.Get(ctx, repocache.BindingKey)
	if errors.Is(err, objstore.ErrNotFound) {
		return true
	}
	if err != nil {
		return false
	}
	defer rc.Close()
	_, err = io.Copy(io.Discard, io.LimitReader(rc, 4096))
	return err == nil
}

// noteReading records whether this reading found the storage down. It
// returns how long the storage has been down without a break (zero when
// up) and how many readings in the last StorageDownWindow found it down,
// this one included, so storage that comes and goes still adds up to the
// alarm.
func (vw *View) noteReading(down bool, now time.Time) (streak time.Duration, downReadings int) {
	vw.healthMu.Lock()
	defer vw.healthMu.Unlock()
	keep := vw.readings[:0]
	for _, r := range vw.readings {
		if now.Sub(r.at) < health.StorageDownWindow {
			keep = append(keep, r)
		}
	}
	vw.readings = append(keep, healthReading{at: now, down: down})
	for _, r := range vw.readings {
		if r.down {
			downReadings++
		}
	}
	if !down {
		vw.downSince = time.Time{}
		return 0, downReadings
	}
	if vw.downSince.IsZero() {
		vw.downSince = now
	}
	return now.Sub(vw.downSince), downReadings
}
