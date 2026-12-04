package server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// newHistoryServer boots a test HTTP server with `tester/demo` registered
// and seeded with n commits + 1 landed review (R1 on the newest commit).
// Returns the httptest server, an authenticated client, and the commit SHAs
// in oldest→newest order.
func newHistoryServer(t *testing.T, n int) (*httptest.Server, *http.Client, []string) {
	t.Helper()
	// Build the fixture bare repo first (in its own tmpdir).
	fixtureBare, shas := fixtures.RepoLinearHistoryWithLanding(t, n)
	return newHistoryServerFrom(t, fixtureBare, shas)
}

// newHistoryServerFrom serves fixtureBare (a RepoLinearHistoryWithLanding
// repo, perhaps edited) as tester/demo.
func newHistoryServerFrom(t *testing.T, fixtureBare string, shas []string) (*httptest.Server, *http.Client, []string) {
	t.Helper()

	// Boot a fresh test server (gets its own tmpdir as RepoRoot).
	_, hs, opts := testutil.NewTestServer(t)

	// Register a user "tester".
	uid, err := ulid.New()
	if err != nil {
		t.Fatalf("ulid.New: %v", err)
	}
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:      uid,
		Handle:    "tester",
		CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}

	// Move the fixture bare to where the repo registered below lives: its
	// id's folder under RepoRoot.
	targetBare := testutil.RepoPath(t, opts, "tester", "demo")
	storetest.MoveRepo(t, fixtureBare, targetBare)

	// Register the repo in the DB (mirrors what MustRegisterRepo does, but
	// without re-running git init --bare on the already-populated directory).
	if err := opts.Repos.Create(context.Background(), registry.Repo{
		ID:         repotest.ID("tester", "demo"),
		Namespace:  "tester",
		Name:       "demo",
		OwnerULID:  uid,
		CreatedAt:  "2026-05-22T00:00:00Z",
		Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("Repos.Create: %v", err)
	}

	// Create an authenticated session.
	sid := sessionID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &cookieClient{sid: sid},
	}
	return hs, client, shas
}

func historyGet(t *testing.T, client *http.Client, url string) (*http.Response, string) {
	t.Helper()
	res, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(b)
}

// TestHistoryReviewsPage renders the Reviews tab: header, tabs with counts,
// and the landed review row linking its review and commit.
func TestHistoryReviewsPage(t *testing.T) {
	t.Parallel()
	hs, client, shas := newHistoryServer(t, 3)
	res, body := historyGet(t, client, hs.URL+"/tester/demo/history")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	newest := shas[2]
	for _, want := range []string{
		`>History</h1>`,
		`Reviews <span`, `1 landed</span>`,
		`Commits <span`, `>3</span>`,
		`href="/tester/demo/history/commits"`,
		`data-testid="history-review-row"`,
		`href="/tester/demo/reviews/R1"`,
		`the landed feature`,
		`href="/tester/demo/commit/` + newest + `"`,
		`data-copy-text="` + newest + `"`,
		`/static/history.js`,
		`data-history-buckets="`, `data-history-unit data-at="2026-05-21T09:30:00Z"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	doc := htmltest.Parse(t, body)
	// The anchor the review page's "See in history" targets.
	doc.Assert(`div#R1`)
	doc.AssertText(`time[datetime="2026-05-21T09:30:00Z"][data-history-clock]`, "09:30")
	// Landed before landed_by was recorded: the cell is a plain hyphen.
	if !strings.Contains(body, `title="Not recorded">-</span>`) {
		t.Errorf("legacy landed-by should render as -")
	}
	if strings.Contains(body, "—") {
		t.Errorf("page contains an em dash")
	}
}

func TestHistoryOldMergedURLRedirects(t *testing.T) {
	t.Parallel()
	hs, client, _ := newHistoryServer(t, 1)
	res, err := client.Get(hs.URL + "/tester/demo/reviews/merged?branch=main&offset=20")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("status %d, want 301", res.StatusCode)
	}
	if got := res.Header.Get("Location"); got != "/tester/demo/history?branch=main" {
		t.Fatalf("Location = %q", got)
	}
}

func TestHistoryUnknownBranch404(t *testing.T) {
	t.Parallel()
	hs, client, _ := newHistoryServer(t, 1)
	res, _ := historyGet(t, client, hs.URL+"/tester/demo/history?branch=nope")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", res.StatusCode)
	}
}

