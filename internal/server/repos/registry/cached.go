package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
)

// The registry's cached reads (entitycache): the repo with its grants, an
// org's members, a user's memberships and an org namespace. Each decorator
// overrides only its reads and passes every other method through, writes
// included: the app database reports its writes to the cache itself, so a
// write through the store, round it, or from another process drops what it
// changed. Over the Postgres stores a miss and an empty list are kept too
// (the insert that would change them drops them), since those stores tell
// them from a failed read; over any other store only a found value is
// kept. Misses count against the cache's misses' cap, not its values'.
// A nil cache returns the store. The memo decorators go on top.

type (
	cachedRepoByNameKind     struct{}
	cachedRepoByGitHubIDKind struct{}
	cachedRepoByIDKind       struct{}
	cachedMembershipsKind    struct{}
	cachedOrgMembersKind     struct{}
	cachedOrgNamespaceKind   struct{}
)

// repoReads are the tables a repo lookup reads: the repo, its grants, the
// users its grants join (a deleted user's grants drop out), and the old
// names it took over (Repo.TookOverName).
var repoReads = entitycache.Of(entitycache.Repos, entitycache.RepoGrants, entitycache.Users, entitycache.RepoRedirects)

// Cached wraps s so that Get and ByGitHubRepoID, in a request, read the
// repo with its grants through c; a repo found by its GitHub id is kept
// for Get too.
func Cached(s Store, c *entitycache.Cache) Store {
	if c == nil {
		return s
	}
	return cachedRepos{Store: s, c: c}
}

type cachedRepos struct {
	Store
	c *entitycache.Cache
}

// checkedRepoReads is the Postgres store's repo reads that report a failed
// read apart from a miss.
type checkedRepoReads interface {
	getChecked(ctx context.Context, ns, name string) (*Repo, bool, error)
	byGitHubRepoIDChecked(ctx context.Context, repoID int64) (*Repo, bool, error)
	byIDChecked(ctx context.Context, id string) (*Repo, bool, error)
}

func cachedRepoNameKey(ns, name string) entitycache.Key {
	return entitycache.Key{Kind: cachedRepoByNameKind{}, ID: ns + "/" + name}
}

func (s cachedRepos) load(ctx context.Context, k entitycache.Key, also func(repoLookup) []entitycache.Key,
	checked func(checkedRepoReads) (*Repo, bool, error), plain func() (*Repo, bool)) repoLookup {
	return entitycache.Load(ctx, s.c, entitycache.Lookup[repoLookup]{
		Key: k, Reads: repoReads, Clone: cloneRepoLookup, Also: also,
		Miss: func(l repoLookup) bool { return !l.ok },
		Load: func() (repoLookup, bool) {
			if cr, ok := s.Store.(checkedRepoReads); ok {
				r, found, err := checked(cr)
				if err != nil {
					return repoLookup{}, false
				}
				return repoLookup{r: r, ok: found}, true
			}
			r, found := plain()
			return repoLookup{r: r, ok: found}, found
		},
	})
}

func (s cachedRepos) Get(ctx context.Context, ns, name string) (*Repo, bool) {
	l := s.load(ctx, cachedRepoNameKey(ns, name), func(l repoLookup) []entitycache.Key {
		// The git side's callbacks find the repo by its id next.
		if !l.ok || l.r == nil || l.r.ID == "" {
			return nil
		}
		return []entitycache.Key{{Kind: cachedRepoByIDKind{}, ID: l.r.ID}}
	},
		func(cr checkedRepoReads) (*Repo, bool, error) { return cr.getChecked(ctx, ns, name) },
		func() (*Repo, bool) { return s.Store.Get(ctx, ns, name) })
	return l.r, l.ok
}

func (s cachedRepos) ByGitHubRepoID(ctx context.Context, repoID int64) (*Repo, bool) {
	k := entitycache.Key{Kind: cachedRepoByGitHubIDKind{}, ID: strconv.FormatInt(repoID, 10)}
	l := s.load(ctx, k, func(l repoLookup) []entitycache.Key {
		if !l.ok || l.r == nil {
			return nil
		}
		return []entitycache.Key{cachedRepoNameKey(l.r.Namespace, l.r.Name)}
	},
		func(cr checkedRepoReads) (*Repo, bool, error) { return cr.byGitHubRepoIDChecked(ctx, repoID) },
		func() (*Repo, bool) { return s.Store.ByGitHubRepoID(ctx, repoID) })
	return l.r, l.ok
}

