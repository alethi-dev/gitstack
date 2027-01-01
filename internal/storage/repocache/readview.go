package repocache

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

var (
	_ repolock.Reader   = (*Locker)(nil)
	_ repolock.Switcher = (*Locker)(nil)
)

// OpenRead implements repolock.Reader: the read paths' view of a repo
// under the storage core (docs/design/2026-10-17-cloud-storage.md, Reads,
// as built). It is Manager.Open, so the cache is synced to the truth
// first (one indexed read when it is current) and is not evicted until
// the view is closed. Repo.Bare, the volume's folder, is not used. A
// deleted repo, or one the truth has no row for (purged, or never
// stored), is repolock.ErrRepoGone, as for a write.
func (l *Locker) OpenRead(ctx context.Context, repo repolock.Repo) (repolock.View, error) {
	if repo.ID == "" {
		return nil, errors.New("repocache: a read needs the repo's id")
	}
	open := func(store string) (*Handle, error) { return l.m.Open(ctx, store) }
	h, err := onStore(ctx, l.m, repo.ID, open)
	if err != nil && refLocked(err) {
		// A write that lost its lease here may still run a git that holds
		// a ref's lock; the sync tries once more after it had a moment to
		// finish. A second refusal is the read's error, which the caller
		// may retry.
		select {
		case <-ctx.Done():
		case <-time.After(refLockedPause):
			h, err = onStore(ctx, l.m, repo.ID, open)
		}
	}
	if err != nil {
		if storeGone(err) {
			return nil, fmt.Errorf("%w: %w", repolock.ErrRepoGone, err)
		}
		return nil, err
	}
	return &readView{m: l.m, h: h}, nil
}

// OpenStaged implements repolock.Switcher.
func (l *Locker) OpenStaged(ctx context.Context, store string) (repolock.View, error) {
	h, err := l.m.OpenStaged(ctx, store)
	if storeGone(err) {
		return nil, fmt.Errorf("%w: %w", repolock.ErrRepoGone, err)
	}
	if err != nil {
		return nil, err
	}
	return stagedView{h}, nil
}

// stagedView is a read of a store set aside. Nothing writes one, so there
// is nothing to recover from.
type stagedView struct{ *Handle }

func (stagedView) Recover(context.Context, error) bool { return false }

// refLockedPause is how long a read waits before it syncs again after
// its sync found a ref locked.
const refLockedPause = 200 * time.Millisecond

// refLockedRe matches git refusing a ref change because another git holds
// the ref's lock file.
var refLockedRe = regexp.MustCompile(`cannot lock ref|\.lock': File exists`)

// refLocked reports whether a sync failed on a ref another git had
// locked.
func refLocked(err error) bool { return refLockedRe.MatchString(err.Error()) }

// readView is one read's Handle, with a retry (Recover) for a read that
// found the cache lacking an object.
type readView struct {
	m *Manager
	h *Handle

	mu        sync.Mutex
	recovered bool
}

func (v *readView) Dir() string { return v.h.Dir() }

func (v *readView) Close() { v.h.Close() }

// Recover brings the cache back whole after a read in it failed, when
// the failure may have been a missing object: the read said so
// (ErrMissingObject, which only the upload-pack exchange reports today,
// from git's stderr), or the cache has lost a pack it synced. A read's
// errors are mostly the repo's answers (an unknown revision, a missing
// path), which a full sync would not change, and a client can ask for
// those at will, so any other failure is left as it is rather than
// paying for a full sync. Checking for lost packs costs a stat per pack
// the cache recorded, and only a failed read pays it.
//
// It marks the cache stale and syncs it, which rereads every ref and
// downloads every live pack the cache lacks: objects are never deleted
// from the truth, so that brings back whatever the cache lost. Once per
// view: a read retries at most once. While one of this server's writes
// holds the cache the sync is skipped (the writer keeps the cache), so
// the retry runs on the same folder; the stale mark makes the first sync
// after the write a full one.
func (v *readView) Recover(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.recovered {
		return false
	}
	c := v.h.c
	lost := c.recordedPacksLost()
	if !errors.Is(err, ErrMissingObject) && len(lost) == 0 {
		return false
	}
	v.recovered = true
	v.m.opts.Logger.Warn("repocache: a read found the cache lacking an object; syncing it in full", "repo", c.repoID, "lost", lost, "err", err)
	if serr := v.m.MarkStale(c.repoID); serr != nil {
		v.m.opts.Logger.Error("repocache: mark a cache stale for a read", "repo", c.repoID, "err", serr)
		return false
	}
	if _, serr := v.m.sync(ctx, c, nil); serr != nil {
		v.m.opts.Logger.Error("repocache: sync a cache in full for a read", "repo", c.repoID, "err", serr)
		return false
	}
	return true
}

// recordedPacksLost lists the packs the cache's state file records whose
// files are gone.
func (c *cache) recordedPacksLost() []string {
	st, err := c.readState()
	if err != nil || st == nil {
		return nil
	}
	return c.lostPacks(st.Packs)
}