// TestHistoryCommitsPage renders the Commits tab: every commit, the landed
// one tied to its review, and the old /commits URL redirecting here.
func TestHistoryCommitsPage(t *testing.T) {
	t.Parallel()
	hs, client, shas := newHistoryServer(t, 3)
	res, body := historyGet(t, client, hs.URL+"/tester/demo/history/commits")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	for _, want := range []string{
		`aria-current="page"`,
		`data-testid="history-commits"`,
		`commit 3`, `commit 2`, `commit 1`,
		`title="Landed via R1"`,
		`href="/tester/demo/commit/` + shas[0] + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, row := range htmltest.Parse(t, body).All(`[data-testid="history-commit-row"]`) {
		if !strings.Contains(row.Text(), "+1") {
			t.Errorf("commit row %q does not show its added line", row.Text())
		}
	}
	if n := strings.Count(body, `data-testid="history-commit-row"`); n != 3 {
		t.Errorf("rendered %d commit rows, want 3", n)
	}

	res, err := client.Get(hs.URL + "/tester/demo/commits?branch=main")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMovedPermanently || res.Header.Get("Location") != "/tester/demo/history/commits?branch=main" {
		t.Fatalf("old /commits: status %d Location %q", res.StatusCode, res.Header.Get("Location"))
	}
}

// TestHistoryFiltersNarrowAndSwapLive checks URL filters narrow the list,
// and the search box's live request gets the results plus the rail and
// chips out of band.
func TestHistoryFiltersNarrowAndSwapLive(t *testing.T) {
	t.Parallel()
	hs, client, _ := newHistoryServer(t, 3)
	_, body := historyGet(t, client, hs.URL+"/tester/demo/history?q=nothing-like-this")
	if !strings.Contains(body, `data-testid="history-empty"`) || !strings.Contains(body, `No landed review matches “nothing-like-this”.`) {
		t.Errorf("filtered page should be empty")
	}
	if !strings.Contains(body, `data-testid="history-clear"`) || !strings.Contains(body, `value="nothing-like-this"`) {
		t.Errorf("filtered page should offer Clear filters and keep the search text")
	}
	_, body = historyGet(t, client, hs.URL+"/tester/demo/history/commits?show=unreviewed")
	if n := strings.Count(body, `data-testid="history-commit-row"`); n != 2 {
		t.Errorf("show=unreviewed rendered %d rows, want 2", n)
	}

	req, _ := http.NewRequest("GET", hs.URL+"/tester/demo/history?q=landed", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "history-results")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	live := string(b)
	if strings.Contains(live, "<html") || !strings.Contains(live, `data-testid="history-review-row"`) {
		t.Fatalf("live response should be the results fragment")
	}
	if !htmltest.Parse(t, live).Has(`#history-side[hx-swap-oob="true"]`) {
		t.Errorf("live response should swap the rail out of band")
	}
	if !strings.Contains(res.Header.Get("Vary"), "HX-Target") {
		t.Errorf("Vary = %q", res.Header.Get("Vary"))
	}
}

// TestHistoryPathFilter narrows both tabs to one path, shows the removable
// chip, and keeps the path on the tab links.
func TestHistoryPathFilter(t *testing.T) {
	t.Parallel()
	hs, client, shas := newHistoryServer(t, 3)
	_, body := historyGet(t, client, hs.URL+"/tester/demo/history/commits?path=file2.txt")
	if n := strings.Count(body, `data-testid="history-commit-row"`); n != 2 {
		t.Errorf("path=file2.txt rendered %d commits, want 2 (added, then removed)", n)
	}
	for _, want := range []string{
		`data-testid="history-path-chip"`,
		`href="/tester/demo/history?path=file2.txt"`,
		`<input type="hidden" name="path" value="file2.txt">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("commits tab missing %q", want)
		}
	}
	_, body = historyGet(t, client, hs.URL+"/tester/demo/history?path=file3.txt")
	if n := strings.Count(body, `data-testid="history-review-row"`); n != 1 || !strings.Contains(body, shas[2]) {
		t.Errorf("reviews tab with path=file3.txt: %d rows", n)
	}
	_, body = historyGet(t, client, hs.URL+"/tester/demo/history?path=file1.txt")
	if strings.Contains(body, `data-testid="history-review-row"`) {
		t.Errorf("R1 did not touch file1.txt but is listed")
	}
	// A path that is not a clean relative path is ignored, not passed on.
	_, body = historyGet(t, client, hs.URL+"/tester/demo/history/commits?path=--output%3Dx")
	if strings.Contains(body, `history-path-chip`) || strings.Count(body, `data-testid="history-commit-row"`) != 3 {
		t.Errorf("an option-shaped path should be dropped")
	}
}

// TestHistoryPathPickerAndToken covers the two ways into the path filter
// besides the code browser: the Path chip's suggestions, and a path: token
// in the search text.
func TestHistoryPathPickerAndToken(t *testing.T) {
	t.Parallel()
	hs, client, _ := newHistoryServer(t, 3)
	_, body := historyGet(t, client, hs.URL+"/tester/demo/history/commits?author=fix")
	if !strings.Contains(body, `data-history-path-picker`) || !strings.Contains(body, `/tester/demo/history/paths?author=fix&amp;tab=commits`) {
		t.Errorf("commits tab should offer the Path chip")
	}
	res, body := historyGet(t, client, hs.URL+"/tester/demo/history/paths?tab=commits&author=fix&pq=file3")
	if res.StatusCode != http.StatusOK || strings.Contains(body, "<html") {
		t.Fatalf("paths fragment: status %d", res.StatusCode)
	}
	if !strings.Contains(body, `href="/tester/demo/history/commits?author=fix&amp;path=file3.txt"`) {
		t.Errorf("suggestion should apply the path and keep the filters:\n%s", body)
	}
	// path: token on a page load: the path filter, with the rest as text.
	_, body = historyGet(t, client, hs.URL+"/tester/demo/history/commits?q=path%3Afile3.txt+commit")
	if !strings.Contains(body, `data-testid="history-path-chip"`) || !strings.Contains(body, `value="commit"`) ||
		strings.Count(body, `data-testid="history-commit-row"`) != 1 {
		t.Errorf("path: token should become the path filter")
	}
	// An unknown path lists nothing, with the normal empty state.
	_, body = historyGet(t, client, hs.URL+"/tester/demo/history?path=no/such/dir")
	if !strings.Contains(body, `data-testid="history-empty"`) {
		t.Errorf("unknown path should show the empty state")
	}
}

// TestHistoryJump covers the jump box end to end: a live request carries the
// dropdown out of band, and a plain submit of an exact SHA prefix redirects.
func TestHistoryJump(t *testing.T) {
	t.Parallel()
	hs, client, shas := newHistoryServer(t, 3)
	newest := shas[2]

	req, _ := http.NewRequest("GET", hs.URL+"/tester/demo/history/commits?q="+newest[:7], nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "history-results")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	live := string(b)
	for _, want := range []string{`id="history-jump"`, `Jump to commit`, `data-history-jump-open`, `>R1</a>`} {
		if !strings.Contains(live, want) {
			t.Errorf("live jump missing %q", want)
		}
	}

	res, err = client.Get(hs.URL + "/tester/demo/history?q=" + newest[:7] + "&jump=1")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/tester/demo/commit/"+newest {
		t.Fatalf("jump submit: status %d Location %q", res.StatusCode, res.Header.Get("Location"))
	}
	// A search that names nothing unique just filters.
	res, _ = historyGet(t, client, hs.URL+"/tester/demo/history?q=landed&jump=1")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("non-jump submit: status %d", res.StatusCode)
	}
}

// newRebaseLandedHistoryServer is newHistoryServer(t, 4) with R1 landed as a
// rebase of the three newest commits: its landed commit is the tip, and the
// two below it landed with it.
func newRebaseLandedHistoryServer(t *testing.T) (*httptest.Server, *http.Client, []string) {
	t.Helper()
	bare, shas := fixtures.RepoLinearHistoryWithLanding(t, 4)
	if err := storetest.Mutate(context.Background(), bare, "R1", func(r *store.Review) error {
		r.LandedMergeKind = store.MergeKindRebase
		r.Patchsets = []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: shas[0], TipSHA: shas[3], CommitSHAs: shas[1:]}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return newHistoryServerFrom(t, bare, shas)
}

// A commit a rebase land carried in below its tip shows the review that
// landed it, keeping the commit's own author.
func TestCodeBrowserLastChangeRebaseMiddle(t *testing.T) {
	t.Parallel()
	hs, client, shas := newRebaseLandedHistoryServer(t)
	res, bar := historyGet(t, client, hs.URL+"/tester/demo/-/last-change?rev="+shas[2])
	if res.StatusCode != http.StatusOK {
		t.Fatalf("last change status %d", res.StatusCode)
	}
	for _, want := range []string{
		`href="/tester/demo/commit/` + shas[2] + `"`,
		`title="Landed via R1"`,
	} {
		if !strings.Contains(bar, want) {
			t.Errorf("rebase middle last change missing %q:\n%s", want, bar)
		}
	}
	_, bar = historyGet(t, client, hs.URL+"/tester/demo/-/last-change?rev="+shas[0])
	if strings.Contains(bar, "Landed via") {
		t.Errorf("the commit below the land shows a review:\n%s", bar)
	}
}

// TestCodeBrowserLastChange shows the last change to the browsed path, tied
// to its landed review, with a History link filtered to the path. The page
// carries a loader; the bar comes from its fragment.
func TestCodeBrowserLastChange(t *testing.T) {
	t.Parallel()
	hs, client, shas := newHistoryServer(t, 3)
	lastChange := func(page string) string {
		t.Helper()
		res, body := historyGet(t, client, hs.URL+page)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", page, res.StatusCode)
		}
		m := regexp.MustCompile(`hx-get="(/tester/demo/-/last-change\?[^"]+)"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("%s: no last-change loader", page)
		}
		res, bar := historyGet(t, client, hs.URL+strings.ReplaceAll(m[1], "&amp;", "&"))
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: last change status %d", page, res.StatusCode)
		}
		return bar
	}
	body := lastChange("/tester/demo/blob/main/file3.txt")
	for _, want := range []string{
		`data-testid="cb-last-change"`,
		`href="/tester/demo/commit/` + shas[2] + `"`,
		`title="Landed via R1"`,
		`href="/tester/demo/history/commits?path=file3.txt"`,
		`data-history-ago`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("blob last change missing %q", want)
		}
	}
	body = lastChange("/tester/demo/tree/main/")
	if !strings.Contains(body, `href="/tester/demo/history/commits"`) || !strings.Contains(body, `data-testid="cb-last-change"`) {
		t.Errorf("tree root should link the branch's History")
	}
}
