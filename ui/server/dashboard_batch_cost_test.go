package server_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	requesttally "github.com/alethi-dev/gitstack/internal/tally"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// These tests pin that the dashboard and the review queue count cost a
// fixed number of queries however many repos the viewer works in and
// however many members their org has
// (docs/design/2026-10-24-storage-performance.md, The retake with app
// queries counted, fix 4): the repos' open records, descriptions, LGTMs
// and checks, the users they name and the org's members are each read
// once for every repo.

// dashboardBatchEnv is k GitHub-linked repos in org acme, each
// reviewfixture.BuildMany(1), served to their owner, with members more
// members in the org.
type dashboardBatchEnv struct {
	router chi.Router
	sid    string
}

func newDashboardBatchEnv(t *testing.T, prefix string, k, members int) *dashboardBatchEnv {
	t.Helper()
	router, _, opts := testutil.NewTestServerWithDB(t, func(o *server.Options, db *sql.DB) {
		o.Issues = githubinbound.NewPostgresStore(db)
		// The repo table's base branch checks, and the lands behind the
		// tips with none, are read too.
		o.Checks = checks.NewStore(db)
	})
	ctx := context.Background()
	for ulid, handle := range map[string]string{
		reviewfixture.Owner:    reviewfixture.OwnerHandle,
		reviewfixture.Writer:   reviewfixture.WriterHandle,
		reviewfixture.Reviewer: reviewfixture.ReviewerHandle,
	} {
		if err := opts.Users.Add(ctx, users.User{ULID: ulid, Handle: handle, DisplayName: strings.ToUpper(handle), CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := opts.OrgNamespaces.Add(ctx, registry.OrgNamespace{Handle: reviewfixture.Namespace, GitHubOwner: reviewfixture.Namespace,
		CreatedByULID: reviewfixture.Owner, CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	add := func(ulid, role string) {
		t.Helper()
		if err := opts.OrgMembers.Upsert(ctx, registry.OrgMember{OrgHandle: reviewfixture.Namespace, UserULID: ulid,
			Role: role, CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	add(reviewfixture.Owner, registry.OrgRoleOwner)
	for i := range members {
		ulid := fmt.Sprintf("01HX00000000000000000M%04d", i)
		if err := opts.Users.Add(ctx, users.User{ULID: ulid, Handle: fmt.Sprintf("%smember%d", prefix, i), CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		add(ulid, registry.OrgRoleMember)
	}
	for i := range k {
		fx := reviewfixture.BuildMany(t, opts.RepoRoot, fmt.Sprintf("%s%d", prefix, i), 1)
		fx.Rec.GitHubLink = registry.GitHubLink{Owner: reviewfixture.Namespace, Repo: fx.Rec.Name, InstallationID: 1}
		if err := opts.Repos.Create(ctx, fx.Rec); err != nil {
			t.Fatal(err)
		}
		// Copied into the test's core now, so a count holds the request's
		// own queries.
		fixtures.Settle(t, fx.Rec.ID, fx.Bare)
	}
	sid := "dashboard-batch-" + prefix
	opts.Sessions.Put(ctx, sid, sessions.Session{UserULID: reviewfixture.Owner, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	return &dashboardBatchEnv{router: router, sid: sid}
}

// count serves path to the owner and returns its queries on the app tables
// and on review data's (every Postgres round trip but review data's
// statements is the app's, the storage core's checks of its caches
// included). The request carries a request memo, as every page's does in
// production (httpapi's telemetryMW starts it): the reads of one request
// share the core's check of each repo's cache.
func (e *dashboardBatchEnv) count(t *testing.T, path string) (app, pg int) {
	app, pg, _ = e.countBody(t, path)
	return app, pg
}

// countBody is count, also returning the response's size in bytes.
func (e *dashboardBatchEnv) countBody(t *testing.T, path string) (app, pg, size int) {
	t.Helper()
	ctx, totals := requesttally.With(reqmemo.With(context.Background()))
	ctx, queries := reviewdbtest.CountQueries(ctx)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: e.sid})
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d\n%s", path, rec.Code, rec.Body.String())
	}
	q := queries()
	if testing.Verbose() {
		for _, l := range q {
			t.Logf("  %s: %.140s", path, l)
		}
	}
	return int(totals.Count(requesttally.Postgres)) - len(q), len(q), rec.Body.Len()
}

// TestDashboardQueriesPerRepo loads the queue count and the dashboard over
// 2 repos and an org of 2, and over 6 repos and an org of 6: the same
// queries either way, cold (facts computed) and warm, on the storage core,
// whose check that each repo's cache is current is one read for all of
// them (repolock.Prime).
func TestDashboardQueriesPerRepo(t *testing.T) {
	t.Parallel()
	small := newDashboardBatchEnv(t, "few", 2, 1)
	large := newDashboardBatchEnv(t, "many", 6, 5)
	for _, path := range []string{"/-/nav/queue/count", "/" + reviewfixture.OwnerHandle} {
		for _, pass := range []string{"cold", "warm"} {
			s1, p1 := small.count(t, path)
			s2, p2 := large.count(t, path)
			t.Logf("%s (%s): %d app + %d review data over 2 repos, %d + %d over 6", path, pass, s1, p1, s2, p2)
			if s1 != s2 || p1 != p2 {
				t.Errorf("%s (%s): %d app + %d review data over 2 repos, %d + %d over 6; want the same", path, pass, s1, p1, s2, p2)
			}
		}
	}
}

// rowsPath is the live row fragment naming the owner's stack in each of k
// repos made by newDashboardBatchEnv(prefix, k), the rows the Reviews page
// shows them.
func rowsPath(prefix string, k int) string {
	var keys []string
	for i := range k {
		keys = append(keys, fmt.Sprintf("s=%s/%s%d:stack", reviewfixture.Namespace, prefix, i))
	}
	return "/-/dashboard/review-rows?filter=open&" + strings.Join(keys, "&")
}

// TestDashboardReviewRowsQueries pins the live row fragment's cost: the
// same queries for the rows of 2 repos as for 6, cold and warm, and fewer
// than the Reviews page it redraws rows of, which also reads every repo's
// table, landings and the like.
func TestDashboardReviewRowsQueries(t *testing.T) {
	t.Parallel()
	small := newDashboardBatchEnv(t, "rfew", 2, 1)
	large := newDashboardBatchEnv(t, "rmany", 6, 5)
	for _, pass := range []string{"cold", "warm"} {
		s1, p1 := small.count(t, rowsPath("rfew", 2))
		s2, p2 := large.count(t, rowsPath("rmany", 6))
		t.Logf("rows (%s): %d app + %d review data over 2 repos, %d + %d over 6", pass, s1, p1, s2, p2)
		if s1 != s2 || p1 != p2 {
			t.Errorf("rows (%s): %d app + %d review data over 2 repos, %d + %d over 6; want the same", pass, s1, p1, s2, p2)
		}
	}
	pageApp, pagePG := large.count(t, "/"+reviewfixture.OwnerHandle+"?view=reviews&filter=open")
	rowsApp, rowsPG := large.count(t, rowsPath("rmany", 6))
	t.Logf("warm: the Reviews page %d app + %d review data, its rows %d + %d", pageApp, pagePG, rowsApp, rowsPG)
	if rowsApp+rowsPG >= pageApp+pagePG {
		t.Errorf("rows cost %d queries, the page %d; want fewer", rowsApp+rowsPG, pageApp+pagePG)
	}
}

// repoRowsPath is the live repo row fragment naming each of the k repos
// made by newDashboardBatchEnv(prefix, k), the rows the Repositories page
// shows them.
func repoRowsPath(prefix string, k int) string {
	var keys []string
	for i := range k {
		keys = append(keys, fmt.Sprintf("r=%s/%s%d", reviewfixture.Namespace, prefix, i))
	}
	return "/-/dashboard/repo-rows?" + strings.Join(keys, "&")
}

// TestDashboardRepoRowsQueries pins the live repo row fragment's cost: the
// same queries for the rows of 2 repos as for 6, cold and warm (facts,
// stack chips, base branch checks and the lands behind tips with none,
// each one read), and fewer than the Repositories page it redraws rows
// of, which also reads the whole queue.
func TestDashboardRepoRowsQueries(t *testing.T) {
	t.Parallel()
	small := newDashboardBatchEnv(t, "pfew", 2, 1)
	large := newDashboardBatchEnv(t, "pmany", 6, 5)
	for _, pass := range []string{"cold", "warm"} {
		s1, p1, b1 := small.countBody(t, repoRowsPath("pfew", 2))
		s2, p2, b2 := large.countBody(t, repoRowsPath("pmany", 6))
		t.Logf("repo rows (%s): %d app + %d review data over 2 repos (%d bytes), %d + %d over 6 (%d bytes)", pass, s1, p1, b1, s2, p2, b2)
		if s1 != s2 || p1 != p2 {
			t.Errorf("repo rows (%s): %d app + %d review data over 2 repos, %d + %d over 6; want the same", pass, s1, p1, s2, p2)
		}
	}
	pageApp, pagePG := large.count(t, "/"+reviewfixture.OwnerHandle+"?view=repos")
	rowsApp, rowsPG := large.count(t, repoRowsPath("pmany", 6))
	t.Logf("warm: the Repositories page %d app + %d review data, its rows %d + %d", pageApp, pagePG, rowsApp, rowsPG)
	if rowsApp+rowsPG >= pageApp+pagePG {
		t.Errorf("repo rows cost %d queries, the page %d; want fewer", rowsApp+rowsPG, pageApp+pagePG)
	}
}
