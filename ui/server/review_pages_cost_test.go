package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// These tests pin what the pages that list many reviews cost: the
// dashboard, a review page in a long stack, the history page's Approved-by
// filter and its approvers menu, the stacks list and the repo home
// (docs/design/2026-10-20-review-data-in-postgres.md, step 9). On Postgres
// a page makes a fixed number of review data queries, however many reviews
// the repo has. With review data in git, as production serves every repo
// until the cutover, the git processes each page starts stay at what they
// were while the projection package cached its batch reads.

// reviewPagesEnv serves reviewfixture.BuildMany(n) as acme/<name> to its
// owner.
type reviewPagesEnv struct {
	router chi.Router
	sid    string
	fx     reviewfixture.ManyRepo
}

func newReviewPagesEnv(t *testing.T, name string, n int) *reviewPagesEnv {
	t.Helper()
	router, _, opts := testutil.NewTestServer(t)
	fx := reviewfixture.BuildMany(t, opts.RepoRoot, name, n)
	for ulid, handle := range map[string]string{
		reviewfixture.Owner:    reviewfixture.OwnerHandle,
		reviewfixture.Writer:   reviewfixture.WriterHandle,
		reviewfixture.Reviewer: reviewfixture.ReviewerHandle,
	} {
		if err := opts.Users.Add(context.Background(), users.User{ULID: ulid, Handle: handle, DisplayName: strings.ToUpper(handle), CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	// The fixture's namespace is an org its owner owns, so the repo is on
	// the owner's dashboard.
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{Handle: reviewfixture.Namespace, GitHubOwner: reviewfixture.Namespace,
		CreatedByULID: reviewfixture.Owner, CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{OrgHandle: reviewfixture.Namespace, UserULID: reviewfixture.Owner,
		Role: registry.OrgRoleOwner, CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := opts.Repos.Create(context.Background(), fx.Rec); err != nil {
		t.Fatal(err)
	}
	sid := "review-pages-" + name
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: reviewfixture.Owner, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	return &reviewPagesEnv{router: router, sid: sid, fx: fx}
}

// reviewPage is one page the tests load, and a string its body must hold
// so a page that failed quietly does not pass as a cheap one.
type reviewPage struct {
	name, path, want string
}

func (e *reviewPagesEnv) pages(name string) []reviewPage {
	repo := "/" + reviewfixture.Namespace + "/" + name
	mid := e.fx.Stack[len(e.fx.Stack)/2]
	return []reviewPage{
		{"dashboard", "/" + reviewfixture.OwnerHandle + "?view=reviews", repo + "/reviews/" + e.fx.Stack[0]},
		{"review page", repo + "/reviews/" + mid, "stack: step 1"},
		{"history approved-by", repo + "/history?approved=" + reviewfixture.ReviewerHandle, "landed: change 1"},
		{"history approvers", repo + "/history/approvers", reviewfixture.ReviewerHandle},
		{"stacks list", repo + "/stacks", "solo: change 1"},
		{"repo home", repo, "solo-1"},
	}
}

// get serves path to the owner under ctx and fails the test unless the
// page is a 200 holding want.
func (e *reviewPagesEnv) get(ctx context.Context, t *testing.T, p reviewPage) {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, p.path, nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: e.sid})
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: GET %s = %d\n%s", p.name, p.path, rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), p.want) {
		t.Fatalf("%s: GET %s does not show %q", p.name, p.path, p.want)
	}
}

// TestReviewPagesQueryCount loads each page over a repo with 3 of every
// review shape and over one with 30, cold and then warm, and wants the same
// number of review data queries from both, at most the pinned count. A
// count that grows with the reviews is a query per review (N+1), which the
// projection caches used to hide.
func TestReviewPagesQueryCount(t *testing.T) {
	t.Parallel()
	small := newReviewPagesEnv(t, "few", 3)
	large := newReviewPagesEnv(t, "many", 30)
	// The most queries each page may make, which is what each makes cold.
	// The dashboard reads the facts (the records version, the open records,
	// the descriptions, the ready lines) for its repo list and again for
	// its queue, and the signals of the open reviews in one query; warm,
	// the facts are three version checks. The review page reads its
	// record, the ETag's op and record versions and the stack's ready
	// line, the branch's open records (twice), its own ops, the siblings'
	// ops in one query and the stack's description. History reads
	// the landed records (twice with a filter) and their signals; the stacks
	// list the version, the records and the signals; the repo home the
	// records (twice), the version and the signals.
	max := map[string]int{
		"dashboard":           9,
		"review page":         9,
		"history approved-by": 3,
		"history approvers":   2,
		"stacks list":         4,
		"repo home":           4,
	}
	smallPages, largePages := small.pages("few"), large.pages("many")
	for i, p := range smallPages {
		for _, pass := range []string{"cold", "warm"} {
			sctx, few := reviewdbtest.CountQueries(context.Background())
			small.get(sctx, t, p)
			lctx, many := reviewdbtest.CountQueries(context.Background())
			large.get(lctx, t, largePages[i])
			got3, got30 := few(), many()
			t.Logf("%s (%s): %d queries with 3 of each review, %d with 30", p.name, pass, len(got3), len(got30))
			if len(got30) != len(got3) {
				t.Errorf("%s (%s): %d queries with 3 of each review, %d with 30; want the same\n3:\n%s\n30:\n%s",
					p.name, pass, len(got3), len(got30), tally(got3), tally(got30))
			}
			if len(got30) == 0 || len(got30) > max[p.name] {
				t.Errorf("%s (%s): %d queries; want 1 to %d:\n%s", p.name, pass, len(got30), max[p.name], tally(got30))
			}
		}
	}
}

// tally lists each distinct line of lines once, in first-seen order, with
// how many times it came.
func tally(lines []string) string {
	n := map[string]int{}
	var order []string
	for _, l := range lines {
		if n[l] == 0 {
			order = append(order, l)
		}
		n[l]++
	}
	var b strings.Builder
	for _, l := range order {
		fmt.Fprintf(&b, "%4d  %s\n", n[l], l)
	}
	return b.String()
}
