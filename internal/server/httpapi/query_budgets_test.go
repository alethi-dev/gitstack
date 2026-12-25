package httpapi

import (
	"context"
	"database/sql"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/entitycache/entitycachetest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/tally"
	"github.com/alethi-dev/gitstack/internal/tally/tallytest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// lookupWiring is how the fixture's stores read the app lookups.
type lookupWiring int

const (
	// plainLookups read the database every time.
	plainLookups lookupWiring = iota
	// memoLookups are memoized per request (reqmemo).
	memoLookups
	// cachedLookups are memoized per request and kept across requests in
	// the cache of app entities (entitycache), as the serve node wires
	// them.
	cachedLookups
)

func (w lookupWiring) String() string {
	return [...]string{"plain", "memo", "memo and cache"}[w]
}

// queryCountFixture is an org repo, acme/app, on a server wired as the
// serve node wires it: the JSON API and the pages, over the users, repo,
// org member and org namespace stores, the plan store and the billing
// resolver on one database, read as wiring says (cachedLookups is
// production's). acme's members are alice (owner, with a browser
// session), bob and eve; bob has a one-commit review open that eve
// approved.
type queryCountFixture struct {
	srv     *Server
	handler http.Handler
	db      *sql.DB
}

func newQueryCountFixture(t *testing.T, wiring lookupWiring) *queryCountFixture {
	t.Helper()
	sqlDB := dbtest.Open(t)
	alice, bob, eve, admin := aliceUser(), bobUser(), eveUser(), adminUser()
	all := []users.User{alice, bob, eve, admin}
	var us users.Store = users.NewPostgresStore(sqlDB)
	for _, u := range all {
		if err := us.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	var reg registry.Store = registry.NewPostgresStore(sqlDB)
	var members registry.OrgMemberStore = registry.NewOrgMemberPostgresStore(sqlDB)
	var orgNS registry.OrgNamespaceStore = registry.NewOrgNamespacePostgresStore(sqlDB)
	planStore := plans.New(sqlDB)
	billingStore := billing.NewStore(sqlDB)
	resolver := billing.NewResolver(billingStore, true)
	if wiring == cachedLookups {
		cache := entitycachetest.Start(t, sqlDB)
		us, reg, members = users.Cached(us, cache), registry.Cached(reg, cache), registry.CachedOrgMembers(members, cache)
		orgNS, resolver = registry.CachedOrgNamespaces(orgNS, cache), resolver.Cached(cache)
	}
	if wiring != plainLookups {
		us, reg, members = users.Memoized(us), registry.Memoized(reg), registry.MemoizedOrgMembers(members)
		resolver = resolver.Memoized()
	}

	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t)}
	sess := sessions.NewStore(nil)
	sess.Put(context.Background(), aliceSession, sessions.Session{UserULID: alice.ULID, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	sess.Put(context.Background(), adminSession, sessions.Session{UserULID: admin.ULID, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	bus := events.New()
	devs := seedDevicesForUsers(t, all, sqlDB)
	srv, err := New(cfg, "test-token", us, reg, sess, devs, bus)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithAdminDB(sqlDB)
	wireTestSizes(srv, sqlDB)
	srv.WithOrgNamespaces(orgNS)
	srv.WithOrgMembers(members)
	srv.WithPlans(planStore)
	srv.WithBillingResolver(resolver)
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Users: us, Repos: reg, RepoRoot: cfg.RepoRoot, Sessions: sess, Bus: bus, Devices: devs,
		Feedback:                feedback.NewPostgresStore(sqlDB),
		OrgNamespaces:           orgNS,
		OrgMembers:              members,
		Plans:                   planStore,
		ReviewAggregate:         srv.LiveReviewAggregate,
		NamespaceReadOnlyReason: srv.NamespaceReadOnlyReasonFunc(),
		NamespaceStorage:        srv.NamespaceStorage,
		NamespaceCounts:         srv.NamespaceCounts,
		InstallServerErrorPage:  srv.WithServerErrorPage,
		// The admin health snapshot's providers, as the serve node wires
		// them. With no job runner the snapshot loads once here, outside
		// any request: pages only read it.
		AdminStatus:   srv.AdminHealthStatus,
		AdminActivity: srv.AdminActivity,
		AdminSignup:   srv.AdminSignupCapacityFacts,
	}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := orgNS.Add(ctx, registry.OrgNamespace{Handle: "acme", CreatedByULID: alice.ULID, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	for ulid, role := range map[string]string{
		alice.ULID: registry.OrgRoleOwner, bob.ULID: registry.OrgRoleMember, eve.ULID: registry.OrgRoleMember,
	} {
		if err := members.Upsert(ctx, registry.OrgMember{OrgHandle: "acme", UserULID: ulid, Role: role, CreatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	mustCreateBareRepo(t, cfg.RepoRoot, "acme", "app")
	if err := reg.Create(ctx, registry.Repo{ID: repotest.ID("acme", "app"), Namespace: "acme", Name: "app",
		OwnerULID: alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	bare := registeredBare(t, srv, "acme", "app")
	base := commitFile(t, bare, "", "base.txt", "base\n")
	base = commitGitstackFile(t, bare, base, "policy.star", star("lgtms(1)"))
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFile(t, bare, base, "change.txt", "change\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	r.Repo = "acme/app"
	r.AuthorULID = bob.ULID
	r.ReviewerULIDs = []string{eve.ULID}
	if _, err := storetest.SaveReview(ctx, bare, r, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, bare, "refs/heads/feat", tip)
	seedLGTM(t, bare, "R1", eve.ULID)
	// The repo goes into the test's truth now, before any counted
	// request, as a server's repos are there before anyone reads them:
	// the copy stands in for the pushes that made it.
	if err := repolock.Exists(ctx, repolock.Repo{ID: repotest.ID("acme", "app"), Bare: bare}); err != nil {
		t.Fatal(err)
	}
	return &queryCountFixture{srv: srv, handler: srv.Handler(), db: sqlDB}
}

// The repeats the core flows still make, accepted for now. These lists
// may only shrink; NoRepeats fails on an entry that no longer happens.
// The review data repeats (a review read reloading its record for the
// tip, a land's plan loading each record again) went with fix 3.
var (
	// The org namespace read is not memoized: with the entity cache off,
	// the top bar reads the org twice for a viewer who is no member of it.
	// The cache takes it (keeping query counts down, part 2).
	adminPageRepeatsUncached = []tallytest.Known{{Name: "pg.GetOrgNamespaceByHandle",
		Site: "navNamespaceAvatars", Why: "the nav reads the org twice for a non-member (the entity cache takes it)"}}
)

// aliceSession and adminSession are browser sessions, for the pages: alice
// and a site admin, who is no member of acme, and whose pages carry the
// admin health snapshot.
const (
	aliceSession = "alice-session"
	adminSession = "admin-session"
)

// do serves one request and returns its status and the Postgres round
// trips it made, the app tables' and review data's, counted as the request
// span counts them (gs.pg.count). auth is a bearer
// token, or a session the request sends as its cookie, as a page load
// does. With strict, a query the request ran twice with the same
// arguments fails t, naming both call sites, unless it is one of known
// (tallytest.NoRepeats).
func (f *queryCountFixture) do(t *testing.T, strict bool, method, path, auth string, known []tallytest.Known) (status int, queries int64) {
	t.Helper()
	ctx, totals := tally.With(context.Background())
	if strict {
		ctx, totals = tallytest.Strict(context.Background())
	}
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(`{}`))
	switch auth {
	case aliceSession, adminSession:
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: auth})
	default:
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if strict {
		tallytest.NoRepeats(t, method+" "+path, totals, known...)
	}
	return rec.Code, totals.Count(tally.Postgres)
}

// budgetStep is one counted request of the core flows and its budgets.
type budgetStep struct {
	name         string
	method, path string
	auth         string
	// budget holds the request with the lookups memoized per request only
	// (GITSTACK_ENTITY_CACHE=off); cached, with the entity cache under the
	// memo, as production runs.
	budget, cached int64
	known          []tallytest.Known
	// uncachedKnown are repeats accepted only without the entity cache.
	uncachedKnown []tallytest.Known
}

// coreFlows are the requests the budgets cover, in the order they run:
// the review read twice (the first misses the process's review caches,
// the second is the steady state), the review page as alice's browser and
// a site admin's load it, the repo home, the same three again with every
// cache warm, then the land. The admin's page shows that the admin health
// snapshot costs a page nothing (fix 2). The push's budgets are the hooks'
// (hooks/socket, TestQueryBudgetsPush).
//
// With the entity cache, the lookups a request's cache serves cost
// nothing, and the cache hears of writes from elsewhere through the
// database's notices, so no request reads anything for it; the warm steps
// are a request whose every lookup it serves. The first review read is the
// process's first request, so the cache is cold too: it costs the memo's
// count.
//
// THE BUDGETS MAY ONLY GO DOWN. Each is the count measured once the
// per-request memo was in, lowered with the batched reads of fixes 3 to 7,
// then with the entity cache (docs/design/2026-10-24-storage-performance.md,
// fixes 1 and 2, fixes 3 to 7 and the entity cache as built), then by one
// with the cache when the app tables moved to Postgres and its version read
// went (docs/design/2026-10-30-app-tables-to-postgres.md). They were raised
// once, on 2026-11-16, when the test moved from the volume to the storage
// core (Joel's one-time re-baseline): each rise is the truth's own reads
// and writes of the repo's refs in Postgres, noted on its step and in
// docs/design/2026-10-24-storage-performance.md ("The query budgets on the
// core"). A change that needs one higher comes with a note in that design
// saying why: the ready line's reads (2026-12-05, "The ready line's
// queries") are the one so far.
var coreFlows = []budgetStep{
	// +5: the first read fills the repo's cache, one snapshot of the
	// truth (begin, repo_state, repo_packs, repo_refs, rollback).
	// +1 on each read and page from 2026-12-05: the stack's ready line
	// (stack_ready_lines), which says whether the review is ready.
	{"review read, first", http.MethodGet, "/api/v1/repos/acme/app/reviews/R1", aliceToken, 20, 20, nil, nil},
	// +1 on each read and page: the request's check that the cache is
	// current (one repo_state read).
	{"review read", http.MethodGet, "/api/v1/repos/acme/app/reviews/R1", aliceToken, 12, 7, nil, nil},
	{"review page", http.MethodGet, "/acme/app/reviews/R1", aliceSession, 15, 10, nil, nil},
	{"review page, admin", http.MethodGet, "/acme/app/reviews/R1", adminSession, 19, 12, nil, adminPageRepeatsUncached},
	// The repo home's +1 is the repo's ready lines, one read for every
	// stack it lists. Another +1 without the entity cache, since the gate
	// keys of policy.toml retired (2026-12-05): its one-LGTM rule is a
	// policy.star now, whose input names the review's people, read in one
	// query.
	{"repo home", http.MethodGet, "/acme/app", aliceSession, 19, 11, nil, nil},
	{"review read, warm", http.MethodGet, "/api/v1/repos/acme/app/reviews/R1", aliceToken, 12, 7, nil, nil},
	{"review page, warm", http.MethodGet, "/acme/app/reviews/R1", aliceSession, 15, 8, nil, nil},
	{"repo home, warm", http.MethodGet, "/acme/app", aliceSession, 16, 8, nil, nil},
	// +7: the write lease taken and given back, the pack's upload record,
	// and the ref commit (begin and fence, the refs' current values, the
	// writes, commit). +2 from 2026-12-05: the land request raises the
	// stack's ready line to what it lands (the line's read, its write).
	{"land", http.MethodPost, "/api/v1/repos/acme/app/reviews/R1/land", bobToken, 31, 27, nil, nil},
}

// runCoreFlows serves coreFlows on a new fixture and returns each one's
// total queries. Without plainLookups it runs strict.
func runCoreFlows(t *testing.T, wiring lookupWiring) []int64 {
	t.Helper()
	f := newQueryCountFixture(t, wiring)
	out := make([]int64, len(coreFlows))
	for i, step := range coreFlows {
		known := step.known
		if wiring != cachedLookups {
			known = append(slices.Clone(known), step.uncachedKnown...)
		}
		status, n := f.do(t, wiring != plainLookups, step.method, step.path, step.auth, known)
		if status != http.StatusOK {
			t.Fatalf("%s = %d; want 200", step.name, status)
		}
		out[i] = n
		t.Logf("%s, %s: %d queries", wiring, step.name, n)
	}
	return out
}

// TestQueryBudgets holds the core flows to their query budgets, with the
// lookups memoized and with the entity cache under the memo, and runs them
// strict: a query a request repeats with the same arguments fails it
// unless the step accepts it. The same flows with neither are logged
// beside them, for the design's before and after.
func TestQueryBudgets(t *testing.T) {
	t.Parallel()
	plain := runCoreFlows(t, plainLookups)
	memo := runCoreFlows(t, memoLookups)
	cached := runCoreFlows(t, cachedLookups)
	for i, step := range coreFlows {
		if memo[i] > step.budget {
			t.Errorf("%s, memo only: %d queries; the budget is %d", step.name, memo[i], step.budget)
		}
		if cached[i] > step.cached {
			t.Errorf("%s, memo and cache: %d queries; the budget is %d", step.name, cached[i], step.cached)
		}
		if memo[i] > plain[i] {
			t.Errorf("%s: %d queries memoized, %d without", step.name, memo[i], plain[i])
		}
		// The cache takes the lookups it serves and adds no read.
		if cached[i] > memo[i] {
			t.Errorf("%s: %d queries with the cache, %d memoized only", step.name, cached[i], memo[i])
		}
	}
}

// TestEntityCacheRevokes: with every lookup a request makes kept warm in
// the entity cache, a revoke made round the stores holds from the next
// request: a membership removed, then a user disabled.
func TestEntityCacheRevokes(t *testing.T) {
	t.Parallel()
	f := newQueryCountFixture(t, cachedLookups)
	read := func(token string) int {
		t.Helper()
		status, _ := f.do(t, false, http.MethodGet, "/api/v1/repos/acme/app/reviews/R1", token, nil)
		return status
	}
	for range 2 {
		if got := read(eveToken); got != http.StatusOK {
			t.Fatalf("eve's read = %d; want 200", got)
		}
	}
	if _, err := f.db.Exec(`DELETE FROM org_members WHERE user_ulid = (SELECT ulid FROM users WHERE handle = 'eve')`); err != nil {
		t.Fatal(err)
	}
	if got := read(eveToken); got == http.StatusOK {
		t.Fatal("eve read acme's private repo after leaving acme")
	}

	if got := read(aliceToken); got != http.StatusOK {
		t.Fatalf("alice's read = %d; want 200", got)
	}
	if _, err := f.db.Exec(`UPDATE users SET disabled = true WHERE handle = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if got := read(aliceToken); got == http.StatusOK {
		t.Fatal("alice read the review after she was disabled")
	}
}
