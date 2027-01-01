package repocache

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Locker is the lease-backed repolock backend
// (docs/design/2026-10-17-cloud-storage.md, Leases, and open question 5):
// Acquire is BeginWrite, so a write holds the repo's Postgres lease, with
// its fencing epoch, renewed while it runs, and runs git in the repo's
// cache. Writes on one server queue in process in front of the lease.
//
// It is also where a repo's id becomes the id of the store that holds its
// data (stores.go): every operation but Create, which makes the repo's
// first store, under its own id.
//
// storagecore.Install makes it repolock's backend.
type Locker struct {
	m *Manager
}

// NewLocker returns the lease-backed backend over m's caches.
func NewLocker(m *Manager) *Locker { return &Locker{m: m} }

var (
	_ repolock.HookLocker = (*Locker)(nil)
	_ repolock.Maker      = (*Locker)(nil)
	_ repolock.Keeper     = (*Locker)(nil)
	_ repolock.Versioned  = (*Locker)(nil)
	_ repolock.Recent     = (*Locker)(nil)
	_ repolock.Primer     = (*Locker)(nil)
)

// RecentlyWritten implements repolock.Recent: the live repos with packs,
// by their newest pack (refstore.Store.RecentlyWritten).
func (l *Locker) RecentlyWritten(ctx context.Context) ([]string, error) {
	return l.m.opts.Refs.RecentlyWritten(ctx)
}

// Version implements repolock.Versioned: one read of repo.ID's
// repo_state row. It is settled unless the row has pending-push rows or
// this server holds a write on the repo.
func (l *Locker) Version(ctx context.Context, repo repolock.Repo) (int64, bool, error) {
	st, err := onStore(ctx, l.m, repo.ID, func(store string) (refstore.State, error) {
		return l.liveState(ctx, store)
	})
	if err != nil {
		if st.Deleted {
			return st.Version, false, nil
		}
		return 0, false, err
	}
	return st.Version, !st.PendingPushes && !l.m.writing(st.RepoID), nil
}

// Exists answers from the truth whether repo.ID is kept and live: one
// read of its repo_state row, with no cache synced or filled. A deleted
// repo, or one Postgres has no row for (never stored, or purged), is
// repolock.ErrRepoGone; any other failure (Postgres down) is returned as
// it is. A live repo's state is kept on its cache, when this server has
// one, for the next read's sync to take (syncRead): the admission of a
// clone or fetch and its sync then read the row once.
func (l *Locker) Exists(ctx context.Context, repo repolock.Repo) error {
	if repo.ID == "" {
		return errors.New("repocache: a repo's existence needs its id")
	}
	_, err := onStore(ctx, l.m, repo.ID, func(store string) (refstore.State, error) {
		at := time.Now()
		st, err := l.liveState(ctx, store)
		if err == nil {
			l.m.noteAdmitted(store, st, at)
		}
		return st, err
	})
	if storeGone(err) {
		return fmt.Errorf("%w: %w", repolock.ErrRepoGone, err)
	}
	return err
}

// liveState is a store's state, with a deleted store's as an error beside
// it (refstore.ErrRepoDeleted).
func (l *Locker) liveState(ctx context.Context, store string) (refstore.State, error) {
	st, err := l.m.opts.Refs.State(ctx, store)
	if err == nil && st.Deleted {
		err = fmt.Errorf("%w: %s", refstore.ErrRepoDeleted, store)
	}
	return st, err
}

// Prime implements repolock.Primer: Manager.Prime over the repos' ids.
func (l *Locker) Prime(ctx context.Context, repos []repolock.Repo) error {
	ids := make([]string, 0, len(repos))
	for _, r := range repos {
		if r.ID != "" {
			ids = append(ids, l.m.StoreOf(r.ID))
		}
	}
	return l.m.Prime(ctx, ids)
}

