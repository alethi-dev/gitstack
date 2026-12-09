package registry

import (
	"context"
	"maps"
	"slices"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// Memoized wraps s so that, in a request that carries a memo (reqmemo),
// Get and ByGitHubRepoID read each repo (with its grants) once: a repeat
// gets a copy of the first answer, misses included, and a repo found by
// its GitHub id is memoized for Get too. Every write through it clears
// the request's memo. The other reads pass through. Outside a request it
// is s.
func Memoized(s Store) Store { return memoStore{Store: s} }

type memoStore struct{ Store }

type (
	repoByNameKind     struct{}
	repoByGitHubIDKind struct{}
	repoByIDKind       struct{}
)

// repoLookup is one memoized answer: the repo, or a miss.
type repoLookup struct {
	r  *Repo
	ok bool
}

func cloneRepoLookup(l repoLookup) repoLookup {
	if l.r != nil {
		l.r = cloneRepo(l.r)
	}
	return l
}

// cloneRepo copies r and its grant lists.
func cloneRepo(r *Repo) *Repo {
	c := *r
	c.OwnerCollabs = slices.Clone(r.OwnerCollabs)
	c.WriteCollabs = slices.Clone(r.WriteCollabs)
	c.ReadCollabs = slices.Clone(r.ReadCollabs)
	return &c
}

func repoNameKey(ns, name string) reqmemo.Key {
	return reqmemo.Key{Kind: repoByNameKind{}, ID: ns + "/" + name}
}

func (s memoStore) Get(ctx context.Context, ns, name string) (*Repo, bool) {
	l := reqmemo.Load(ctx, repoNameKey(ns, name), cloneRepoLookup, func() (repoLookup, bool) {
		r, ok := s.Store.Get(ctx, ns, name)
		return repoLookup{r: r, ok: ok}, true
	}, func(l repoLookup) []reqmemo.Key {
		// The git side's callbacks find the repo by its id next.
		if !l.ok || l.r == nil || l.r.ID == "" {
			return nil
		}
		return []reqmemo.Key{{Kind: repoByIDKind{}, ID: l.r.ID}}
	})
	return l.r, l.ok
}

func (s memoStore) ByGitHubRepoID(ctx context.Context, repoID int64) (*Repo, bool) {
	k := reqmemo.Key{Kind: repoByGitHubIDKind{}, ID: strconv.FormatInt(repoID, 10)}
	l := reqmemo.Load(ctx, k, cloneRepoLookup, func() (repoLookup, bool) {
		r, ok := s.Store.ByGitHubRepoID(ctx, repoID)
		return repoLookup{r: r, ok: ok}, true
	}, func(l repoLookup) []reqmemo.Key {
		if !l.ok || l.r == nil {
			return nil
		}
		return []reqmemo.Key{repoNameKey(l.r.Namespace, l.r.Name)}
	})
	return l.r, l.ok
}

func (s memoStore) ByID(ctx context.Context, id string) (*Repo, bool) {
	l := reqmemo.Load(ctx, reqmemo.Key{Kind: repoByIDKind{}, ID: id}, cloneRepoLookup, func() (repoLookup, bool) {
		r, ok := s.Store.ByID(ctx, id)
		return repoLookup{r: r, ok: ok}, true
	}, func(l repoLookup) []reqmemo.Key {
		if !l.ok || l.r == nil {
			return nil
		}
		return []reqmemo.Key{repoNameKey(l.r.Namespace, l.r.Name)}
	})
	return l.r, l.ok
}

func (s memoStore) Create(ctx context.Context, r Repo) error {
	defer reqmemo.Clear(ctx)
	return s.Store.Create(ctx, r)
}

func (s memoStore) SetVisibility(ctx context.Context, ns, name string, v Visibility) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetVisibility(ctx, ns, name, v)
}

func (s memoStore) SetGitHubLink(ctx context.Context, ns, name string, link GitHubLink) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGitHubLink(ctx, ns, name, link)
}

func (s memoStore) SetGitHubMirrorStatus(ctx context.Context, ns, name, ref, sha, when, errMsg string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGitHubMirrorStatus(ctx, ns, name, ref, sha, when, errMsg)
}

func (s memoStore) SetGitHubStats(ctx context.Context, ns, name string, stars int, public bool, when string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGitHubStats(ctx, ns, name, stars, public, when)
}

func (s memoStore) SetGitHubMirrorRefStatus(ctx context.Context, ns, name, ref, sha, when, errMsg string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGitHubMirrorRefStatus(ctx, ns, name, ref, sha, when, errMsg)
}

func (s memoStore) DeleteGitHubMirrorRefStatus(ctx context.Context, ns, name, ref string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.DeleteGitHubMirrorRefStatus(ctx, ns, name, ref)
}