func (s cachedRepos) ByID(ctx context.Context, id string) (*Repo, bool) {
	k := entitycache.Key{Kind: cachedRepoByIDKind{}, ID: id}
	l := s.load(ctx, k, func(l repoLookup) []entitycache.Key {
		if !l.ok || l.r == nil {
			return nil
		}
		return []entitycache.Key{cachedRepoNameKey(l.r.Namespace, l.r.Name)}
	},
		func(cr checkedRepoReads) (*Repo, bool, error) { return cr.byIDChecked(ctx, id) },
		func() (*Repo, bool) { return s.Store.ByID(ctx, id) })
	return l.r, l.ok
}

// getChecked is Get with a failed read reported apart from a miss: the
// repo and its grants in one query, as Get reads them.
func (s *PostgresStore) getChecked(ctx context.Context, ns, name string) (*Repo, bool, error) {
	rows, err := s.q.GetRepoWithGrants(ctx, db.GetRepoWithGrantsParams{Namespace: ns, Name: name})
	if err != nil {
		log.ErrorContext(ctx, "registry store: get repo", "err", err)
		return nil, false, err
	}
	r, ok := repoWithGrants(len(rows), func(i int) (db.Repo, sql.NullString, sql.NullString) {
		return rows[i].Repo, rows[i].GrantUserUlid, rows[i].GrantRole
	}, len(rows) > 0 && rows[0].TookOverName)
	return r, ok, nil
}

// byGitHubRepoIDChecked is getChecked for ByGitHubRepoID.
func (s *PostgresStore) byGitHubRepoIDChecked(ctx context.Context, repoID int64) (*Repo, bool, error) {
	rows, err := s.q.GetRepoByGitHubRepoIDWithGrants(ctx, repoID)
	if err != nil {
		log.ErrorContext(ctx, "registry store: get repo by github id", "err", err)
		return nil, false, err
	}
	r, ok := repoWithGrants(len(rows), func(i int) (db.Repo, sql.NullString, sql.NullString) {
		return rows[i].Repo, rows[i].GrantUserUlid, rows[i].GrantRole
	}, len(rows) > 0 && rows[0].TookOverName)
	return r, ok, nil
}

// orgMemberReads are the tables the org member lookups read.
var orgMemberReads = entitycache.Of(entitycache.OrgMembers)

// CachedOrgMembers wraps s so that MembershipsFor and ListByOrg, in a
// request, read through c.
func CachedOrgMembers(s OrgMemberStore, c *entitycache.Cache) OrgMemberStore {
	if c == nil {
		return s
	}
	return cachedOrgMembers{OrgMemberStore: s, c: c}
}

type cachedOrgMembers struct {
	OrgMemberStore
	c *entitycache.Cache
}

// checkedMemberReads is the Postgres store's member reads that report a
// failed read apart from none.
type checkedMemberReads interface {
	membershipsForChecked(ctx context.Context, userULID string) (map[string]string, error)
}

func (s cachedOrgMembers) MembershipsFor(ctx context.Context, userULID string) map[string]string {
	return entitycache.Load(ctx, s.c, entitycache.Lookup[map[string]string]{
		Key:   entitycache.Key{Kind: cachedMembershipsKind{}, ID: userULID},
		Reads: orgMemberReads, Clone: maps.Clone[map[string]string],
		Load: func() (map[string]string, bool) {
			if cr, ok := s.OrgMemberStore.(checkedMemberReads); ok {
				m, err := cr.membershipsForChecked(ctx, userULID)
				return m, err == nil
			}
			m := s.OrgMemberStore.MembershipsFor(ctx, userULID)
			return m, len(m) > 0
		},
	})
}

func (s cachedOrgMembers) ListByOrg(ctx context.Context, orgHandle string) []OrgMember {
	return entitycache.Load(ctx, s.c, entitycache.Lookup[[]OrgMember]{
		Key:   entitycache.Key{Kind: cachedOrgMembersKind{}, ID: strings.ToLower(orgHandle)},
		Reads: orgMemberReads, Clone: slices.Clone[[]OrgMember],
		// An org with no members is a handle no org has.
		Miss: func(ms []OrgMember) bool { return len(ms) == 0 },
		Load: func() ([]OrgMember, bool) {
			ms, err := s.OrgMemberStore.ListByOrgChecked(ctx, orgHandle)
			if err != nil {
				return []OrgMember{}, false
			}
			return ms, true
		},
	})
}

// ListByOrgChecked is ListByOrg through the cache, with a failed read
// reported: Load runs its own read unless the cache holds a good one, and
// a failed read is never cached.
func (s cachedOrgMembers) ListByOrgChecked(ctx context.Context, orgHandle string) ([]OrgMember, error) {
	var readErr error
	ms := entitycache.Load(ctx, s.c, entitycache.Lookup[[]OrgMember]{
		Key:   entitycache.Key{Kind: cachedOrgMembersKind{}, ID: strings.ToLower(orgHandle)},
		Reads: orgMemberReads, Clone: slices.Clone[[]OrgMember],
		Miss: func(ms []OrgMember) bool { return len(ms) == 0 },
		Load: func() ([]OrgMember, bool) {
			ms, err := s.OrgMemberStore.ListByOrgChecked(ctx, orgHandle)
			if err != nil {
				readErr = err
				return []OrgMember{}, false
			}
			return ms, true
		},
	})
	if readErr != nil {
		return nil, readErr
	}
	return ms, nil
}

