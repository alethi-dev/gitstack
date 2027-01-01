package repocache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// ErrHoldsRemoved is Stage's refusal of a store that has an object the
// rewrite removes.
var ErrHoldsRemoved = errors.New("repocache: the new store has an object the rewrite removes")

// Stage builds a store beside a repo's own from the bare repo at dir, for
// refstore.SwitchStore to move the repo to
// (docs/design/2026-12-26-rewrite-landed-history.md, "The steps"). Nothing
// serves it until then, and the purge removes it once keep has passed.
//
// Before it returns the store's id, it reads the store back from the
// bucket and Postgres alone, as a server filling a cache would, and checks
// that every ref resolves with its whole history and that no object in
// removed is in any pack. A store that fails is retired at once.
func (l *Locker) Stage(ctx context.Context, dir, defaultBranch string, removed map[string]bool, keep time.Duration) (_ string, err error) {
	v, err := ReadFolder(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("repocache: stage: %w", err)
	}
	v.Head = defaultBranch
	refs := l.m.opts.Refs
	store, err := ulid.New()
	if err != nil {
		return "", fmt.Errorf("repocache: stage: %w", err)
	}
	if err := refs.CreateStaged(ctx, store, defaultBranch, keep); err != nil {
		return "", err
	}
	defer func() {
		if err == nil {
			return
		}
		if rerr := refs.StageStore(context.WithoutCancel(ctx), store, 0); rerr != nil {
			l.m.opts.Logger.Warn("repocache: retire a store that could not be built; its purge date retires it", "store", store, "err", rerr)
		}
	}()
	if _, err := l.m.Copy(ctx, store, dir, v, CopyOptions{}); err != nil {
		return "", fmt.Errorf("repocache: stage %s: %w", store, err)
	}
	if err := l.m.prove(ctx, store, removed); err != nil {
		return "", err
	}
	if err := refs.StageStore(ctx, store, keep); err != nil {
		return "", err
	}
	return store, nil
}

// prove rebuilds a store from its rows and bucket files and checks it
// (Stage).
func (m *Manager) prove(ctx context.Context, store string, removed map[string]bool) error {
	work, err := os.MkdirTemp(m.opts.Root, workPrefix+"prove-")
	if err != nil {
		return fmt.Errorf("repocache: prove %s: %w", store, err)
	}
	defer os.RemoveAll(work)
	dir := filepath.Join(work, "repo.git")
	if _, _, err := rebuildInto(ctx, m.opts.Refs, m.opts.Objects, store, dir, ""); err != nil {
		return fmt.Errorf("repocache: prove %s: %w", store, err)
	}
	if err := fsckRebuilt(ctx, dir, store, false); err != nil {
		return fmt.Errorf("repocache: prove %s: %w", store, err)
	}
	// Every object of every pack, whether a ref reaches it or not.
	out, err := git(ctx, dir, nil, "cat-file", "--batch-all-objects", "--unordered", "--batch-check=%(objectname)")
	if err != nil {
		return fmt.Errorf("repocache: prove %s: %w", store, err)
	}
	for _, oid := range strings.Fields(out) {
		if removed[oid] {
			return fmt.Errorf("%w: %s in %s", ErrHoldsRemoved, oid, store)
		}
	}
	return nil
}
