package users

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// Memoized wraps s so that, in a request that carries a memo (reqmemo),
// ByULID and ByHandle read each user once: a repeat gets a copy of the
// first answer, misses included, and a user read by one key is memoized
// under the other too. Every write through it clears the request's memo.
// The other reads pass through. Outside a request it is s.
func Memoized(s Store) Store { return memoStore{Store: s} }

type memoStore struct{ Store }

type (
	byULIDKind   struct{}
	byHandleKind struct{}
)

// lookup is one memoized answer: the user, or a miss.
type lookup struct {
	u  *User
	ok bool
}

func cloneLookup(l lookup) lookup {
	if l.u != nil {
		l.u = cloneUser(l.u)
	}
	return l
}

// cloneUser copies u, its slice and map included, so a caller that changes
// its copy (the auth paths set OrgMemberships) changes no one else's.
func cloneUser(u *User) *User {
	c := *u
	c.GitHubInstallations = slices.Clone(u.GitHubInstallations)
	c.OrgMemberships = maps.Clone(u.OrgMemberships)
	return &c
}

// aliases are the keys a found user is memoized under besides the one it
// was read by: ByULID(u.ULID) and ByHandle(u.Handle) read the same row.
func aliases(l lookup) []reqmemo.Key {
	if !l.ok || l.u == nil {
		return nil
	}
	return []reqmemo.Key{
		{Kind: byULIDKind{}, ID: l.u.ULID},
		{Kind: byHandleKind{}, ID: strings.ToLower(l.u.Handle)},
	}
}

func (s memoStore) ByULID(ctx context.Context, ulid string) (*User, bool) {
	l := reqmemo.Load(ctx, reqmemo.Key{Kind: byULIDKind{}, ID: ulid}, cloneLookup, func() (lookup, bool) {
		u, ok := s.Store.ByULID(ctx, ulid)
		return lookup{u: u, ok: ok}, true
	}, aliases)
	return l.u, l.ok
}

func (s memoStore) ByHandle(ctx context.Context, handle string) (*User, bool) {
	// The store compares handles lowercased, so the memo does too.
	l := reqmemo.Load(ctx, reqmemo.Key{Kind: byHandleKind{}, ID: strings.ToLower(handle)}, cloneLookup, func() (lookup, bool) {
		u, ok := s.Store.ByHandle(ctx, handle)
		return lookup{u: u, ok: ok}, true
	}, aliases)
	return l.u, l.ok
}

func (s memoStore) Add(ctx context.Context, u User) error {
	defer reqmemo.Clear(ctx)
	return s.Store.Add(ctx, u)
}

func (s memoStore) Update(ctx context.Context, u User) error {
	defer reqmemo.Clear(ctx)
	return s.Store.Update(ctx, u)
}

func (s memoStore) SetPostAsSelf(ctx context.Context, ulid string, on bool) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetPostAsSelf(ctx, ulid, on)
}

func (s memoStore) SetGitHubInstallations(ctx context.Context, ulid string, ids []int64) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGitHubInstallations(ctx, ulid, ids)
}

func (s memoStore) SetGitHubAppTokens(ctx context.Context, ulid string, t GitHubAppTokens) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGitHubAppTokens(ctx, ulid, t)
}

func (s memoStore) Delete(ctx context.Context, ulid string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.Delete(ctx, ulid)
}

func (s memoStore) RefreshGitHub(ctx context.Context, gh GitHubProfile) (*User, error) {
	defer reqmemo.Clear(ctx)
	return s.Store.RefreshGitHub(ctx, gh)
}

func (s memoStore) SetGitHubAccount(ctx context.Context, ulid string, acct GitHubAccount) (bool, error) {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGitHubAccount(ctx, ulid, acct)
}

func (s memoStore) LinkGitHub(ctx context.Context, ulid string, acct GitHubAccount) (bool, error) {
	defer reqmemo.Clear(ctx)
	return s.Store.LinkGitHub(ctx, ulid, acct)
}

func (s memoStore) SetGitHubEmails(ctx context.Context, ulid string, githubID int64, email string, verified []string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGitHubEmails(ctx, ulid, githubID, email, verified)
}

func (s memoStore) SetChangelogSeenAt(ctx context.Context, ulid, at string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetChangelogSeenAt(ctx, ulid, at)
}

func (s memoStore) SetCommitIdentity(ctx context.Context, ulid, name, email string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetCommitIdentity(ctx, ulid, name, email)
}

func (s memoStore) SetAccess(ctx context.Context, ulid string, c AccessChange) (*User, error) {
	defer reqmemo.Clear(ctx)
	return s.Store.SetAccess(ctx, ulid, c)
}

func (s memoStore) SetGitHubPRQueue(ctx context.Context, ulid string, mode PRQueueMode) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetGitHubPRQueue(ctx, ulid, mode)
}

func (s memoStore) Create(ctx context.Context, nu NewUser) (*User, error) {
	defer reqmemo.Clear(ctx)
	return s.Store.Create(ctx, nu)
}

func (s memoStore) AddIdentity(ctx context.Context, id Identity) error {
	defer reqmemo.Clear(ctx)
	return s.Store.AddIdentity(ctx, id)
}

func (s memoStore) RemoveIdentity(ctx context.Context, ulid, method, provider, subject string, works Works) error {
	defer reqmemo.Clear(ctx)
	return s.Store.RemoveIdentity(ctx, ulid, method, provider, subject, works)
}

func (s memoStore) TouchIdentity(ctx context.Context, method, provider, subject string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.TouchIdentity(ctx, method, provider, subject)
}

func (s memoStore) SetIdentityCredential(ctx context.Context, ulid, method, provider, subject, credential string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetIdentityCredential(ctx, ulid, method, provider, subject, credential)
}

func (s memoStore) RenameIdentity(ctx context.Context, ulid, method, provider, subject, name string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.RenameIdentity(ctx, ulid, method, provider, subject, name)
}

func (s memoStore) SetOIDCEmails(ctx context.Context, ulid, issuer string, emails []string) error {
	defer reqmemo.Clear(ctx)
	return s.Store.SetOIDCEmails(ctx, ulid, issuer, emails)
}

func (s memoStore) PruneOIDCEmails(ctx context.Context, trusted string) (int64, error) {
	defer reqmemo.Clear(ctx)
	return s.Store.PruneOIDCEmails(ctx, trusted)
}

func (s memoStore) RewriteOIDCIssuer(ctx context.Context, from, to string, dryRun bool) (OIDCIssuerRewrite, error) {
	defer reqmemo.Clear(ctx)
	return s.Store.RewriteOIDCIssuer(ctx, from, to, dryRun)
}
