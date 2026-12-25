package entitycache_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
	"github.com/alethi-dev/gitstack/internal/server/entitycache/entitycachetest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// stores are the stores the cache covers, wired one way: cached and
// memoized as the serve node wires them, or plain.
type stores struct {
	users    users.Store
	repos    registry.Store
	members  registry.OrgMemberStore
	orgs     registry.OrgNamespaceStore
	resolver *billing.Resolver
}

// world is a database with the cached stores and the plain ones over it,
// and the people and things the fixture made.
type world struct {
	read, write            *sql.DB
	cache                  *entitycache.Cache
	cached, plain          stores
	plansStore             *plans.Store
	billing                *billing.Store
	alice, bob, carol, sam string // ULIDs
	appID                  string // acme/app's repo id
}

// openOther is a pool of its own on the world's database: another
// process's.
func openOther(t *testing.T, w *world) *sql.DB {
	t.Helper()
	other, err := db.Connect(dbtest.URL(t, w.write), db.Options{MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	return other
}

func newULID(t *testing.T) string {
	t.Helper()
	id, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// newWorld is the fixture: alice owns the org acme and bob is a member;
// acme/app is public, mirrored as GitHub repo 77 and granted to carol to
// read; acme is on pro, paid by a subscription in its payment grace; sam
// is a user with nothing.
func newWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	w := &world{}
	w.read, w.write = dbtest.OpenRW(t)
	w.cache = entitycachetest.Start(t, w.write)
	w.plansStore, w.billing = plans.New(w.write), billing.NewStore(w.write)
	us := users.NewPostgresStoreRW(w.read, w.write)
	reg := registry.NewPostgresStoreRW(w.read, w.write)
	members := registry.NewOrgMemberPostgresStoreRW(w.read, w.write)
	orgs := registry.NewOrgNamespacePostgresStoreRW(w.read, w.write)
	resolver := billing.NewResolver(w.billing, true)
	w.plain = stores{users: us, repos: reg, members: members, orgs: orgs, resolver: resolver}
	w.cached = stores{
		users:   users.Memoized(users.Cached(us, w.cache)),
		repos:   registry.Memoized(registry.Cached(reg, w.cache)),
		members: registry.MemoizedOrgMembers(registry.CachedOrgMembers(members, w.cache)),
		orgs:    registry.CachedOrgNamespaces(orgs, w.cache),
		// The serve node's, grace included.
		resolver: resolver.Cached(w.cache).Memoized(),
	}

	w.alice, w.bob, w.carol, w.sam = newULID(t), newULID(t), newULID(t), newULID(t)
	for ulid, handle := range map[string]string{w.alice: "alice", w.bob: "bob", w.carol: "carol", w.sam: "sam"} {
		if err := us.Add(ctx, users.User{ULID: ulid, Handle: handle, DisplayName: handle, CreatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	must(t, orgs.Add(ctx, registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", GitHubID: 99, CreatedByULID: w.alice, CreatedAt: "t"}))
	must(t, members.SeedOwner(ctx, "acme", w.alice, "t"))
	must(t, members.Upsert(ctx, registry.OrgMember{OrgHandle: "acme", UserULID: w.bob, Role: registry.OrgRoleMember, CreatedAt: "t"}))
	// acme/app takes its name over from a repo renamed away from it
	// (Repo.TookOverName), which ReleaseTakenOver gives up.
	before := newULID(t)
	must(t, reg.Create(ctx, registry.Repo{ID: before, Namespace: "acme", Name: "app", OwnerULID: w.alice, CreatedAt: "t"}))
	must(t, reg.Rename(ctx, before, "app-before", "t"))
	w.appID = newULID(t)
	must(t, reg.Create(ctx, registry.Repo{ID: w.appID, Namespace: "acme", Name: "app", OwnerULID: w.alice,
		CreatedAt: "t", Visibility: registry.VisibilityPublic}))
	must(t, reg.SetGitHubLink(ctx, "acme", "app", registry.GitHubLink{Owner: "acme", Repo: "app", RepoID: 77, MirrorEnabled: true}))
	must(t, reg.SetGrant(ctx, "acme", "app", w.carol, registry.RoleRead, w.alice))
	must(t, w.plansStore.SetManaged(ctx, "acme", plans.TierPro, "stripe"))
	must(t, w.billing.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_1", CreatedByULID: w.alice}))
	must(t, w.billing.UpsertSubscription(ctx, billing.Subscription{ID: "sub_1", Namespace: "acme", Status: "past_due",
		PriceID: "price", Quantity: 2, CustomerID: "cus_1"}))
	must(t, w.billing.SetGrace(ctx, "sub_1", time.Now().Add(72*time.Hour)))
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// secondErr is a two-result call's error, for must.
func secondErr[T any](_ T, err error) error { return err }

// view renders every lookup the cache serves, through s, for the fixture's
// keys, misses included: what a request would see.
func (w *world) view(ctx context.Context, s stores) string {
	var b strings.Builder
	ids := []string{w.alice, w.bob, w.carol, w.sam, "01NOSUCHUSER0000000000000"}
	many, err := s.users.ByULIDs(ctx, ids)
	fmt.Fprintf(&b, "users by ulids: %v\n", err)
	for _, id := range ids {
		fmt.Fprintf(&b, "  %s: %s\n", id, showUser(many[id]))
	}
	for _, id := range ids {
		u, ok := s.users.ByULID(ctx, id)
		fmt.Fprintf(&b, "user %s: %v %s\n", id, ok, showUser(u))
		fmt.Fprintf(&b, "memberships %s: %v\n", id, s.members.MembershipsFor(ctx, id))
	}
	for _, h := range []string{"alice", "bob", "carol", "sam", "dave", "erin", "acme"} {
		u, ok := s.users.ByHandle(ctx, h)
		fmt.Fprintf(&b, "handle %s: %v %s\n", h, ok, showUser(u))
	}
	for _, org := range []string{"acme", "beta"} {
		fmt.Fprintf(&b, "members %s: %v\n", org, s.members.ListByOrg(ctx, org))
		n, ok := s.orgs.ByHandle(ctx, org)
		fmt.Fprintf(&b, "org %s: %v %+v\n", org, ok, deref(n))
	}
	for _, name := range []string{"app", "new", "app-archive"} {
		r, ok := s.repos.Get(ctx, "acme", name)
		fmt.Fprintf(&b, "repo acme/%s: %v %+v\n", name, ok, deref(r))
	}
	for _, id := range []string{w.appID, "01NOSUCHREPO0000000000000"} {
		r, ok := s.repos.ByID(ctx, id)
		fmt.Fprintf(&b, "repo id %s: %v %+v\n", id, ok, deref(r))
	}
	for _, id := range []int64{77, 88} {
		r, ok := s.repos.ByGitHubRepoID(ctx, id)
		fmt.Fprintf(&b, "github %d: %v %+v\n", id, ok, deref(r))
	}
	for _, ns := range []string{"acme", "alice", "beta"} {
		eff := s.resolver.Effective(ctx, ns)
		// GraceEnds to the minute: the fixture's deadline, not the clock.
		fmt.Fprintf(&b, "plan %s: %s %v %v %v\n", ns, eff.Tier, eff.InGrace, eff.GraceEnds.Truncate(time.Minute).Unix(), eff.TierUnknown)
	}
	return b.String()
}

func showUser(u *users.User) string {
	if u == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%+v", *u)
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// request is a new request's context.
func request() context.Context { return reqmemo.With(context.Background()) }

// writeCase is one write path to a cached table.
type writeCase struct {
	name string
	// write makes the write on ctx, through a store or raw SQL on q (the
	// write pool, or another process's pool).
	write func(t *testing.T, ctx context.Context, w *world, q execer)
	// same is false for a write the view cannot show (a table nothing
	// cached reads).
	same bool
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func raw(query string, args ...func(*world) any) func(*testing.T, context.Context, *world, execer) {
	return func(t *testing.T, ctx context.Context, w *world, q execer) {
		t.Helper()
		vals := make([]any, len(args))
		for i, a := range args {
			vals[i] = a(w)
		}
		if _, err := q.ExecContext(ctx, query, vals...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
}

// bobPasskey is a passkey identity of bob's.
func bobPasskey(w *world, subject string) users.Identity {
	return users.Identity{UserULID: w.bob, Method: users.MethodPasskey, Provider: "gitstack.example", Subject: subject}
}

func bob(w *world) any   { return w.bob }
func carol(w *world) any { return w.carol }

// writeCases are every write method of the stores the cache covers, by
// name ("<Type>.<Method>"), and raw statements that go round them,
// including the revokes: a grant removed, a membership removed, a user
// disabled, a repo made private, a plan downgraded.
var writeCases = []writeCase{
	{name: "users.Store.Add", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.Add(ctx, users.User{ULID: newULID(t), Handle: "dave", CreatedAt: "t"}))
	}},
	{name: "users.Store.Update", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		u, _ := w.plain.users.ByULID(ctx, w.bob)
		u.DisplayName = "Bob Renamed"
		must(t, w.cached.users.Update(ctx, *u))
	}},
	{name: "users.Store.SetPostAsSelf", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.SetPostAsSelf(ctx, w.bob, true))
	}},
	{name: "users.Store.SetGitHubInstallations", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.SetGitHubInstallations(ctx, w.bob, []int64{4242}))
	}},
	{name: "users.Store.SetGitHubAppTokens", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.SetGitHubAppTokens(ctx, w.bob, users.GitHubAppTokens{AccessToken: "sealed"}))
	}},
	{name: "users.Store.Delete", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.Delete(ctx, w.carol))
	}},
	{name: "users.Store.RefreshGitHub", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, secondErr(w.plain.users.SetGitHubAccount(ctx, w.bob, users.GitHubAccount{ID: 4343, Login: "bob-gh"})))
		if _, err := w.cached.users.RefreshGitHub(ctx, users.GitHubProfile{ID: 4343, Login: "bob-renamed", DisplayName: "Bob Renamed"}); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "users.Store.Create", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.cached.users.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: 4242, Login: "erin"}, "", "")); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "users.Store.AddIdentity", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.AddIdentity(ctx, bobPasskey(w, "cred-1")))
	}},
	{name: "users.Store.RemoveIdentity", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.plain.users.AddIdentity(ctx, bobPasskey(w, "cred-1")))
		must(t, w.plain.users.AddIdentity(ctx, bobPasskey(w, "cred-2")))
		must(t, w.cached.users.RemoveIdentity(ctx, w.bob, users.MethodPasskey, "gitstack.example", "cred-1", nil))
	}},
	{name: "users.Store.TouchIdentity", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.plain.users.AddIdentity(ctx, bobPasskey(w, "cred-1")))
		must(t, w.cached.users.TouchIdentity(ctx, users.MethodPasskey, "gitstack.example", "cred-1"))
	}},
	{name: "users.Store.SetIdentityCredential", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.plain.users.AddIdentity(ctx, bobPasskey(w, "cred-1")))
		must(t, w.cached.users.SetIdentityCredential(ctx, w.bob, users.MethodPasskey, "gitstack.example", "cred-1", "{}"))
	}},
	{name: "users.Store.RenameIdentity", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.plain.users.AddIdentity(ctx, bobPasskey(w, "cred-1")))
		must(t, w.cached.users.RenameIdentity(ctx, w.bob, users.MethodPasskey, "gitstack.example", "cred-1", "Laptop"))
	}},
	{name: "users.Store.SetOIDCEmails", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.SetOIDCEmails(ctx, w.bob, "https://sso.example", []string{"bob@sso.example"}))
	}},
	{name: "users.Store.RewriteOIDCIssuer", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		_, err := w.cached.users.RewriteOIDCIssuer(ctx, "https://old-sso.example", "https://sso.example", false)
		must(t, err)
	}},
	{name: "users.Store.PruneOIDCEmails", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.plain.users.SetOIDCEmails(ctx, w.bob, "https://sso.example", []string{"bob@sso.example"}))
		_, err := w.cached.users.PruneOIDCEmails(ctx, "")
		must(t, err)
	}},
	{name: "users.Store.SetGitHubAccount", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, secondErr(w.cached.users.SetGitHubAccount(ctx, w.bob, users.GitHubAccount{ID: 4343, Login: "bob-gh"})))
	}},
	{name: "users.Store.LinkGitHub", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.cached.users.LinkGitHub(ctx, w.bob, users.GitHubAccount{ID: 4343, Login: "bob-gh"}); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "users.Store.SetGitHubEmails", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, secondErr(w.plain.users.SetGitHubAccount(ctx, w.bob, users.GitHubAccount{ID: 4343, Login: "bob-gh"})))
		must(t, w.cached.users.SetGitHubEmails(ctx, w.bob, 4343, "bob@github.example", []string{"bob@github.example"}))
	}},
	{name: "users.Store.SetChangelogSeenAt", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.SetChangelogSeenAt(ctx, w.bob, "2026-11-01T00:00:00Z"))
	}},
	{name: "users.Store.SetGitHubPRQueue", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.SetGitHubPRQueue(ctx, w.bob, users.PRQueueWhileRequested))
	}},
	{name: "users.Store.SetCommitIdentity", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.users.SetCommitIdentity(ctx, w.bob, "Bob B", "bob@users.noreply.gitstack.example"))
	}},
	{name: "users.Store.SetAccess", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		disabled := true
		_, err := w.cached.users.SetAccess(ctx, w.bob, users.AccessChange{Disabled: &disabled})
		must(t, err)
	}},
	{name: "registry.Store.Create", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.Create(ctx, registry.Repo{ID: newULID(t), Namespace: "acme", Name: "new", OwnerULID: w.alice, CreatedAt: "t"}))
	}},
	{name: "registry.Store.SetVisibility (revoke: a repo made private)", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.SetVisibility(ctx, "acme", "app", registry.VisibilityPrivate))
	}},
	{name: "registry.Store.SetGitHubLink", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.SetGitHubLink(ctx, "acme", "app", registry.GitHubLink{Owner: "acme", Repo: "app2", RepoID: 88}))
	}},
	{name: "registry.Store.SetGitHubMirrorStatus", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.SetGitHubMirrorStatus(ctx, "acme", "app", "refs/heads/main", "abc", "2026-11-01T00:00:00Z", ""))
	}},
	{name: "registry.Store.SetGitHubStats", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.SetGitHubStats(ctx, "acme", "app", 12, true, "2026-11-01T00:00:00Z"))
	}},
	{name: "registry.Store.SetTagline", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.SetTagline(ctx, "acme", "app", "Stacked reviews"))
	}},
	{name: "registry.Store.SetIcon", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.SetIcon(ctx, "acme", "app", []byte("png")))
	}},
	{name: "registry.Store.Rename", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.Rename(ctx, w.appID, "app-archive", "2026-12-02T00:00:00Z"))
	}},
	{name: "registry.Store.SetArchived", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.SetArchived(ctx, "acme", "app", "2026-12-02T00:00:00Z", w.alice))
	}},
	{name: "registry.Store.ReleaseTakenOver", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.cached.repos.ReleaseTakenOver(ctx, w.appID); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "registry.Store.SetGitHubMirrorRefStatus", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.SetGitHubMirrorRefStatus(ctx, "acme", "app", "refs/heads/main", "abc", "t", ""))
	}},
	{name: "registry.Store.DeleteGitHubMirrorRefStatus", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.DeleteGitHubMirrorRefStatus(ctx, "acme", "app", "refs/heads/main"))
	}},
	{name: "registry.Store.Delete", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.Delete(ctx, "acme", "app"))
	}},
	{name: "registry.Store.SetGrant", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.repos.SetGrant(ctx, "acme", "app", w.sam, registry.RoleWrite, w.alice))
	}},
	{name: "registry.Store.RemoveGrant (revoke: a grant removed)", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.cached.repos.RemoveGrant(ctx, "acme", "app", w.carol); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "registry.OrgMemberStore.Upsert", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.members.Upsert(ctx, registry.OrgMember{OrgHandle: "acme", UserULID: w.sam, Role: registry.OrgRoleMember, CreatedAt: "t"}))
	}},
	{name: "registry.OrgMemberStore.SeedOwner", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.orgs.Add(ctx, registry.OrgNamespace{Handle: "beta", CreatedByULID: w.sam, CreatedAt: "t"}))
		must(t, w.cached.members.SeedOwner(ctx, "beta", w.sam, "t"))
	}},
	{name: "registry.OrgMemberStore.Insert", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.cached.members.Insert(ctx, registry.OrgMember{OrgHandle: "acme", UserULID: w.carol, Role: registry.OrgRoleAdmin, CreatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "registry.OrgMemberStore.SetRoleGuarded", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.cached.members.SetRoleGuarded(ctx, "acme", w.bob, registry.OrgRoleAdmin, true); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "registry.OrgMemberStore.RemoveGuarded (revoke: a membership removed)", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.cached.members.RemoveGuarded(ctx, "acme", w.bob, true); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "registry.OrgMemberStore.Remove", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.members.Remove(ctx, "acme", w.bob))
	}},
	{name: "registry.OrgMemberStore.RemoveGitHubSourced", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		// bob's row came in through Upsert, the GitHub sync's write.
		if removed, err := w.cached.members.RemoveGitHubSourced(ctx, "acme", w.bob); err != nil || !removed {
			t.Fatalf("RemoveGitHubSourced = %v, %v; want true", removed, err)
		}
	}},
	{name: "registry.OrgNamespaceStore.Add", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.orgs.Add(ctx, registry.OrgNamespace{Handle: "beta", CreatedByULID: w.sam, CreatedAt: "t"}))
	}},
	{name: "registry.OrgNamespaceStore.Delete", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.orgs.Delete(ctx, "acme"))
	}},
	{name: "registry.OrgNamespaceStore.SetGitHubOwner", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.cached.orgs.SetGitHubOwner(ctx, "acme", "acme-inc", 99))
	}},
	{name: "registry.OrgNamespaceStore.FillGitHubProfile (the Postgres store's)", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		// The import listing finds it by asserting it on the store it holds.
		f, ok := w.cached.orgs.(interface {
			FillGitHubProfile(context.Context, string, string, int64) (bool, error)
		})
		if !ok {
			t.Fatal("the cached org store hides FillGitHubProfile")
		}
		if _, err := f.FillGitHubProfile(ctx, "acme", "https://avatars/acme", 99); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "plans.Store.Set (revoke: a plan downgraded)", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.plansStore.Set(ctx, "acme", plans.TierFree))
	}},
	{name: "plans.Store.SetManaged", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.plansStore.SetManaged(ctx, "alice", plans.TierMax, plans.ManagedManual))
	}},
	{name: "plans.Store.ClearManual", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		// A manual row over acme's, cached, then cleared: acme reads free.
		must(t, w.plansStore.Set(ctx, "acme", plans.TierMax))
		w.view(request(), w.cached)
		if _, err := w.plansStore.ClearManual(ctx, "acme"); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "billing.Store.UpsertCustomer", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.billing.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_2", CreatedByULID: w.alice}))
	}},
	{name: "billing.Store.UpsertSubscription", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.billing.UpsertSubscription(ctx, billing.Subscription{ID: "sub_2", Namespace: "acme", Status: "active", PriceID: "p", Quantity: 1, CustomerID: "cus_1"}))
	}},
	{name: "billing.Store.UpdateSubscriptionQuantity", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.billing.UpdateSubscriptionQuantity(ctx, "sub_1", 5, time.Now()))
	}},
	{name: "billing.Store.SetGrace", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		// A second failing subscription, cached as paid up, then in grace
		// past the first's deadline.
		must(t, w.billing.UpsertSubscription(ctx, billing.Subscription{ID: "sub_3", Namespace: "acme", Status: "past_due", PriceID: "p", Quantity: 1, CustomerID: "cus_1"}))
		w.view(request(), w.cached)
		must(t, w.billing.SetGrace(ctx, "sub_3", time.Now().Add(100*time.Hour)))
	}},
	{name: "billing.Store.ClearGrace", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.billing.ClearGrace(ctx, "sub_1"))
	}},
	{name: "billing.Store.DeleteSubscription", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.billing.DeleteSubscription(ctx, "sub_1"))
	}},
	{name: "billing.Store.ForgetNamespace", write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		must(t, w.billing.ForgetNamespace(ctx, "acme"))
	}},
	// Writes to billing tables no cached lookup reads.
	{name: "billing.Store.StartTrial", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.billing.StartTrial(ctx, "acme", time.Now()); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "billing.Store.InsertEvent", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.billing.InsertEvent(ctx, "evt_1", "invoice.paid", []byte("{}"), time.Now()); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "billing.Store.MarkEventProcessed", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.billing.InsertEvent(ctx, "evt_1", "invoice.paid", []byte("{}"), time.Now()); err != nil {
			t.Fatal(err)
		}
		must(t, w.billing.MarkEventProcessed(ctx, "evt_1", time.Now(), ""))
	}},
	{name: "billing.Store.SwapCheckoutSession", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.billing.SwapCheckoutSession(ctx, "acme", "cs_1"); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "billing.Store.RestoreCheckoutSession", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.billing.SwapCheckoutSession(ctx, "acme", "cs_2"); err != nil {
			t.Fatal(err)
		}
		must(t, w.billing.RestoreCheckoutSession(ctx, "acme", "cs_2", "cs_1"))
	}},
	{name: "billing.Store.ClearCheckoutSession", same: true, write: func(t *testing.T, ctx context.Context, w *world, _ execer) {
		if _, err := w.billing.SwapCheckoutSession(ctx, "acme", "cs_1"); err != nil {
			t.Fatal(err)
		}
		must(t, w.billing.ClearCheckoutSession(ctx, "acme", "cs_1"))
	}},

	// Raw statements, which no store decorator sees.
	{name: "raw: a user disabled", write: raw(`UPDATE users SET disabled = true WHERE ulid = $1`, bob)},
	{name: "raw: a grant removed", write: raw(`DELETE FROM repo_grants WHERE user_ulid = $1`, carol)},
	{name: "raw: a repo made private", write: raw(`UPDATE repos SET visibility = 'private'`)},
	{name: "raw: a repo renamed", write: raw(`UPDATE repos SET name = 'new' WHERE name = 'app'`)},
	{name: "raw: a taken-over name released", write: raw(`DELETE FROM repo_redirects`)},
	{name: "raw: a membership removed", write: raw(`DELETE FROM org_members WHERE user_ulid = $1`, bob)},
	{name: "raw: an org renamed", write: raw(`UPDATE org_namespaces SET display_name = 'Acme Inc'`)},
	{name: "raw: a plan downgraded", write: raw(`UPDATE account_plans SET tier = 'free' WHERE namespace = 'acme'`)},
	{name: "raw: a customer replaced", write: raw(`UPDATE billing_customers SET stripe_customer_id = 'cus_other'`)},
	{name: "raw: a grace ended", write: raw(`UPDATE billing_subscriptions SET grace_until = '2020-01-01T00:00:00Z'`)},
	{name: "raw: a WITH that writes", write: raw(`WITH x AS (SELECT 1) UPDATE users SET display_name = 'W' WHERE ulid = $1`, bob)},
	{name: "raw: two statements", write: raw(`UPDATE devices SET name = 'x'; UPDATE users SET display_name = 'Two' WHERE handle = 'bob'`)},
	{name: "raw: a transaction", write: func(t *testing.T, ctx context.Context, w *world, q execer) {
		if _, ok := q.(*sql.DB); !ok {
			t.Fatal("not a pool")
		}
		must(t, db.Tx(ctx, q.(*sql.DB), func(tq *db.Queries) error {
			if err := tq.DeleteOrgMember(ctx, db.DeleteOrgMemberParams{OrgHandle: "acme", UserULID: w.bob}); err != nil {
				return err
			}
			_, err := tq.SetUserChangelogSeenAt(ctx, db.SetUserChangelogSeenAtParams{ChangelogSeenAt: "x", ULID: w.alice})
			return err
		}))
	}},
}

