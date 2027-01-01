package repocache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Markers (docs/design/2026-12-26-rewrite-landed-history.md, "Restoring
// the database"). A database restored to a moment before a rewrite names
// the store the rewrite replaced as live, and would serve what it removed.
// So the replaced store gets a file that says so, beside its packs, where
// a restore does not reach. A cache is never filled from a marked store,
// and the purge leaves the marker in place.
//
// The same database takes the store with the new history for one nobody
// uses, and would purge it on its date. So that store has a file too, and
// the purge keeps a store that served a repo the database knows nothing of.
//
// A bucket file is written once, so each rewrite has marker files of its
// own: replaced-<id>.json on the store it left and served-<id>.json on the
// one it moved to, and once it is undone restored-<id>.json on the first
// and left-<id>.json on the second.

const (
	replacedMarker = "replaced-"
	restoredMarker = "restored-"
	servedMarker   = "served-"
	leftMarker     = "left-"
)

var markerKinds = []string{replacedMarker, restoredMarker, servedMarker, leftMarker}

// ErrReplaced refuses to serve a store that a rewrite replaced, though the
// database says it is live: the database was restored to before the
// rewrite. gsadmin storage doctor lists such stores.
var ErrReplaced = errors.New("repocache: a history rewrite replaced this store, and the database does not know of it")

// Marker is what a replaced store's marker holds: enough to move the repo
// to the new store again.
type Marker struct {
	Repo, From, To string
	ID             string
	DefaultBranch  string
	Version        int64
	Refs           map[string]string
	Packs          []refstore.Pack
	// Rewrite is the review data's part, as the caller of MarkReplaced
	// gave it.
	Rewrite json.RawMessage
}

func markerKey(store, kind, id string) string {
	return "repos/" + store + "/" + kind + id + ".json"
}

// parseMarker splits a marker's key.
func parseMarker(key string) (store, kind, id string, ok bool) {
	store, inRepo := repoOfKey(key)
	name, isJSON := strings.CutSuffix(strings.TrimPrefix(key, "repos/"+store+"/"), ".json")
	if !inRepo || !isJSON {
		return "", "", "", false
	}
	for _, kind := range markerKinds {
		if id, ok := strings.CutPrefix(name, kind); ok && repoIDRe.MatchString(id) {
			return store, kind, id, true
		}
	}
	return "", "", "", false
}

func isMarker(key string) bool {
	_, _, _, ok := parseMarker(key)
	return ok
}

// replacedBy is the id of a rewrite that replaced a store and was not
// undone, "" when there is none.
func replacedBy(ctx context.Context, objs objstore.Store, store string) (string, error) {
	// One probe answers for every store that was never replaced.
	prefix := "repos/" + store + "/"
	if _, any, err := objs.First(ctx, prefix+replacedMarker); err != nil || !any {
		return "", err
	}
	replaced := map[string]bool{}
	for _, kind := range []string{replacedMarker, restoredMarker} {
		if err := objs.List(ctx, prefix+kind, func(o objstore.Object) error {
			if _, kind, id, ok := parseMarker(o.Key); ok {
				replaced[id] = kind == replacedMarker
			}
			return nil
		}); err != nil {
			return "", err
		}
	}
	for id, still := range replaced {
		if still {
			return id, nil
		}
	}
	return "", nil
}

// ReplacedBy is the rewrite whose mark stands on a store, "" when there is
// none.
func ReplacedBy(ctx context.Context, objs objstore.Store, store string) (string, error) {
	return replacedBy(ctx, objs, store)
}

// notReplaced refuses a store with a marker (ErrReplaced).
func (m *Manager) notReplaced(ctx context.Context, store string) error {
	id, err := replacedBy(ctx, m.opts.Objects, store)
	if err != nil {
		return fmt.Errorf("repocache: look for a marker on %s: %w", store, err)
	}
	if id != "" {
		return fmt.Errorf("%w: store %s, rewrite %s", ErrReplaced, store, id)
	}
	return nil
}

// ReadMarker reads the marker a rewrite left on a store.
func ReadMarker(ctx context.Context, objs objstore.Store, store, id string) (Marker, error) {
	var mk Marker
	r, err := objs.Get(ctx, markerKey(store, replacedMarker, id))
	if err != nil {
		return mk, fmt.Errorf("repocache: marker %s of %s: %w", id, store, err)
	}
	defer r.Close()
	if err := json.NewDecoder(r).Decode(&mk); err != nil {
		return mk, fmt.Errorf("repocache: marker %s of %s: %w", id, store, err)
	}
	return mk, nil
}

// putMarker writes a marker file. One that is there already stays.
func (m *Manager) putMarker(ctx context.Context, key string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("repocache: marker %s: %w", key, err)
	}
	err = m.opts.Objects.Put(ctx, key, bytes.NewReader(b), int64(len(b)), objstore.SumOf(b))
	if err != nil && !errors.Is(err, objstore.ErrExists) {
		return fmt.Errorf("repocache: marker %s: %w", key, err)
	}
	return nil
}

// Moved implements repolock.Switcher.
func (l *Locker) Moved(repo repolock.Repo) bool { return l.m.StoreOf(repo.ID) != repo.ID }

// AnyMoved implements repolock.Switcher.
func (l *Locker) AnyMoved(ctx context.Context) (bool, error) {
	moved, err := l.m.opts.Refs.MovedStores(ctx)
	return len(moved) > 0, err
}

// Store implements repolock.Switcher.
func (l *Locker) Store(ctx context.Context, repo repolock.Repo) (string, error) {
	return l.m.opts.Refs.StoreOf(ctx, repo.ID)
}

