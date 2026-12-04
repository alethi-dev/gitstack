package repocache

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Pending-push replay (docs/design/2026-10-17-cloud-storage.md, "A
// push"). A push's ref transaction writes a pending-push row with its
// refs; post-receive's work for it (the review records, the events the
// app turns into the meter, the mirror push and the CI sweep) runs after
// git moved the refs, and the push's write deletes the row once it is
// done (Write.FinishPushes). A server that died, or lost its lease,
// between the two leaves the row: the refs are in the truth and nothing
// recorded them.
//
// The next write of the repo finishes such a push, once its row is
// older than ReplayAfter, before the write's own operation starts
// (BeginWrite). A row is never replayed by the write that made it, and a
// young one is left alone: its writer may have lost its lease and still
// be running post-receive. The replay runs Options.Replay under the
// write, which rejoins it as a hook does, then deletes the row under the
// write's lease. A replay whose row delete fails (the lease lost) runs
// again on a later write, so the work must be safe to run twice, as the
// catch-up's recording is; the events go out only after a delete
// succeeded, with the write ended, as post-receive publishes once the
// lock is released (the app's handlers write the repo back). So the
// records are written at least once and settle once, and the events go
// out at most once: a server that dies between the delete and the
// publish loses them.
//
// A repo no write comes to has its pushes finished by ReplayJob, which is
// also how a restarted server finishes its dead predecessor's.

// DefaultReplayAfter is how old a pending-push row is before another
// write replays it: a writer that lost its lease may still be running the
// push's post-receive, which a few seconds normally see through.
const DefaultReplayAfter = time.Minute

// ReplayEvery is how often ReplayJob looks for pushes to finish.
const ReplayEvery = time.Minute

// ReplayRepoTimeout bounds how long ReplayPending waits for one repo's
// lease (WriteOptions.LeaseWait): a repo whose lease is held is left for
// the next pass, and the pass goes on to the others. It bounds only the
// wait: the cache's sync and the replays, however long a cold cache
// takes, run under the pass's own context.
const ReplayRepoTimeout = 10 * time.Second

// PendingPush is a push to finish: its pending-push row.
type PendingPush struct {
	ID string
	// Refs are the ref lines git committed; Old or New "" is absent.
	Refs []refstore.Update
	// Env is the PushEnv variables receive-pack had (who pushed, the
	// push's id, the repo).
	Env     map[string]string
	Created time.Time
}

// ReplayFunc does a pending push's post-receive work under the write
// whose cache is dir and whose lease token is token. It runs as a hook
// would: whatever it writes rejoins that write by the token
// (repolock.ForHook), and it never takes the lock itself. It returns what
// to publish once the write has ended, and an error only when it could
// not run at all, which leaves the row for a later write. Work that ran
// and failed is post-receive's to log, as it tells a pushing client: the
// row goes then too, since a second run would fail the same way.
type ReplayFunc func(ctx context.Context, dir, token string, p PendingPush) (publish func(context.Context), err error)

func (m *Manager) replayAfter() time.Duration {
	if m.opts.ReplayAfter != 0 {
		return m.opts.ReplayAfter
	}
	return DefaultReplayAfter
}

// replayThenBegin finishes the pushes due on w's repo under w. When none
// has anything to publish, w goes on to its operation. Otherwise w ends,
// the replayed pushes publish, and the operation takes a write afresh.
func (m *Manager) replayThenBegin(ctx context.Context, w *Write, opts WriteOptions) (*Write, error) {
	rctx, end := tracing.Start(w.origin.Into(ctx), "storage.replay")
	publish := m.replay(rctx, w)
	end()
	if len(publish) == 0 {
		return w, nil
	}
	if err := w.End(ctx); err != nil {
		m.opts.Logger.Warn("repocache: end the write that replayed pending pushes", "repo", w.c.repoID, "err", err)
	}
	pctx := context.WithoutCancel(ctx)
	for _, p := range publish {
		p(pctx)
	}
	next, _, err := m.beginWrite(ctx, w.c.repoID, opts)
	return next, err
}

// replay runs the replay of each pending push of w's repo that is due,
// oldest first, and deletes its row. It stops at the first that fails,
// so a repo's pushes finish in order. It returns the publish functions
// of the pushes it finished.
func (m *Manager) replay(ctx context.Context, w *Write) []func(context.Context) {
	repo := w.c.repoID
	// The list, the replays and the deletes run to the end: the caller
	// hanging up (or ReplayPending's wait for the lease running out) must
	// not cut a replay short, nor leave a finished push's row behind.
	uctx := context.WithoutCancel(ctx)
	rows, err := m.opts.Refs.PendingPushes(uctx, repo, m.replayAfter())
	if err != nil {
		m.opts.Logger.Warn("repocache: list pending pushes; a later write replays them", "repo", repo, "err", err)
		return nil
	}
	own := map[string]bool{}
	for _, id := range w.PendingPushes() {
		own[id] = true
	}
	var out []func(context.Context)
	for _, row := range rows {
		if own[row.ID] {
			continue
		}
		publish, err := m.opts.Replay(uctx, w.Dir(), w.Token(), PendingPush{ID: row.ID, Refs: row.Refs, Env: row.Env, Created: row.Created})
		if err != nil {
			m.opts.Logger.Warn("repocache: replay a pending push; a later write retries", "repo", repo, "push", row.ID, "err", err)
			break
		}
		if err := m.opts.Refs.DeletePendingPushes(uctx, w.lease, []string{row.ID}); err != nil {
			// The row stays, and the push is replayed again later: its
			// events go out then, not twice.
			m.opts.Logger.Warn("repocache: delete a replayed pending push; a later write replays it again", "repo", repo, "push", row.ID, "err", err)
			break
		}
		m.opts.Logger.Info("repocache: finished a push whose post-receive never ran", "repo", repo, "push", row.ID,
			"age", time.Since(row.Created).Round(time.Second))
		if publish != nil {
			out = append(out, publish)
		}
	}
	return out
}

// ReplayPending finishes the due pending pushes of every repo that has
// some (refstore.PendingPushRepos): it takes each one's write, which
// replays them (BeginWrite), and ends it. One repo's failure, a lease
// held past ReplayRepoTimeout included, is logged and does not stop the
// pass; the next pass retries it. It returns how many repos it wrote.
func (m *Manager) ReplayPending(ctx context.Context) int {
	if m.opts.Replay == nil {
		return 0
	}
	list := m.opts.Refs.PendingPushRepos
	if m.pendingRepos != nil {
		list = m.pendingRepos
	}
	repos, err := list(ctx, m.replayAfter())
	if err != nil {
		m.opts.Logger.Warn("repocache: list repos with pending pushes", "err", err)
		return 0
	}
	wait := ReplayRepoTimeout
	if m.replayRepoTimeout > 0 {
		wait = m.replayRepoTimeout
	}
	n := 0
	for _, repo := range repos {
		if ctx.Err() != nil {
			break
		}
		w, err := m.BeginWrite(ctx, repo, WriteOptions{LeaseWait: wait})
		if err != nil {
			m.opts.Logger.Warn("repocache: replay a repo's pending pushes", "repo", repo, "err", err)
			continue
		}
		if err := w.End(ctx); err != nil {
			m.opts.Logger.Warn("repocache: end a replay's write", "repo", repo, "err", err)
		}
		n++
	}
	return n
}

// ReplayJob is ReplayPending every ReplayEvery and once at start, for the
// server's runner. storagecore.Install starts it with the other storage
// jobs.
func (m *Manager) ReplayJob() jobs.Job {
	return jobs.Job{Name: "storage-replay-pushes", Scope: jobs.Cluster, Interval: ReplayEvery, Immediate: true,
		Run: func(ctx context.Context) { m.ReplayPending(ctx) }}
}