// TestEveryWriteInvalidates makes each write path's write and then reads
// every cached lookup in a new request: it must be what the database
// holds, with the cache warm before the write so a stale value would show.
// Each runs three ways: on a new request after the write; inside the
// request that wrote (the request memo and the cache both cleared); and as
// another process's write on a pool of its own on the database, which only
// the listener tells the cache of, once its notice arrives.
func TestEveryWriteInvalidates(t *testing.T) {
	for _, c := range writeCases {
		for _, how := range []string{"next request", "same request", "another process"} {
			t.Run(c.name+"/"+how, func(t *testing.T) {
				w := newWorld(t)
				before := w.view(request(), w.cached)
				if plain := w.view(context.Background(), w.plain); before != plain {
					t.Fatalf("the cached view differs before any write:\n%s", diffLines(plain, before))
				}
				var q execer = w.write
				ctx := request()
				switch how {
				case "same request":
					w.view(ctx, w.cached) // the request's memo is warm too
				case "another process":
					if !strings.HasPrefix(c.name, "raw:") {
						t.Skip("store writes run in this process")
					}
					q = openOther(t, w)
				}
				c.write(t, ctx, w, q)
				if how != "same request" {
					ctx = request()
				}
				want := w.view(context.Background(), w.plain)
				got := w.view(ctx, w.cached)
				// Another process's write reaches the cache as a notice,
				// just after it commits: a request is served the write
				// once the notice has arrived.
				for deadline := time.Now().Add(10 * time.Second); how == "another process" && got != want && time.Now().Before(deadline); {
					time.Sleep(10 * time.Millisecond)
					got = w.view(request(), w.cached)
				}
				if got != want {
					t.Fatalf("after the write, the cache serves:\n%s", diffLines(want, got))
				}
				if !c.same && want == before {
					t.Fatalf("the write changed nothing the view shows; make it, or mark the case same")
				}
				if c.same && want != before {
					t.Fatalf("the write changed the view; it is not a same case:\n%s", diffLines(before, want))
				}
			})
		}
	}
}

