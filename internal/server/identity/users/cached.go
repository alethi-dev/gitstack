package users

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
)

// Cached wraps s so that ByULID, ByULIDs and ByHandle, in a request, read through
// the process's cache of app entities (entitycache): a user read by one key
// is kept under the other too, and a write to the users table drops it.
// Over the Postgres store a miss is kept as well (a signup's insert drops
// it), since that store tells a miss from a failed read; over any other
// store only a found user is. Every other method passes through, writes
// included: the app database reports its writes to the cache itself. A
// nil cache returns s. Memoized goes on top of it.
func Cached(s Store, c *entitycache.Cache) Store {
	if c == nil {
		return s
	}
	return cachedStore{Store: s, c: c}
}

type cachedStore struct {
	Store
	c *entitycache.Cache
}

type (
	cachedByULIDKind   struct{}
	cachedByHandleKind struct{}
)

// checkedReads is the Postgres store's lookups that report a failed read
// apart from a miss.
type checkedReads interface {
	byULIDChecked(ctx context.Context, ulid string) (*User, bool, error)
	byHandleChecked(ctx context.Context, handle string) (*User, bool, error)
}

// cachedAliases are the cache keys a found user is kept under.
func cachedAliases(l lookup) []entitycache.Key {
	if !l.ok || l.u == nil {
		return nil
	}
	return []entitycache.Key{
		{Kind: cachedByULIDKind{}, ID: l.u.ULID},
		{Kind: cachedByHandleKind{}, ID: strings.ToLower(l.u.Handle)},
	}
}

// userMissing reports a lookup that found no user, which the cache keeps
// under its misses' cap.
func userMissing(l lookup) bool { return !l.ok }

// userReads are the tables a user lookup reads.
var userReads = entitycache.Of(entitycache.Users)

func (s cachedStore) load(ctx context.Context, k entitycache.Key,
	checked func(checkedReads) (*User, bool, error), plain func() (*User, bool)) lookup {
	return entitycache.Load(ctx, s.c, entitycache.Lookup[lookup]{
		Key: k, Reads: userReads, Clone: cloneLookup, Also: cachedAliases, Miss: userMissing,
		Load: func() (lookup, bool) {
			if cr, ok := s.Store.(checkedReads); ok {
				u, found, err := checked(cr)
				if err != nil {
					return lookup{}, false
				}
				return lookup{u: u, ok: found}, true
			}
			u, found := plain()
			return lookup{u: u, ok: found}, found
		},
	})
}

func (s cachedStore) ByULID(ctx context.Context, ulid string) (*User, bool) {
	l := s.load(ctx, entitycache.Key{Kind: cachedByULIDKind{}, ID: ulid},
		func(cr checkedReads) (*User, bool, error) { return cr.byULIDChecked(ctx, ulid) },
		func() (*User, bool) { return s.Store.ByULID(ctx, ulid) })
	return l.u, l.ok
}

func (s cachedStore) ByHandle(ctx context.Context, handle string) (*User, bool) {
	l := s.load(ctx, entitycache.Key{Kind: cachedByHandleKind{}, ID: strings.ToLower(handle)},
		func(cr checkedReads) (*User, bool, error) { return cr.byHandleChecked(ctx, handle) },
		func() (*User, bool) { return s.Store.ByHandle(ctx, handle) })
	return l.u, l.ok
}

// ByULIDs serves the users it keeps and reads the rest in one ByULIDs,
// keeping each user found and each ULID with no user (ByULIDs reports a
// failed read as an error, so its misses are misses). A failed read
// keeps nothing and is the caller's error.
func (s cachedStore) ByULIDs(ctx context.Context, ulids []string) (map[string]*User, error) {
	keys := make([]entitycache.Key, 0, len(ulids))
	for _, id := range ulids {
		if id != "" {
			keys = append(keys, entitycache.Key{Kind: cachedByULIDKind{}, ID: id})
		}
	}
	var loadErr error
	got := entitycache.LoadMany(ctx, s.c, entitycache.Many[lookup]{
		Keys: keys, Reads: userReads, Clone: cloneLookup, Also: cachedAliases, Miss: userMissing,
		Load: func(missing []entitycache.Key) (map[entitycache.Key]lookup, bool) {
			ids := make([]string, len(missing))
			for i, k := range missing {
				ids[i] = k.ID
			}
			found, err := s.Store.ByULIDs(ctx, ids)
			if err != nil {
				loadErr = err
				return nil, false
			}
			out := make(map[entitycache.Key]lookup, len(missing))
			for _, k := range missing {
				u, ok := found[k.ID]
				out[k] = lookup{u: u, ok: ok}
			}
			return out, true
		},
	})
	if loadErr != nil {
		return nil, loadErr
	}
	out := make(map[string]*User, len(got))
	for k, l := range got {
		if l.ok {
			out[k.ID] = l.u
		}
	}
	return out, nil
}

// byULIDChecked is ByULID with a failed read reported apart from a miss,
// for the cache, which must not keep a miss that was a failure.
func (s *PostgresStore) byULIDChecked(ctx context.Context, uid string) (*User, bool, error) {
	row, err := s.q.GetUserByULID(ctx, uid)
	return checkedUser(ctx, "users store: lookup by ulid", row, err)
}

// byHandleChecked is byULIDChecked for ByHandle.
func (s *PostgresStore) byHandleChecked(ctx context.Context, h string) (*User, bool, error) {
	row, err := s.q.GetUserByHandle(ctx, strings.ToLower(h))
	return checkedUser(ctx, "users store: lookup by handle", row, err)
}

// checkedUser is a user read's answer: a miss for no row, the failure
// logged as the plain lookups log it.
func checkedUser(ctx context.Context, what string, row db.User, err error) (*User, bool, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		log.ErrorContext(ctx, what, "err", err)
		return nil, false, err
	}
	return userFromRow(row), true, nil
}
