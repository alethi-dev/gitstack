package repocache

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The purge (docs/design/2026-10-17-cloud-storage.md, "Repo create, import
// and delete"): a deleted repo keeps its rows and files for MinDeleteAge,
// so clearing deleted_at undoes the delete; then the purge removes the
// rows, recording the repo in repo_purged, and then every file under the
// repo's own bucket prefix, and marks the purge finished.
//
// The rows go first so that nothing can bring the repo back once its
// files start going: Restore and Purge take the same row lock, and a
// deleted row ends every write lease. By then the rows that named the
// files are gone, so the files come from listing repos/<repo_id>/, the one
// bucket listing any delete follows (deletes.go). It is safe on two
// counts: the repo_purged row is positive evidence that this database
// purged the repo, and repo ids are never reused, so everything under the
// prefix is that repo's, including files a restored database never
// recorded. A purge that dies after its rows leaves the repo_purged row
// unfinished, and the next purge pass finishes it.

// Crash points of a purge, for the fault-injection tests.
const (
	// CrashPurgeRows fires once the rows are gone, before any file.
	CrashPurgeRows CrashPoint = "purge-rows"
	// CrashPurgeFile fires after each file's delete.
	CrashPurgeFile CrashPoint = "purge-file"
)

// PurgeOptions configures one purge.
type PurgeOptions struct {
	// Age is how long ago the repo must have been deleted; zero is
	// MinDeleteAge.
	Age time.Duration
	// DryRun lists the files a due purge would delete (WouldDelete) and
	// deletes nothing, rows included. A purge run while deletes are
	// paused is one.
	DryRun bool

	// usedSlack is how much newer than deleted_at a file may be before the
	// purge calls the repo used after its delete; zero is
	// defaultUsedSlack. Tests move it.
	usedSlack time.Duration

	crash func(CrashPoint) error
}

// PurgeResult says what a purge did.
type PurgeResult struct {
	// Files lists the bucket keys deleted.
	Files []string
	// Paused is true when the delete pause held the purge back; it then
	// deleted nothing, and WouldDelete lists the keys it would have
	// deleted (also filled by a DryRun).
	Paused      bool
	WouldDelete []string
}

// Purge removes a repo deleted more than Age ago, once it has checked the
// bucket is this database's (VerifyBinding): its rows in one transaction
// (refstore.Purge, which refuses while a write lease is live and ends any
// lease with the row), then every file under its bucket prefix, then this
// server's cache of it. Other servers' caches of it serve nothing from
// then on: their syncs find no row and refuse, and drop the cache (Open).
// For a repo already purged whose files are not all deleted (a purge that
// died, or was paused, after its rows went) it finishes the file phase.
func (m *Manager) Purge(ctx context.Context, repoID string, opts PurgeOptions) (PurgeResult, error) {
	if !repoIDRe.MatchString(repoID) {
		return PurgeResult{}, fmt.Errorf("repocache: bad repo id %q", repoID)
	}
	opts.Age = deleteAge(opts.Age)
	crash := opts.crash
	if crash == nil {
		crash = func(CrashPoint) error { return nil }
	}
	// Nothing is deleted from a bucket that is not this database's.
	if err := VerifyBinding(ctx, m.opts.Refs, m.opts.Objects); err != nil {
		m.opts.Logger.Error("repocache: purge refused: the bucket is not this database's", "repo", repoID, "err", err)
		return PurgeResult{}, err
	}
	var res PurgeResult
	dry := opts.DryRun
	if !dry {
		switch err := pauseStands(ctx, m.opts.Refs); {
		case errors.Is(err, ErrDeletesPaused):
			dry, res.Paused = true, true
		case err != nil:
			return res, err
		}
	}
	unfinished, err := m.opts.Refs.PurgeUnfinished(ctx, repoID)
	if err != nil {
		return res, err
	}
	if unfinished {
		return m.finishPurge(ctx, repoID, dry, res, crash)
	}
	if dry {
		return m.purgeDryRun(ctx, repoID, opts.Age, res)
	}
	if err := m.usedAfterDelete(ctx, repoID, opts); err != nil {
		return res, err
	}
	// Purge refuses while the pause stands, in its own transaction, so a
	// pause set after the check above still stops the rows going.
	if err := m.opts.Refs.Purge(ctx, repoID, opts.Age); errors.Is(err, refstore.ErrDeletesPaused) {
		res.Paused = true
		return m.purgeDryRun(ctx, repoID, opts.Age, res)
	} else if err != nil {
		return PurgeResult{}, err
	}
	if err := crash(CrashPurgeRows); err != nil {
		return PurgeResult{}, err
	}
	// The rows are gone and repo_purged lists the repo; if deletes were
	// paused since, its files wait for the next purge pass after the
	// resume.
	if err := pauseStands(ctx, m.opts.Refs); err != nil {
		res.Paused = true
		m.opts.Logger.Warn("repocache: deletes were paused during the purge; its files wait for the next purge pass", "repo", repoID, "why", err)
		return res, nil
	}
	return m.finishPurge(ctx, repoID, false, res, crash)
}

// ErrUsedAfterDelete is a purge refused because the repo's bucket prefix
// holds a file newer than its delete (refstore.AnomalyUsedAfterDelete).
var ErrUsedAfterDelete = errors.New("repocache: the repo was used after the delete this database remembers")

// ErrServed is a purge refused because a rewrite moved a repo to the store
// and the database has no record of it: it was restored to before the
// rewrite, and the store holds the repo's only current history.
var ErrServed = errors.New("repocache: a repo is on this store, and the database does not know of it")

// inUse reports whether a store's markers, by kind and rewrite, say that a
// repo is on it: a rewrite moved one there, or an undo moved it back, and
// nothing moved it on since.
func inUse(marks map[string]map[string]bool) bool {
	for id := range marks[replacedMarker] {
		if !marks[restoredMarker][id] {
			return false
		}
	}
	return len(marks[restoredMarker]) > 0 || len(marks[servedMarker]) > len(marks[leftMarker])
}

// defaultUsedSlack is PurgeOptions.usedSlack's default: room for the
// bucket's clock and Postgres's to differ.
const defaultUsedSlack = 10 * time.Minute

// usedAfterDelete is the purge's last check on a repo that is due: its own
// prefix, listed (cheap, and scoped to a repo this database knows) for a
// file newer than deleted_at. Such a file means the repo was written after
// the delete this database remembers: a Postgres restore can bring back a
// delete that was later undone. Then it records an anomaly the doctor and
// explain show, logs at error level, and refuses, until an operator
// resolves the anomaly (the delete stands) or restores the repo.
func (m *Manager) usedAfterDelete(ctx context.Context, repoID string, opts PurgeOptions) error {
	row, err := m.opts.Refs.RepoRow(ctx, repoID)
	if err != nil {
		return err
	}
	due, err := m.opts.Refs.PurgeDue(ctx, opts.Age)
	if err != nil {
		return err
	}
	if !slices.Contains(due, repoID) {
		return fmt.Errorf("%w: %s", refstore.ErrNotDue, repoID)
	}
	open, resolved, err := m.opts.Refs.AnomalyState(ctx, repoID, refstore.AnomalyUsedAfterDelete)
	switch {
	case err != nil:
		return err
	case resolved:
		return nil
	case open:
		return fmt.Errorf("%w: %s: an open %s anomaly stands", ErrUsedAfterDelete, repoID, refstore.AnomalyUsedAfterDelete)
	}
	slack := opts.usedSlack
	if slack == 0 {
		slack = defaultUsedSlack
	}
	var newest objstore.Object
	marks := map[string]map[string]bool{}
	if err := m.opts.Objects.List(ctx, "repos/"+repoID+"/", func(o objstore.Object) error {
		// A marker is written after the store was marked deleted.
		_, kind, id, marker := parseMarker(o.Key)
		switch {
		case marker && marks[kind] == nil:
			marks[kind] = map[string]bool{id: true}
		case marker:
			marks[kind][id] = true
		case o.Modified.After(newest.Modified):
			newest = o
		}
		return nil
	}); err != nil {
		return fmt.Errorf("repocache: purge %s: %w", repoID, err)
	}
	if inUse(marks) {
		moved, err := m.opts.Refs.MovedStores(ctx)
		if err != nil {
			return err
		}
		// The database knows of it when it has the repo here: pointed at
		// it, or never moved off its own id.
		_, elsewhere := moved[repoID]
		known := slices.Contains(slices.Collect(maps.Values(moved)), repoID) || len(marks[servedMarker]) == 0 && !elsewhere
		if !known {
			m.opts.Logger.Error("repocache: purge refused: a repo is on this store, and the database does not know of it (gsadmin storage doctor)", "store", repoID)
			return fmt.Errorf("%w: store %s", ErrServed, repoID)
		}
	}
	if newest.Key == "" || !newest.Modified.After(row.DeletedAt.Add(slack)) {
		return nil
	}
	detail := fmt.Sprintf("the purge found %s, written %s, after the delete at %s; the repo was used after it (a restored undelete?). Restore the repo, or resolve this anomaly to let the purge go ahead.",
		newest.Key, newest.Modified.UTC().Format(time.RFC3339), row.DeletedAt.UTC().Format(time.RFC3339))
	if err := m.opts.Refs.RecordAnomaly(ctx, refstore.Anomaly{RepoID: repoID, Name: newest.Key,
		Kind: refstore.AnomalyUsedAfterDelete, Detail: detail}); err != nil {
		return err
	}
	m.opts.Logger.Error("repocache: purge refused: the repo was used after its delete", "repo", repoID,
		"newest", newest.Key, "written", newest.Modified, "deleted_at", row.DeletedAt)
	return fmt.Errorf("%w: %s: %s", ErrUsedAfterDelete, repoID, detail)
}

// finishPurge deletes every file under a purged repo's prefix, then marks
// the purge finished and drops this server's cache. Dry, it lists them.
func (m *Manager) finishPurge(ctx context.Context, repoID string, dry bool, res PurgeResult, crash func(CrashPoint) error) (PurgeResult, error) {
	keys, err := m.purgedKeys(ctx, repoID)
	if err != nil {
		return res, err
	}
	if dry {
		res.WouldDelete = keys
		if res.Paused && len(keys) > 0 {
			m.opts.Logger.Warn("repocache: deletes are paused; the purge deleted nothing",
				"repo", repoID, "would_delete", len(keys), "keys", sample(keys))
		}
		return res, nil
	}
	for _, k := range keys {
		if err := m.opts.Objects.Delete(ctx, k); err != nil {
			return res, fmt.Errorf("repocache: purge %s: %w", repoID, err)
		}
		res.Files = append(res.Files, k)
		if err := crash(CrashPurgeFile); err != nil {
			return res, err
		}
	}
	if err := m.opts.Refs.PurgeFinished(ctx, repoID); err != nil {
		return res, err
	}
	m.Drop(repoID)
	return res, nil
}

// purgedKeys lists the bucket keys under a purged repo's prefix, its
// markers left out (marker.go): the one bucket listing a delete may follow
// (deletes.go). It refuses unless
// repo_purged lists the repo with its files not yet deleted.
func (m *Manager) purgedKeys(ctx context.Context, repoID string) ([]string, error) {
	unfinished, err := m.opts.Refs.PurgeUnfinished(ctx, repoID)
	if err != nil {
		return nil, err
	}
	if !unfinished {
		return nil, fmt.Errorf("repocache: purge %s: no unfinished purge of the repo", repoID)
	}
	var keys []string
	if err := m.opts.Objects.List(ctx, "repos/"+repoID+"/", func(o objstore.Object) error {
		if !isMarker(o.Key) {
			keys = append(keys, o.Key)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("repocache: purge %s: %w", repoID, err)
	}
	return keys, nil
}

// purgeDryRun is a purge of a repo with rows that deletes nothing: when
// the repo is due, it lists the keys its rows name (its pack rows, upload
// records and sweep claims); otherwise refstore.ErrNotDue.
func (m *Manager) purgeDryRun(ctx context.Context, repoID string, age time.Duration, res PurgeResult) (PurgeResult, error) {
	due, err := m.opts.Refs.PurgeDue(ctx, age)
	if err != nil {
		return res, err
	}
	if !slices.Contains(due, repoID) {
		return res, fmt.Errorf("%w: %s", refstore.ErrNotDue, repoID)
	}
	files, err := m.opts.Refs.PackFilesNamed(ctx, repoID)
	if err != nil {
		return res, err
	}
	for _, f := range files {
		res.WouldDelete = append(res.WouldDelete, packKeys(repoID, f)...)
	}
	if res.Paused {
		m.opts.Logger.Warn("repocache: deletes are paused; the purge deleted nothing",
			"repo", repoID, "would_delete", len(res.WouldDelete), "keys", sample(res.WouldDelete))
	}
	return res, nil
}

// Drop deletes this server's cache of a repo when nothing is using it,
// and reports whether it did. A cache in use (a read in progress, or a
// write under its lease) is left for a later Drop or for eviction.
func (m *Manager) Drop(repoID string) bool {
	if !repoIDRe.MatchString(repoID) {
		return false
	}
	trash, ok, err := m.detach(repoID)
	if err != nil || !ok {
		return false
	}
	n, _ := dirBytes(trash)
	os.RemoveAll(trash)
	m.cacheBytes.Add(-n)
	m.cacheRepos.Add(-1)
	return true
}