// diffLines lists the lines of want and got that differ.
func diffLines(want, got string) string {
	wl, gl := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	for i := range max(len(wl), len(gl)) {
		var a, g string
		if i < len(wl) {
			a = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if a != g {
			fmt.Fprintf(&b, "- %s\n+ %s\n", a, g)
		}
	}
	return b.String()
}

// TestWriteCasesCoverEveryWrite sorts every method of the stores the cache
// covers into cached reads, reads that pass through, and writes, and holds
// writeCases to the writes: a write method added to one of them fails here
// until it has a case. The cache needs no code for a write (the database
// reports it), but the case proves that.
func TestWriteCasesCoverEveryWrite(t *testing.T) {
	for _, s := range []struct {
		name string
		typ  reflect.Type
		// otherWrites write only tables no cached lookup reads.
		cached, reads, writes, otherWrites []string
	}{
		{"users.Store", reflect.TypeFor[users.Store](),
			[]string{"ByULID", "ByULIDs", "ByHandle"},
			[]string{"ByEmail", "ByGitHubID", "ByIdentity", "Identities", "All", "Emails", "EmailHeldByOthers"},
			[]string{"Add", "Update", "Delete", "Create", "RefreshGitHub", "SetGitHubAccount", "LinkGitHub", "SetGitHubEmails", "SetChangelogSeenAt", "SetGitHubPRQueue", "SetCommitIdentity", "SetAccess",
				"SetPostAsSelf", "SetGitHubInstallations", "SetGitHubAppTokens"},
			// The identities and the providers' emails, which no cached
			// lookup reads.
			[]string{"AddIdentity", "RemoveIdentity", "TouchIdentity", "SetIdentityCredential", "RenameIdentity",
				"SetOIDCEmails", "PruneOIDCEmails", "RewriteOIDCIssuer"}},
		{"registry.Store", reflect.TypeFor[registry.Store](),
			[]string{"Get", "ByGitHubRepoID", "ByID"},
			// Icon reads repo_icons and the redirect reads repo_redirects,
			// which no cached lookup reads; ByIDs is fresh by design (an
			// event stream's access recheck).
			[]string{"List", "ListChecked", "ListByNamespace", "ListGitHubMirrorRefStatus", "Icon", "Redirect", "TakenOver", "ByIDs"},
			[]string{"Create", "SetVisibility", "SetGitHubLink", "SetGitHubMirrorStatus", "SetGitHubStats",
				"Delete", "SetGrant", "RemoveGrant", "SetTagline", "SetIcon", "Rename", "SetArchived", "ReleaseTakenOver"},
			[]string{"SetGitHubMirrorRefStatus", "DeleteGitHubMirrorRefStatus"}},
		{"registry.OrgMemberStore", reflect.TypeFor[registry.OrgMemberStore](),
			[]string{"MembershipsFor", "ListByOrg", "ListByOrgChecked"},
			[]string{"Get", "RemovalOnRecord", "OrgHandlesFor", "CountByOrg", "CountOwners", "GitHubSourced"},
			[]string{"Upsert", "SeedOwner", "Insert", "SetRoleGuarded", "RemoveGuarded", "Remove", "RemoveGitHubSourced"}, nil},
		{"registry.OrgNamespaceStore", reflect.TypeFor[registry.OrgNamespaceStore](),
			[]string{"ByHandle"}, []string{"All"}, []string{"Add", "Delete", "SetGitHubOwner"}, nil},
		// The Postgres store has one write more, which the GitHub import
		// listing asserts for.
		{"registry.OrgNamespaceStore", reflect.TypeFor[*registry.OrgNamespacePostgresStore](),
			[]string{"ByHandle"}, []string{"All"}, []string{"Add", "Delete", "FillGitHubProfile", "SetGitHubOwner"}, nil},
		// The plan resolution's sources: their reads are the resolver's,
		// cached whole as Effective.
		{"plans.Store", reflect.TypeFor[*plans.Store](),
			nil, []string{"Tier", "ResolveOwner", "Info", "All"}, []string{"Set", "SetManaged", "ClearManual"}, nil},
		{"billing.Store", reflect.TypeFor[*billing.Store](),
			nil,
			[]string{"CustomerByNamespace", "CustomerByStripeID", "SubscriptionByNamespace", "Subscription", "ListSubscriptions",
				"SubscriptionsByNamespace", "PlanState", "GraceExpired", "InGrace", "EventProcessed", "RecentEvents", "NamespaceTier", "CheckoutSession",
				"TrialStart"},
			[]string{"UpsertCustomer", "UpsertSubscription", "UpdateSubscriptionQuantity", "SetGrace", "ClearGrace",
				"DeleteSubscription", "ForgetNamespace"},
			// Billing events, checkout sessions and the trial clock, which
			// the resolver reads on every check rather than caching.
			[]string{"InsertEvent", "MarkEventProcessed", "SwapCheckoutSession", "RestoreCheckoutSession", "ClearCheckoutSession",
				"StartTrial"}},
	} {
		var got []string
		for i := range s.typ.NumMethod() {
			got = append(got, s.typ.Method(i).Name)
		}
		want := slices.Concat(s.cached, s.reads, s.writes, s.otherWrites)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s's methods = %v; the test sorts %v", s.name, got, want)
		}
		for _, m := range slices.Concat(s.writes, s.otherWrites) {
			name := s.name + "." + m
			if !slices.ContainsFunc(writeCases, func(c writeCase) bool {
				return c.name == name || strings.HasPrefix(c.name, name+" ")
			}) {
				t.Errorf("%s has no case in writeCases", name)
			}
		}
	}
}