func (s memoStore) Delete(ctx context.Context, ns, name string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.Delete(ctx, ns, name)
}

func (s memoStore) SetGrant(ctx context.Context, ns, name, userULID string, role Role, by string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGrant(ctx, ns, name, userULID, role, by)
}

func (s memoStore) RemoveGrant(ctx context.Context, ns, name, userULID string) (bool, error) {
	defer reqmemo.Clear(ctx)
	return s.Store.RemoveGrant(ctx, ns, name, userULID)
}

func (s memoStore) SetTagline(ctx context.Context, ns, name, tagline string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetTagline(ctx, ns, name, tagline)
}

func (s memoStore) SetIcon(ctx context.Context, ns, name string, png []byte) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetIcon(ctx, ns, name, png)
}

func (s memoStore) Rename(ctx context.Context, id, newName, when string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.Rename(ctx, id, newName, when)
}

func (s memoStore) SetArchived(ctx context.Context, ns, name, when, by string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetArchived(ctx, ns, name, when, by)
}

func (s memoStore) ReleaseTakenOver(ctx context.Context, id string) (int, error) {
	defer reqmemo.Clear(ctx)
	return s.Store.ReleaseTakenOver(ctx, id)
}

// MemoizedOrgMembers wraps s so that, in a request that carries a memo,
// MembershipsFor and ListByOrg read once per user and per org, as
// Memoized does for repos. Every write through it clears the request's
// memo; the other reads pass through.
func MemoizedOrgMembers(s OrgMemberStore) OrgMemberStore { return memoOrgMembers{OrgMemberStore: s} }

type memoOrgMembers struct{ OrgMemberStore }

type (
	membershipsKind struct{}
	orgMembersKind  struct{}
)

func (s memoOrgMembers) MembershipsFor(ctx context.Context, userULID string) map[string]string {
	return reqmemo.Load(ctx, reqmemo.Key{Kind: membershipsKind{}, ID: userULID}, maps.Clone[map[string]string], func() (map[string]string, bool) {
		return s.OrgMemberStore.MembershipsFor(ctx, userULID), true
	}, nil)
}

func (s memoOrgMembers) ListByOrg(ctx context.Context, orgHandle string) []OrgMember {
	return reqmemo.Load(ctx, reqmemo.Key{Kind: orgMembersKind{}, ID: orgHandle}, slices.Clone[[]OrgMember], func() ([]OrgMember, bool) {
		return s.OrgMemberStore.ListByOrg(ctx, orgHandle), true
	}, nil)
}

// ListByOrgChecked is not memoized: ListByOrg's memo keeps a failed read
// as an empty list, which a caller that must fail closed cannot trust.
func (s memoOrgMembers) ListByOrgChecked(ctx context.Context, orgHandle string) ([]OrgMember, error) {
	return s.OrgMemberStore.ListByOrgChecked(ctx, orgHandle)
}

func (s memoOrgMembers) Upsert(ctx context.Context, m OrgMember) error {
	defer reqmemo.Clear(ctx)
	return s.OrgMemberStore.Upsert(ctx, m)
}

func (s memoOrgMembers) SeedOwner(ctx context.Context, orgHandle, userULID, createdAt string) error {
	defer reqmemo.Clear(ctx)
	return s.OrgMemberStore.SeedOwner(ctx, orgHandle, userULID, createdAt)
}

func (s memoOrgMembers) Insert(ctx context.Context, m OrgMember) (bool, error) {
	defer reqmemo.Clear(ctx)
	return s.OrgMemberStore.Insert(ctx, m)
}

func (s memoOrgMembers) SetRoleGuarded(ctx context.Context, orgHandle, userULID, role string, actorIsOwner bool) (bool, error) {
	defer reqmemo.Clear(ctx)
	return s.OrgMemberStore.SetRoleGuarded(ctx, orgHandle, userULID, role, actorIsOwner)
}

func (s memoOrgMembers) RemoveGuarded(ctx context.Context, orgHandle, userULID string, actorIsOwner bool) (bool, error) {
	defer reqmemo.Clear(ctx)
	return s.OrgMemberStore.RemoveGuarded(ctx, orgHandle, userULID, actorIsOwner)
}

func (s memoOrgMembers) Remove(ctx context.Context, orgHandle, userULID string) error {
	defer reqmemo.Clear(ctx)
	return s.OrgMemberStore.Remove(ctx, orgHandle, userULID)
}

func (s memoOrgMembers) RemoveGitHubSourced(ctx context.Context, orgHandle, userULID string) (bool, error) {
	defer reqmemo.Clear(ctx)
	return s.OrgMemberStore.RemoveGitHubSourced(ctx, orgHandle, userULID)
}