// Acquire takes repo.ID's write lease and syncs its cache
// (Manager.BeginWrite), waiting at most repolock.LeaseWait(ctx) for it
// when ctx carries a bound, and letting it delete refs in bulk when ctx
// declares it (repolock.WithBulkDelete). Repo.Bare, the volume's folder, is not used. A
// deleted repo, or one Postgres has no row for (never stored, or
// purged), is repolock.ErrRepoGone. Any other failure (Postgres down, the
// bucket unreadable during the sync) is returned as it is, and the
// operation fails with nothing written.
func (l *Locker) Acquire(ctx context.Context, repo repolock.Repo) (repolock.Write, error) {
	if repo.ID == "" {
		return nil, errors.New("repocache: a leased write needs the repo's id")
	}
	w, err := onStore(ctx, l.m, repo.ID, func(store string) (*Write, error) {
		opts := WriteOptions{LeaseWait: repolock.LeaseWait(ctx), BulkDelete: repolock.BulkDelete(ctx)}
		if store != repo.ID {
			opts.RepoID = repo.ID
		}
		return l.m.BeginWrite(ctx, store, opts)
	})
	if err != nil {
		if storeGone(err) {
			return nil, fmt.Errorf("%w: %w", repolock.ErrRepoGone, err)
		}
		return nil, err
	}
	return &leasedWrite{w: w}, nil
}

// Bytes is repo.ID's stored size from the truth: the bytes of its live
// packs, what the bucket keeps for it, not its cache's folder, read in
// one query with the repo's state (refstore.LiveBytes). A repo gone is
// repolock.ErrRepoGone, as for Exists.
func (l *Locker) Bytes(ctx context.Context, repo repolock.Repo) (int64, error) {
	if repo.ID == "" {
		return 0, errors.New("repocache: a repo's size needs its id")
	}
	n, err := onStore(ctx, l.m, repo.ID, func(store string) (int64, error) {
		return l.m.opts.Refs.LiveBytes(ctx, store)
	})
	if storeGone(err) {
		return 0, fmt.Errorf("%w: %w", repolock.ErrRepoGone, err)
	}
	return n, err
}

// Dir is repo.ID's cache folder, named without making, syncing or
// filling it. It asks the truth nothing, so just after a switch it may
// name the folder of the store the repo left: a name only, as repolock
// says.
func (l *Locker) Dir(repo repolock.Repo) (string, error) {
	if !repoIDRe.MatchString(repo.ID) {
		return "", fmt.Errorf("repocache: bad repo id %q", repo.ID)
	}
	return filepath.Join(l.m.opts.Root, l.m.StoreOf(repo.ID)+".git"), nil
}

// WorkDir makes a work folder under the cache root (Manager.WorkDir).
func (l *Locker) WorkDir(kind string) (string, error) { return l.m.WorkDir(kind) }

// Remove deletes repo.ID the storage core's way (design: "Repo create,
// import and delete"): it marks the repo deleted in the truth
// (refstore.MarkDeleted), whose rows and packs stay for the purge 45 days
// on, and drops this server's cache of it once nothing uses it. It takes
// no lease and syncs nothing: the mark fences every write (Commit refuses
// a deleted repo, and a lease is refused from then on), so a write in
// flight commits nothing after it. A repo already marked, or purged, is
// already gone: no error. One the truth never stored is
// repolock.ErrNotKept, which repolock.Remove takes as nothing to delete.
// Repo.Bare is not used.
func (l *Locker) Remove(ctx context.Context, repo repolock.Repo) error {
	if repo.ID == "" {
		return errors.New("repocache: deleting a repo needs its id")
	}
	// Asked, not guessed: marking a store the repo has left would succeed,
	// and leave the repo live.
	store, err := l.m.opts.Refs.StoreOf(ctx, repo.ID)
	if err != nil {
		return err
	}
	l.m.moveTo(repo.ID, store)
	err = l.m.opts.Refs.MarkDeleted(ctx, store)
	if errors.Is(err, refstore.ErrRepoNotFound) {
		purged, perr := l.m.opts.Refs.IsPurged(ctx, store)
		switch {
		case perr != nil:
			return perr
		case !purged:
			return fmt.Errorf("%w: %s", repolock.ErrNotKept, repo.ID)
		}
		err = nil
	}
	if err != nil {
		return err
	}
	l.m.Drop(store)
	return nil
}

// Create adds repo.ID to the truth (design: "Repo create, import and
// delete"): its repo_state row, with defaultBranch ("" is main) and no
// refs. Its initial refs then go through the commit step under a write,
// as any other change does. A repo the truth has a row for, deleted or
// not, or one the purge removed, is repolock.ErrRepoExists: an id is
// never reused. Repo.Bare is not used.
func (l *Locker) Create(ctx context.Context, repo repolock.Repo, defaultBranch string) error {
	if repo.ID == "" {
		return errors.New("repocache: creating a repo needs its id")
	}
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	err := l.m.opts.Refs.CreateRepo(ctx, repo.ID, defaultBranch)
	if errors.Is(err, refstore.ErrRepoExists) || errors.Is(err, refstore.ErrRepoPurged) {
		return fmt.Errorf("%w: %w", repolock.ErrRepoExists, err)
	}
	return err
}