// Switch implements repolock.Switcher (refstore.SwitchStore).
func (l *Locker) Switch(ctx context.Context, repo repolock.Repo, w repolock.Write, to string, during func(ctx context.Context, tx refstore.Tx, refs map[string]string) error) error {
	lw, ok := w.(*leasedWrite)
	if !ok {
		return errors.New("repocache: switch: not a write of this backend")
	}
	// No other write runs under this lease, so the refs the caller read in
	// w's folder are this version's.
	st, err := l.liveState(ctx, lw.w.lease.RepoID)
	if err != nil {
		return err
	}
	sw := refstore.Switch{RepoID: repo.ID, Lease: lw.w.lease, Version: st.Version, To: to}
	if err := l.m.opts.Refs.SwitchStore(ctx, sw, func(ctx context.Context, tx refstore.Tx) error {
		refs, err := refstore.RefsOn(ctx, tx, to)
		if err != nil {
			return err
		}
		return during(ctx, tx, refs)
	}); err != nil {
		return err
	}
	l.m.moveTo(repo.ID, to)
	return nil
}

// Release implements repolock.Switcher (refstore.ReleaseStore). A store
// that is gone already is no error.
func (l *Locker) Release(ctx context.Context, store string, keep time.Duration) error {
	err := l.m.opts.Refs.ReleaseStore(ctx, store, keep)
	if errors.Is(err, refstore.ErrNotStaged) {
		if purged, perr := l.m.opts.Refs.IsPurged(ctx, store); perr == nil && purged {
			return nil
		}
	}
	return err
}

// MarkRestored implements repolock.Switcher.
func (l *Locker) MarkRestored(ctx context.Context, store, left, id string) error {
	body := struct{ ID string }{id}
	if err := l.m.putMarker(ctx, markerKey(store, restoredMarker, id), body); err != nil {
		return err
	}
	return l.m.putMarker(ctx, markerKey(left, leftMarker, id), body)
}

// ReplacedBy implements repolock.Switcher.
func (l *Locker) ReplacedBy(ctx context.Context, store string) (string, []byte, error) {
	id, err := replacedBy(ctx, l.m.opts.Objects, store)
	if err != nil || id == "" {
		return "", nil, err
	}
	mk, err := ReadMarker(ctx, l.m.opts.Objects, store, id)
	return id, mk.Rewrite, err
}

// Recover implements repolock.Switcher.
func (l *Locker) Recover(ctx context.Context, repo repolock.Repo, id string, keep time.Duration, during func(ctx context.Context, tx refstore.Tx, refs map[string]string) error) error {
	refs := l.m.opts.Refs
	from, err := refs.StoreOf(ctx, repo.ID)
	if err != nil {
		return err
	}
	mk, err := ReadMarker(ctx, l.m.opts.Objects, from, id)
	if err != nil {
		return err
	}
	if mk.Repo != repo.ID || mk.From != from || mk.ID != id {
		return fmt.Errorf("repocache: recover %s: the marker on %s is of repo %s", repo.ID, from, mk.Repo)
	}
	if err := refs.RestoreStore(ctx, mk.To, mk.DefaultBranch, mk.Version, mk.Refs, mk.Packs, keep); err != nil {
		return err
	}
	// No cache can be filled from a marked store, so there is no write to
	// take. The lease alone keeps two recoveries apart.
	lease, st, err := refs.AcquireLeaseState(ctx, from, l.m.opts.Holder, l.m.opts.LeaseTTL)
	if err != nil {
		return err
	}
	defer func() { _ = refs.ReleaseLease(context.WithoutCancel(ctx), lease) }()
	if err := refs.ForgetPushes(ctx, lease); err != nil {
		return err
	}
	if err := refs.SwitchStore(ctx, refstore.Switch{RepoID: repo.ID, Lease: lease, Version: st.Version, To: mk.To},
		func(ctx context.Context, tx refstore.Tx) error { return during(ctx, tx, mk.Refs) }); err != nil {
		return err
	}
	l.m.moveTo(repo.ID, mk.To)
	return nil
}

// MarkReplaced implements repolock.Switcher.
func (l *Locker) MarkReplaced(ctx context.Context, repo repolock.Repo, from, id string, rewrite []byte) error {
	to, err := l.m.opts.Refs.StoreOf(ctx, repo.ID)
	if err != nil {
		return err
	}
	if to == from {
		return fmt.Errorf("repocache: mark %s replaced: repo %s is on it", from, repo.ID)
	}
	sn, err := l.m.opts.Refs.Snapshot(ctx, to)
	if err != nil {
		return err
	}
	defer sn.Close(ctx)
	refs, err := sn.LiveRefs(ctx)
	if err != nil {
		return err
	}
	packs, err := sn.LivePacks(ctx)
	if err != nil {
		return err
	}
	mk := Marker{Repo: repo.ID, From: from, To: to, ID: id, DefaultBranch: sn.State.DefaultBranch, Version: sn.State.Version,
		Refs: make(map[string]string, len(refs)), Rewrite: rewrite}
	for _, r := range refs {
		mk.Refs[r.Name] = r.Target
	}
	for _, p := range packs {
		mk.Packs = append(mk.Packs, refstore.Pack{File: p.File, Bytes: p.Bytes, Objects: p.Objects})
	}
	if err := l.m.putMarker(ctx, markerKey(to, servedMarker, id), struct{ ID, Repo, From string }{id, repo.ID, from}); err != nil {
		return err
	}
	return l.m.putMarker(ctx, markerKey(from, replacedMarker, id), mk)
}
