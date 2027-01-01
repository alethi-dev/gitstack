package repocache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Which store holds a repo's data
// (docs/design/2026-12-26-rewrite-landed-history.md, "A repo's storage gets
// its own id"). The Manager and everything under it work on stores: a
// cache, a lease, a pack and a purge belong to a store's id. The Locker is
// where a repo's id becomes its store's.
//
// The answer costs a request nothing. The Locker goes to the store it last
// knew of (the repo's own id, until it learns otherwise) and lets the
// truth correct it: a switch marks the store it leaves deleted, in the
// transaction that points the repo at the next one, so an operation on a
// store a repo has left is always told the store is gone. Only then does
// the Locker ask where the repo went, and it runs the operation once more
// there. A repo that is really gone costs that one extra read.

// stores is what one server knows of where its repos' data is: the repos
// not under their own id.
type stores struct {
	mu    sync.RWMutex
	moved map[string]string
	// clearAgain is set by a move and taken by the next eviction pass: a
	// read of the old store that was still running may have put its content
	// back in memory after the move cleared it.
	clearAgain atomic.Bool
}

// of is the store repoID was last known to be on.
func (s *stores) of(repoID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if id, ok := s.moved[repoID]; ok {
		return id
	}
	return repoID
}

func (s *stores) set(repoID, storeID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if storeID == repoID {
		delete(s.moved, repoID)
		return
	}
	if s.moved == nil {
		s.moved = map[string]string{}
	}
	s.moved[repoID] = storeID
}

func storeGone(err error) bool {
	return errors.Is(err, refstore.ErrRepoDeleted) || errors.Is(err, refstore.ErrRepoNotFound)
}

// StoreOf is the store this server last knew repoID to be on. It asks
// nothing, so it may name a store the repo has left; an operation there is
// refused (refstore.ErrRepoDeleted), never served.
func (m *Manager) StoreOf(repoID string) string { return m.stores.of(repoID) }

// follow asks the truth which store repoID is on, and reports whether that
// is another one than from, which was found gone.
func (m *Manager) follow(ctx context.Context, repoID, from string) (string, bool, error) {
	id, err := m.opts.Refs.StoreOf(ctx, repoID)
	if err != nil {
		return "", false, err
	}
	if id == from {
		return id, false, nil
	}
	m.moveTo(repoID, id)
	return id, true, nil
}

// moveTo records that repoID is on store from now on, and drops this
// server's cache of the store it was on, once nothing uses it. What the
// process keeps in memory of any repo is forgotten first (gitcaches), so
// the read that goes on finds nothing of the old store.
func (m *Manager) moveTo(repoID, store string) {
	was := m.stores.of(repoID)
	if was == store {
		return
	}
	m.stores.set(repoID, store)
	m.opts.Logger.Info("repocache: a repo moved to another store", "repo", repoID, "from", was, "to", store)
	gitcaches.Clear()
	m.stores.clearAgain.Store(true)
	m.Drop(was)
}

// onStore runs f on the store repoID's data is in. When f finds that store
// gone, it runs f once more on the store the truth names, if that is
// another one.
func onStore[T any](ctx context.Context, m *Manager, repoID string, f func(store string) (T, error)) (T, error) {
	store := m.stores.of(repoID)
	v, err := f(store)
	if err == nil || !storeGone(err) {
		return v, err
	}
	next, moved, ferr := m.follow(ctx, repoID, store)
	if ferr != nil {
		return v, ferr
	}
	if !moved {
		return v, err
	}
	return f(next)
}