// Import adds repo.ID to the truth holding the bare repo at dir (design:
// "Repo create, import and delete"): the repo_state row first, since the
// orphan sweep deletes the files of a repo with no row, then the objects
// dir's refs reach, uploaded as packs of at most DefaultCopyPackBytes,
// and every ref in one transaction (Copy). defaultBranch is its default
// branch; "" takes dir's HEAD. A repo the truth already has is
// repolock.ErrRepoExists. An import that fails after its row was made
// marks the repo deleted, so no half-imported repo is ever live; the
// purge removes it. Repo.Bare is not used.
func (l *Locker) Import(ctx context.Context, repo repolock.Repo, dir, defaultBranch string) error {
	v, err := ReadFolder(ctx, dir)
	if err != nil {
		return fmt.Errorf("repocache: import %s: %w", repo.ID, err)
	}
	if defaultBranch != "" {
		v.Head = defaultBranch
	}
	if err := l.Create(ctx, repo, v.Head); err != nil {
		return err
	}
	if _, err := l.m.Copy(ctx, repo.ID, dir, v, CopyOptions{}); err != nil {
		if derr := l.m.opts.Refs.MarkDeleted(context.WithoutCancel(ctx), repo.ID); derr != nil {
			l.m.opts.Logger.Warn("repocache: mark a failed import deleted", "repo", repo.ID, "err", derr)
		}
		return fmt.Errorf("repocache: import %s: %w", repo.ID, err)
	}
	return nil
}

// ForHook finds the operation a hook speaks for (Manager.WriteForHook):
// the live write whose token the hook carried, running in that write's
// cache. A missing or ended write, or another folder, is
// repolock.ErrNoWrite.
func (l *Locker) ForHook(token, gitDir string) (repolock.Write, error) {
	w, err := l.m.WriteForHook(token, gitDir)
	if err != nil {
		if w != nil {
			w.recordRefusal(err)
		}
		return nil, fmt.Errorf("%w: %w", repolock.ErrNoWrite, err)
	}
	return hookWrite{w: w}, nil
}

// hookWrite is a hook's view of the operation it runs inside: the same
// cache and lease, and an End that releases nothing.
type hookWrite struct {
	w *Write
}

func (hw hookWrite) Dir() string { return hw.w.Dir() }

func (hw hookWrite) Context(ctx context.Context) context.Context { return hw.w.Context(ctx) }

// FinishPushes deletes the pending-push rows the operation's receive-pack
// wrote (Write.FinishPushes): the push's post-receive, which runs inside
// the push's write, calls it once its work is done.
func (hw hookWrite) FinishPushes(ctx context.Context) error { return hw.w.FinishPushes(ctx) }

// MovedRefs is pre-receive's compare-and-swap against the truth's rows
// (Write.MovedRefs), inside the push's write.
func (hw hookWrite) MovedRefs(ctx context.Context, olds map[string]string) (map[string]string, error) {
	return hw.w.MovedRefs(ctx, olds)
}

func (hw hookWrite) End(context.Context) error {
	if lost := hw.w.Err(); lost != nil {
		return fmt.Errorf("%w: %w", repolock.ErrLost, lost)
	}
	return nil
}

// leasedWrite is a Write as repolock hands it out: End reports a lease
// lost before the end, which Write.End itself does not (the commit step
// already refused whatever came after the loss), so the operation that
// held it fails rather than reporting success.
type leasedWrite struct {
	w    *Write
	once sync.Once
}

func (lw *leasedWrite) Dir() string { return lw.w.Dir() }

func (lw *leasedWrite) Context(ctx context.Context) context.Context { return lw.w.Context(ctx) }

// End releases the lease. Its error is repolock.ErrLost when the lease
// was lost before the end. A release Postgres does not answer is logged,
// not returned: the operation's writes were fenced by a live lease, and
// the lease expires on its own.
func (lw *leasedWrite) End(ctx context.Context) (err error) {
	lw.once.Do(func() {
		lost := lw.w.Err()
		atRelease, rerr := lw.w.end(ctx)
		if rerr != nil {
			lw.w.m.opts.Logger.Warn("repocache: release the write lease", "repo", lw.w.c.repoID, "err", rerr)
		}
		if lost == nil {
			lost = atRelease
		}
		if lost != nil {
			err = fmt.Errorf("%w: %w", repolock.ErrLost, lost)
		}
	})
	return err
}