// membershipsForChecked is MembershipsFor with a failed read reported.
func (s *OrgMemberPostgresStore) membershipsForChecked(ctx context.Context, userULID string) (map[string]string, error) {
	rows, err := s.q.ListOrgMembershipsForUser(ctx, userULID)
	if err != nil {
		log.ErrorContext(ctx, "orgmember store: memberships for user", "err", err)
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.OrgHandle] = r.Role
	}
	return out, nil
}

// ListByOrgChecked is ListByOrg with a failed read reported.
func (s *OrgMemberPostgresStore) ListByOrgChecked(ctx context.Context, orgHandle string) ([]OrgMember, error) {
	rows, err := s.q.ListOrgMembers(ctx, strings.ToLower(orgHandle))
	if err != nil {
		log.ErrorContext(ctx, "orgmember store: list by org", "err", err)
		return nil, err
	}
	out := make([]OrgMember, 0, len(rows))
	for _, r := range rows {
		out = append(out, orgMemberFromRow(r))
	}
	return out, nil
}

// orgNamespaceLookup is one cached org namespace answer: the org, or a
// miss.
type orgNamespaceLookup struct {
	n  *OrgNamespace
	ok bool
}

func cloneOrgNamespaceLookup(l orgNamespaceLookup) orgNamespaceLookup {
	if l.n != nil {
		c := *l.n
		l.n = &c
	}
	return l
}

// CachedOrgNamespaces wraps s so that ByHandle, in a request, reads the
// org through c.
func CachedOrgNamespaces(s OrgNamespaceStore, c *entitycache.Cache) OrgNamespaceStore {
	if c == nil {
		return s
	}
	return cachedOrgNamespaces{OrgNamespaceStore: s, c: c}
}

type cachedOrgNamespaces struct {
	OrgNamespaceStore
	c *entitycache.Cache
}

// profileFiller is the Postgres store's FillGitHubProfile, which the
// GitHub import listing finds by asserting it on the store it holds.
type profileFiller interface {
	FillGitHubProfile(ctx context.Context, handle, avatarURL string, githubID int64) (bool, error)
}

// FillGitHubProfile passes through to the wrapped store's, so the
// decorator hides no write the import listing asserts for.
func (s cachedOrgNamespaces) FillGitHubProfile(ctx context.Context, handle, avatarURL string, githubID int64) (bool, error) {
	f, ok := s.OrgNamespaceStore.(profileFiller)
	if !ok {
		return false, fmt.Errorf("registry: %T cannot fill an org's GitHub profile", s.OrgNamespaceStore)
	}
	return f.FillGitHubProfile(ctx, handle, avatarURL, githubID)
}

type checkedOrgNamespaceReads interface {
	byHandleChecked(ctx context.Context, handle string) (*OrgNamespace, bool, error)
}

func (s cachedOrgNamespaces) ByHandle(ctx context.Context, handle string) (*OrgNamespace, bool) {
	l := entitycache.Load(ctx, s.c, entitycache.Lookup[orgNamespaceLookup]{
		Key:   entitycache.Key{Kind: cachedOrgNamespaceKind{}, ID: strings.ToLower(handle)},
		Reads: entitycache.Of(entitycache.OrgNamespaces), Clone: cloneOrgNamespaceLookup,
		Miss: func(l orgNamespaceLookup) bool { return !l.ok },
		Load: func() (orgNamespaceLookup, bool) {
			if cr, ok := s.OrgNamespaceStore.(checkedOrgNamespaceReads); ok {
				n, found, err := cr.byHandleChecked(ctx, handle)
				if err != nil {
					return orgNamespaceLookup{}, false
				}
				return orgNamespaceLookup{n: n, ok: found}, true
			}
			n, found := s.OrgNamespaceStore.ByHandle(ctx, handle)
			return orgNamespaceLookup{n: n, ok: found}, found
		},
	})
	return l.n, l.ok
}

// byHandleChecked is ByHandle with a failed read reported apart from a
// miss.
func (s *OrgNamespacePostgresStore) byHandleChecked(ctx context.Context, handle string) (*OrgNamespace, bool, error) {
	row, err := s.q.GetOrgNamespaceByHandle(ctx, strings.ToLower(handle))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		log.ErrorContext(ctx, "orgnamespace store: by handle", "err", err)
		return nil, false, err
	}
	n := orgNamespaceFromRow(row)
	return &n, true, nil
}
