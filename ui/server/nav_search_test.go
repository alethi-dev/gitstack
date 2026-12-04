package server_test

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

// seedSearchFiles writes one main commit holding files (path -> body) into
// the bare repo and points HEAD at main.
func seedSearchFiles(t *testing.T, bare string, files map[string]string) {
	t.Helper()
	seedSearchBranch(t, bare, "main", files)
}

// seedSearchBranch writes one root commit holding files (path -> body) to
// branch in the bare repo and points HEAD at main.
func seedSearchBranch(t *testing.T, bare, branch string, files map[string]string) {
	t.Helper()
	gittest.WriteCommits(t, bare, gittest.Commit{
		Ref: "refs/heads/" + branch, Files: files, Message: "seed", Ident: "Test <test@example.com>",
	})
	if out, err := exec.Command("git", "--git-dir", bare, "symbolic-ref", "HEAD", "refs/heads/main").CombinedOutput(); err != nil {
		t.Fatalf("symbolic-ref: %v\n%s", err, out)
	}
}

// seedSearchReview saves one review with the given id, title, and status.
func seedSearchReview(t *testing.T, bare, repo, id, title, status, author string) {
	t.Helper()
	at := "2026-09-01T00:00:00Z"
	rv := &store.Review{
		ReviewID: id, Repo: repo, BranchName: "feature", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: author, Title: title,
		Status: status, CreatedAt: at,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			TipSHA: strings.Repeat("2", 40), TipTreeSHA: strings.Repeat("3", 40),
			BaseSHA: strings.Repeat("4", 40), BaseTreeSHA: strings.Repeat("5", 40),
			CommitSHAs: []string{strings.Repeat("2", 40)}, BranchPushID: "p1",
			CreatedAt: at, PushedByULID: author,
		}},
	}
	if status == store.StatusLanded {
		rv.LandedAt = at
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rv, ""); err != nil {
		t.Fatalf("SaveReview %s: %v", id, err)
	}
}

// searchFixture gives alice a repo alice/app with files and reviews, and
// returns the base URL, her session, and the server options.
func searchFixture(t *testing.T) (string, string, uiserver.Options) {
	t.Helper()
	base, sid, opts := dashboardFixture(t, 0, 0)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	bare := testutil.MustRegisterRepo(t, opts, "alice", "app", alice.ULID)
	seedSearchFiles(t, bare, map[string]string{
		"ui/widgets/shared/sse.ts":      "x",
		"ui/widgets/shared/sse.test.ts": "x",
		"README.md":                     "x",
	})
	seedSearchReview(t, bare, "alice/app", "R828", "events: one SSE stream carries several topics", store.StatusLanded, alice.ULID)
	seedSearchReview(t, bare, "alice/app", "R829", "sse bus: one EventSource per repo", store.StatusOpen, alice.ULID)
	seedSearchReview(t, bare, "alice/app", "R830", "dedupe owners", store.StatusAbandoned, alice.ULID)
	testutil.MustRegisterRepo(t, opts, "alice", "sse-demo", alice.ULID)
	return base, sid, opts
}

func searchURL(base string, v url.Values) string {
	return base + "/-/nav/search?" + v.Encode()
}

// assertSearchFragment checks the shape every results body shares: a bare
// fragment with no inline script (CSP blocks it, and a boosted swap would
// drop it).
func assertSearchFragment(t *testing.T, body string) {
	t.Helper()
	for _, gone := range []string{`<script`, `<html`, `<body`, `data-console-topbar`} {
		if strings.Contains(body, gone) {
			t.Errorf("search fragment carries %q:\n%s", gone, body)
		}
	}
}

func TestNavSearch_RefusesSignedOut(t *testing.T) {
	t.Parallel()
	base, _, _ := searchFixture(t)
	status, _ := navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}}), "")
	if status != http.StatusUnauthorized {
		t.Fatalf("signed out = %d; want 401", status)
	}
}

func TestNavSearch_EmptyQueryShowsHint(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	status, body := navGet(t, searchURL(base, url.Values{"q": {"  "}, "repo": {"alice/app"}}), sid)
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, body)
	}
	assertSearchFragment(t, body)
	if !strings.Contains(body, `data-search-hint`) || strings.Contains(body, `data-search-item`) {
		t.Fatalf("empty query should show only the hint:\n%s", body)
	}
}

func TestNavSearch_ThisRepoGroupsReviewsReposAndFiles(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	status, body := navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}, "scope": {"repo"}}), sid)
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, body)
	}
	assertSearchFragment(t, body)
	assertContainsEach(t, body,
		`data-search-group="reviews"`,
		`href="/alice/app/reviews/R829"`,
		`href="/alice/app/reviews/R828"`,
		`>Open</span>`,
		`>Landed</span>`,
		// The match is marked, in the case the text has it.
		`>sse</mark> bus: one EventSource per repo`,
		`>SSE</mark> stream carries several topics`,
		`data-search-group="repos"`,
		`href="/alice/sse-demo"`,
		`data-search-group="files"`,
		`href="/alice/app/blob/main/ui/widgets/shared/sse.ts"`,
		`href="/alice/app/blob/main/ui/widgets/shared/sse.test.ts"`,
		`id="global-search-opt-0"`,
		`role="option"`,
	)
	// Open reviews rank ahead of landed ones.
	if strings.Index(body, `/reviews/R829"`) > strings.Index(body, `/reviews/R828"`) {
		t.Errorf("open R829 should come before landed R828:\n%s", body)
	}
	// This-repo rows never repeat the repo name.
	if strings.Contains(body, `>alice/app</span>`) {
		t.Errorf("this-repo review rows should not name the repo:\n%s", body)
	}
	if strings.Contains(body, `data-search-files-note`) {
		t.Errorf("this-repo search should search files, not note them:\n%s", body)
	}
}

func TestNavSearch_KindNarrowsToOneGroup(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	_, body := navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}, "kind": {"files"}}), sid)
	if strings.Contains(body, `data-search-group="reviews"`) || strings.Contains(body, `data-search-group="repos"`) {
		t.Errorf("kind=files leaked other groups:\n%s", body)
	}
	if !strings.Contains(body, `data-search-group="files"`) {
		t.Errorf("kind=files shows no files:\n%s", body)
	}
	_, body = navGet(t, searchURL(base, url.Values{"q": {"zzz"}, "repo": {"alice/app"}, "kind": {"reviews"}}), sid)
	if !strings.Contains(body, `No reviews matching &#34;zzz&#34;`) {
		t.Errorf("empty reviews search should say so:\n%s", body)
	}
}

func TestNavSearch_RNumberJumpsToTheReview(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	for _, q := range []string{"R829", "r829"} {
		_, body := navGet(t, searchURL(base, url.Values{"q": {q}, "repo": {"alice/app"}}), sid)
		first := strings.Index(body, `data-search-item="review"`)
		if first < 0 {
			t.Fatalf("q=%s found no review:\n%s", q, body)
		}
		row := body[strings.LastIndex(body[:first], "<a"):]
		row = row[:strings.Index(row, "</a>")]
		if !strings.Contains(row, `href="/alice/app/reviews/R829"`) || !strings.Contains(row, `data-search-exact`) {
			t.Errorf("q=%s: first row should be the exact R829 jump:\n%s", q, row)
		}
	}
}

func TestNavSearch_EverywhereNamesReposAndListsPageRepoFiles(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	for _, scope := range []string{"all", ""} {
		v := url.Values{"q": {"sse"}, "repo": {"alice/app"}}
		if scope != "" {
			v.Set("scope", scope)
		}
		_, body := navGet(t, searchURL(base, v), sid)
		assertSearchFragment(t, body)
		assertContainsEach(t, body,
			`href="/alice/app/reviews/R829"`,
			`>alice/app</span>`,
			// Everywhere still lists the page repo's files.
			`data-search-group="files"`,
			`href="/alice/app/blob/main/ui/widgets/shared/sse.ts"`,
		)
		if strings.Contains(body, `data-search-files-note`) {
			t.Errorf("scope=%q on a repo page should list files, not note them:\n%s", scope, body)
		}
	}
	// A filename alone finds the file with the default scope.
	_, body := navGet(t, searchURL(base, url.Values{"q": {"readme"}, "repo": {"alice/app"}}), sid)
	assertContainsEach(t, body, `href="/alice/app/blob/main/README.md"`)
	if strings.Contains(body, `data-search-empty`) {
		t.Errorf("a filename on a repo page should not read as no results:\n%s", body)
	}
	// A page without a repo always searches everywhere, and has no files.
	_, body = navGet(t, searchURL(base, url.Values{"q": {"sse"}}), sid)
	assertContainsEach(t, body, `href="/alice/app/reviews/R829"`, `File search works inside a repo.`)
	if strings.Contains(body, `/blob/`) {
		t.Errorf("a page without a repo should not list files:\n%s", body)
	}
}

// On a code browser page the search follows the rev being browsed: file
// results come from that branch and open it. An empty rev is the default
// branch; a rev that names no commit lists no files.
func TestNavSearch_FilesFollowTheBrowsedRev(t *testing.T) {
	t.Parallel()
	base, sid, opts := searchFixture(t)
	bare := testutil.RepoPath(t, opts, "alice", "app")
	seedSearchBranch(t, bare, "feat/sse-v2", map[string]string{"ui/widgets/shared/sse-v2.ts": "x"})

	_, body := navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}, "rev": {"feat/sse-v2"}}), sid)
	assertContainsEach(t, body, `href="/alice/app/blob/feat%2Fsse-v2/ui/widgets/shared/sse-v2.ts"`)
	if strings.Contains(body, `/blob/main/`) || strings.Contains(body, `sse.test.ts`) {
		t.Errorf("rev=feat/sse-v2 listed default-branch files:\n%s", body)
	}

	_, body = navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}, "rev": {""}}), sid)
	assertContainsEach(t, body, `href="/alice/app/blob/main/ui/widgets/shared/sse.test.ts"`)
	if strings.Contains(body, `sse-v2.ts`) {
		t.Errorf("an empty rev should search the default branch:\n%s", body)
	}

	_, body = navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}, "rev": {"gone"}}), sid)
	if strings.Contains(body, `/blob/`) {
		t.Errorf("an unknown rev should list no files:\n%s", body)
	}
	if status, _ := navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}, "rev": {"a\nb"}}), sid); status != http.StatusBadRequest {
		t.Errorf("rev with a newline = %d; want 400", status)
	}

	// The code browser hands its rev to the bar's search, and refreshes it
	// on scoped navigations; other repo pages leave it to the default.
	_, page := navGet(t, base+"/alice/app/tree/feat%2Fsse-v2/", sid)
	assertContainsEach(t, page,
		`<input type="hidden" id="global-search-rev" name="rev" value="feat/sse-v2">`,
		`hx-select-oob="#cb-sidebar,#global-search-rev"`,
	)
	_, page = navGet(t, base+"/alice/app", sid)
	assertContainsEach(t, page, `<input type="hidden" id="global-search-rev" name="rev" value="">`)
}

// Everywhere on a repo page ranks that repo's reviews first within each
// match rank; the order is otherwise unchanged.
func TestNavSearch_EverywhereRanksThePageRepoFirst(t *testing.T) {
	t.Parallel()
	base, sid, opts := searchFixture(t)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	other := testutil.MustRegisterRepo(t, opts, "alice", "other", alice.ULID)
	// A newer open title match elsewhere would outrank the page's landed
	// R828 on status and number alone.
	seedSearchReview(t, other, "alice/other", "R900", "sse fanout in another repo", store.StatusOpen, alice.ULID)
	seedSearchReview(t, other, "alice/other", "R829", "sse id twin elsewhere", store.StatusOpen, alice.ULID)

	_, body := navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}, "scope": {"all"}, "kind": {"reviews"}}), sid)
	order := []string{`/alice/app/reviews/R829"`, `/alice/app/reviews/R828"`, `/alice/other/reviews/`}
	last := -1
	for _, href := range order {
		at := strings.Index(body, href)
		if at < 0 || at < last {
			t.Fatalf("want the page repo's reviews first, in order %v:\n%s", order, body)
		}
		last = at
	}

	// An R-id in both repos jumps to the page's copy first.
	_, body = navGet(t, searchURL(base, url.Values{"q": {"R829"}, "repo": {"alice/other"}, "scope": {"all"}, "kind": {"reviews"}}), sid)
	if a, b := strings.Index(body, `/alice/other/reviews/R829"`), strings.Index(body, `/alice/app/reviews/R829"`); a < 0 || b < 0 || a > b {
		t.Errorf("the page repo's exact R829 should come first:\n%s", body)
	}

	// Off a repo page there is no page repo to favor: newest open first.
	_, body = navGet(t, searchURL(base, url.Values{"q": {"sse"}, "kind": {"reviews"}}), sid)
	if a, b := strings.Index(body, `/alice/other/reviews/R900"`), strings.Index(body, `/alice/app/reviews/R828"`); a < 0 || b < 0 || a > b {
		t.Errorf("without a page repo the open R900 should lead the landed R828:\n%s", body)
	}
}

// Words in any order find a title and each word is marked; a repo name
// matches with its separators typed as spaces.
func TestNavSearch_WordsMatchInAnyOrderAndMarkEach(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	_, body := navGet(t, searchURL(base, url.Values{"q": {"stream sse"}, "repo": {"alice/app"}}), sid)
	assertContainsEach(t, body, `href="/alice/app/reviews/R828"`, `>SSE</mark> <mark`, `>stream</mark> carries`)
	_, body = navGet(t, searchURL(base, url.Values{"q": {"sse demo"}}), sid)
	assertContainsEach(t, body, `href="/alice/sse-demo"`, `>sse-demo</mark>`)
}

// A "path:line" query finds the path and opens it at that line.
func TestNavSearch_PathLineOpensTheLine(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	_, body := navGet(t, searchURL(base, url.Values{"q": {"shared/sse.ts:42"}, "repo": {"alice/app"}}), sid)
	assertContainsEach(t, body,
		`href="/alice/app/blob/main/ui/widgets/shared/sse.ts#L42"`,
		`>shared/sse.ts</mark>`,
		`data-search-line>:42</span>`,
	)
}

// A review id with its repo named ("other R829", "alice/other R829",
// "other#R829") jumps to that repo's review only, even under This repo.
func TestNavSearch_ScopedReviewIDJumpsInThatRepo(t *testing.T) {
	t.Parallel()
	base, sid, opts := searchFixture(t)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	other := testutil.MustRegisterRepo(t, opts, "alice", "other", alice.ULID)
	seedSearchReview(t, other, "alice/other", "R829", "the other R829", store.StatusOpen, alice.ULID)

	for _, q := range []string{"other R829", "alice/other r829", "Other#R829"} {
		for _, scope := range []string{"all", "repo"} {
			_, body := navGet(t, searchURL(base, url.Values{"q": {q}, "repo": {"alice/app"}, "scope": {scope}}), sid)
			if !strings.Contains(body, `href="/alice/other/reviews/R829"`) || strings.Contains(body, `/alice/app/reviews/R829"`) {
				t.Errorf("q=%q scope=%s: want only alice/other's R829:\n%s", q, scope, body)
			}
			assertContainsEach(t, body, `data-search-exact`, `>alice/other</span>`)
		}
	}
	// An unknown repo name finds nothing, rather than every R829.
	_, body := navGet(t, searchURL(base, url.Values{"q": {"nope R829"}}), sid)
	if strings.Contains(body, `/reviews/R829"`) {
		t.Errorf("an unknown repo should scope to nothing:\n%s", body)
	}
}

// An empty box lists the recent repos and reviews the browser sends,
// newest first, minus anything the viewer cannot read, malformed entries,
// and reviews that do not exist; a typed query ignores the list.
func TestNavSearch_EmptyQueryListsRecent(t *testing.T) {
	t.Parallel()
	base, sid, opts := searchFixture(t)
	charlieID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: charlieID, Handle: "charlie", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	vault := testutil.MustRegisterRepo(t, opts, "charlie", "vault", charlieID)
	seedSearchReview(t, vault, "charlie/vault", "R5", "secret plan", store.StatusOpen, charlieID)

	recent := "alice/app/R829,charlie/vault,charlie/vault/R5,alice/app/R404,../etc,alice/app/x,alice/sse-demo,alice/app/R829,alice/app"
	_, body := navGet(t, searchURL(base, url.Values{"q": {""}, "recent": {recent}}), sid)
	assertSearchFragment(t, body)
	assertContainsEach(t, body, `data-search-group="recent"`, `data-search-hint`, `>sse bus: one EventSource per repo</span>`)
	order := []string{`href="/alice/app/reviews/R829"`, `href="/alice/sse-demo"`, `href="/alice/app"`}
	last := -1
	for _, href := range order {
		at := strings.Index(body, href)
		if at < 0 || at < last {
			t.Fatalf("want %v in that order:\n%s", order, body)
		}
		last = at
	}
	if n := strings.Count(body, `data-search-item="recent"`); n != 3 {
		t.Errorf("recent rows = %d; want 3 (duplicates and unreadable entries dropped):\n%s", n, body)
	}
	for _, leak := range []string{"vault", "secret plan", "R404"} {
		if strings.Contains(body, leak) {
			t.Errorf("recent leaked %q:\n%s", leak, body)
		}
	}

	_, body = navGet(t, searchURL(base, url.Values{"q": {"sse"}, "recent": {recent}}), sid)
	if strings.Contains(body, `data-search-group="recent"`) {
		t.Errorf("a typed query should not list recent rows:\n%s", body)
	}
}

// A query that names a repo puts the Repos group first, ahead of the Go to
// shortcut and the reviews that merely mention the word, so Enter opens the
// repo. Among same-named repos the viewer's own leads, and "ns/name" picks
// that one.
func TestNavSearch_ExactRepoLeads(t *testing.T) {
	t.Parallel()
	base, sid, opts := searchFixture(t)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	app := testutil.RepoPath(t, opts, "alice", "app")
	seedSearchReview(t, app, "alice/app", "R831", "settings: move the danger zone", store.StatusOpen, alice.ULID)
	testutil.MustRegisterRepo(t, opts, "alice", "settings", alice.ULID)
	aaronID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: aaronID, Handle: "aaron", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	// aaron/settings sorts first by name, so only nearness puts alice's
	// repo ahead.
	shared := testutil.MustRegisterRepo(t, opts, "aaron", "settings", aaronID)
	seedSearchFiles(t, shared, map[string]string{"README.md": "x"})
	if err := opts.Repos.SetGrant(context.Background(), "aaron", "settings", alice.ULID, registry.RoleRead, aaronID); err != nil {
		t.Fatal(err)
	}

	order := func(body string, hrefs ...string) {
		t.Helper()
		last := -1
		for _, href := range hrefs {
			at := strings.Index(body, href)
			if at < 0 || at < last {
				t.Fatalf("want %v in that order:\n%s", hrefs, body)
			}
			last = at
		}
	}
	for _, page := range []string{"", "alice/app"} {
		v := url.Values{"q": {"Settings"}}
		if page != "" {
			v.Set("repo", page)
		}
		_, body := navGet(t, searchURL(base, v), sid)
		order(body, `data-search-group="repos"`, `href="/alice/settings"`, `href="/aaron/settings"`,
			`data-search-group="go to"`, `data-search-group="reviews"`)
	}
	_, body := navGet(t, searchURL(base, url.Values{"q": {"aaron/settings"}}), sid)
	order(body, `data-search-group="repos"`, `href="/aaron/settings"`)

	// A partial name keeps the usual order: reviews, then repos.
	_, body = navGet(t, searchURL(base, url.Values{"q": {"setting"}}), sid)
	order(body, `data-search-group="reviews"`, `data-search-group="repos"`)
}

// TestNavSearch_NeverShowsAnotherUsersPrivateRepo is the search's authz
// contract: a private repo alice has no grant on never turns up by name,
// review title, review id, or file path, in any scope or kind, and naming
// it as the page's repo is a 404. A sibling repo that grants her read
// does turn up in the same searches, so the
// negative checks cannot pass vacuously.
func TestNavSearch_NeverShowsAnotherUsersPrivateRepo(t *testing.T) {
	t.Parallel()
	base, sid, opts := searchFixture(t)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	charlieID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: charlieID, Handle: "charlie", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	vault := testutil.MustRegisterRepo(t, opts, "charlie", "zephyr-vault", charlieID)
	// The body holds the queries too, so a Code or Symbols leak shows.
	seedSearchFiles(t, vault, map[string]string{"plans/zephyr-launch.md": "func zephyrLaunch() {} // quokka rollout checklist\n"})
	seedSearchReview(t, vault, "charlie/zephyr-vault", "R4242", "zephyr launch plan", store.StatusOpen, charlieID)
	if err := storetest.SetBranchDescription(context.Background(), vault, "feature", "the quokka rollout checklist", ""); err != nil {
		t.Fatal(err)
	}

	shared := testutil.MustRegisterRepo(t, opts, "charlie", "zephyr-shared", charlieID)
	seedSearchFiles(t, shared, map[string]string{"notes/zephyr-notes.md": "x"})
	if err := opts.Repos.SetGrant(context.Background(), "charlie", "zephyr-shared", alice.ULID, registry.RoleRead, charlieID); err != nil {
		t.Fatal(err)
	}
	seedSearchReview(t, shared, "charlie/zephyr-shared", "R4243", "zephyr shared notes", store.StatusOpen, charlieID)
	if err := storetest.SetBranchDescription(context.Background(), shared, "feature", "shared quokka notes", ""); err != nil {
		t.Fatal(err)
	}

	// The query itself is echoed in the "no matches" line, so a review id
	// counts as leaked only inside a link or a row.
	leaks := []string{"zephyr-vault", "zephyr launch plan", "reviews/R4242", ">R4242<", "zephyr-launch.md", "plans/", "rollout checklist"}
	// check reports with t.Errorf only, so it may run off the test's
	// goroutine.
	check := func(v url.Values, wantShared string) {
		t.Helper()
		status, body, err := navTryGet(searchURL(base, v), sid)
		if err != nil || status != http.StatusOK {
			t.Errorf("%v: status %d, %v:\n%s", v, status, err, body)
			return
		}
		for _, leak := range leaks {
			if strings.Contains(body, leak) {
				t.Errorf("%v leaked %q:\n%s", v, leak, body)
			}
		}
		if wantShared != "" && !strings.Contains(body, wantShared) {
			t.Errorf("%v: the granted repo should show %q:\n%s", v, wantShared, body)
		}
	}
	// Every combination is an independent read of the same fixture, so the
	// 216 requests run four at a time rather than one after another.
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, kind := range []string{"all", "reviews", "repos", "files"} {
		// Both scopes from alice's own repo and from the granted sibling's
		// page, and from a page with no repo (with and without a stray
		// scope param).
		for _, page := range []string{"alice/app", "charlie/zephyr-shared", ""} {
			for _, scope := range []string{"repo", "all", ""} {
				for _, q := range []string{"zephyr", "R4242", "r4242", "launch", "quokka", "rollout"} {
					v := url.Values{"q": {q}, "kind": {kind}}
					if page != "" {
						v.Set("repo", page)
					}
					if scope != "" {
						v.Set("scope", scope)
					}
					sem <- struct{}{}
					wg.Go(func() {
						defer func() { <-sem }()
						check(v, "")
					})
				}
			}
		}
	}
	wg.Wait()
	check(url.Values{"q": {"quokka"}, "kind": {"reviews"}}, `href="/charlie/zephyr-shared/reviews/R4243"`)
	check(url.Values{"q": {"quokka"}, "kind": {"reviews"}}, `shared <mark`)
	check(url.Values{"q": {"zephyr"}, "kind": {"repos"}}, `href="/charlie/zephyr-shared"`)
	check(url.Values{"q": {"zephyr"}, "kind": {"reviews"}}, `href="/charlie/zephyr-shared/reviews/R4243"`)
	check(url.Values{"q": {"R4243"}}, `data-search-exact`)
	check(url.Values{"q": {"zephyr"}, "kind": {"files"}, "repo": {"charlie/zephyr-shared"}, "scope": {"repo"}}, `/charlie/zephyr-shared/blob/main/notes/zephyr-notes.md`)

	// Naming the private repo as the page's repo is a 404 in every scope,
	// the same answer as for a repo that does not exist.
	for _, v := range []url.Values{
		{"q": {"zephyr"}, "repo": {"charlie/zephyr-vault"}},
		{"q": {"zephyr"}, "repo": {"charlie/zephyr-vault"}, "scope": {"all"}},
		{"q": {"R4242"}, "repo": {"charlie/zephyr-vault"}, "scope": {"repo"}, "kind": {"reviews"}},
		{"q": {"zephyr"}, "repo": {"charlie/zephyr-vault"}, "scope": {"all"}, "kind": {"repos"}},
		{"q": {"zephyr"}, "repo": {"charlie/zephyr-vault"}, "kind": {"files"}},
		{"q": {"zephyr"}, "repo": {"charlie/nope"}},
	} {
		status, body := navGet(t, searchURL(base, v), sid)
		if status != http.StatusNotFound {
			t.Errorf("%v: status %d; want 404", v, status)
		}
		for _, leak := range leaks {
			if strings.Contains(body, leak) {
				t.Errorf("%v 404 body leaked %q:\n%s", v, leak, body)
			}
		}
	}
	if status, _ := navGet(t, searchURL(base, url.Values{"q": {"x"}, "repo": {"../etc"}}), sid); status != http.StatusBadRequest {
		t.Errorf("bad repo = %d; want 400", status)
	}
}

// A stranger's public repo is readable, so it turns up by name; its reviews
// stay out of an Everywhere search, which reads only the repos the viewer
// works in.
func TestNavSearch_StrangersPublicRepoByNameOnly(t *testing.T) {
	t.Parallel()
	base, sid, opts := searchFixture(t)
	daveID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: daveID, Handle: "dave", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "dave", "quasar", daveID)
	if err := opts.Repos.SetVisibility(context.Background(), "dave", "quasar", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	seedSearchReview(t, bare, "dave/quasar", "R5", "quasar tuning", store.StatusOpen, daveID)
	_, body := navGet(t, searchURL(base, url.Values{"q": {"quasar"}}), sid)
	if !strings.Contains(body, `href="/dave/quasar"`) {
		t.Errorf("public repo should match by name:\n%s", body)
	}
	if strings.Contains(body, `quasar tuning`) {
		t.Errorf("a stranger's reviews should stay out of everywhere search:\n%s", body)
	}
	// On the repo's own page, This repo searches its reviews.
	_, body = navGet(t, searchURL(base, url.Values{"q": {"quasar"}, "repo": {"dave/quasar"}}), sid)
	if !strings.Contains(body, `href="/dave/quasar/reviews/R5"`) {
		t.Errorf("this-repo search on a public repo should find its reviews:\n%s", body)
	}
}

// The Go to group heads the All results, on a repo page offers that repo's
// sections, and never shows under the other chips.
func TestNavSearch_GoToHeadsAllOnly(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	_, body := navGet(t, searchURL(base, url.Values{"q": {"me"}}), sid)
	assertSearchFragment(t, body)
	assertContainsEach(t, body,
		`data-search-group="go to"`,
		`id="global-search-goto-0"`,
		`href="/alice"`,
		`data-search-item="goto"`,
		`>Dashboard</span>`,
	)

	_, body = navGet(t, searchURL(base, url.Values{"q": {"code"}, "repo": {"alice/app"}}), sid)
	assertSearchFragment(t, body)
	assertContainsEach(t, body, `href="/alice/app/tree/main/"`, `>alice/app</span>`)
	if strings.Contains(body, `data-search-empty`) {
		t.Errorf("a Go to match alone should not read as no results:\n%s", body)
	}

	// The two History rows tell themselves apart by their sub-labels, which
	// mark a match in place of the alias.
	_, body = navGet(t, searchURL(base, url.Values{"q": {"hist"}, "repo": {"alice/app"}}), sid)
	assertContainsEach(t, body, `href="/alice/app/history"`, `href="/alice/app/history/commits"`,
		`>Hist</mark>ory`, `data-search-sub>landed reviews</span>`, `data-search-sub>commits</span>`)
	_, body = navGet(t, searchURL(base, url.Values{"q": {"landed"}, "repo": {"alice/app"}}), sid)
	assertContainsEach(t, body, `href="/alice/app/history"`, `>landed</mark> reviews`)
	if strings.Contains(body, `data-search-alias`) {
		t.Errorf("a sub-label match should not repeat the alias:\n%s", body)
	}

	_, body = navGet(t, searchURL(base, url.Values{"q": {"feedback"}}), sid)
	assertContainsEach(t, body, `hx-get="/_feedback/panel"`, `hx-target="#gs-feedback-shell"`)
	_, body = navGet(t, searchURL(base, url.Values{"q": {"light"}}), sid)
	assertContainsEach(t, body, `<button type="button" id="global-search-goto-0"`, `data-theme-set="light"`)
	_, body = navGet(t, searchURL(base, url.Values{"q": {"queue"}}), sid)
	assertContainsEach(t, body, `href="/alice?view=reviews"`, `hx-boost="false"`, `data-search-goto="queue"`)

	for _, kind := range []string{"reviews", "commits", "repos", "files"} {
		_, body = navGet(t, searchURL(base, url.Values{"q": {"code"}, "repo": {"alice/app"}, "kind": {kind}}), sid)
		if strings.Contains(body, `data-search-item="goto"`) || strings.Contains(body, `data-search-group="go to"`) {
			t.Errorf("kind=%s shows Go to rows:\n%s", kind, body)
		}
	}
}

// The Branches row links the repo home's Open stacks panel, and that
// anchor renders on the repo home, an empty repo's included.
func TestNavSearch_BranchesJumpsToRepoStacks(t *testing.T) {
	t.Parallel()
	base, sid, _ := searchFixture(t)
	_, body := navGet(t, searchURL(base, url.Values{"q": {"bra"}}), sid)
	if strings.Contains(body, "#"+views.RepoStacksAnchor) {
		t.Errorf("branches off a repo page:\n%s", body)
	}
	// alice/app has commits; alice/sse-demo is empty.
	for _, repo := range []string{"alice/app", "alice/sse-demo"} {
		_, body = navGet(t, searchURL(base, url.Values{"q": {"branches"}, "repo": {repo}}), sid)
		href := "/" + repo + "#" + views.RepoStacksAnchor
		assertContainsEach(t, body, `data-search-item="goto"`, `href="`+href+`"`)
		status, page := navGet(t, base+"/"+repo, sid)
		if status != http.StatusOK {
			t.Fatalf("GET /%s = %d", repo, status)
		}
		if !strings.Contains(page, `id="`+views.RepoStacksAnchor+`"`) {
			t.Errorf("repo home /%s has no #%s:\n%s", repo, views.RepoStacksAnchor, page)
		}
	}
}

// navCodeFixture adds alice/code, a repo with Go and TS declarations,
// and returns the base URL and alice's session.
func navCodeFixture(t *testing.T) (string, string, string, uiserver.Options) {
	t.Helper()
	base, sid, opts := searchFixture(t)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	bare := testutil.MustRegisterRepo(t, opts, "alice", "code", alice.ULID)
	seedSearchFiles(t, bare, map[string]string{
		"ui/highlight.go": "package ui\n\ntype HighlightCache struct{}\n\nfunc Highlight(s string) string {\n\treturn highlightLines(s)\n}\n",
		"ui/lines.go":     "package ui\n\nfunc highlightLines(s string) string { return s } // <script>alert(1)</script> highlight\n",
		"web/hl.ts":       "export function highlight() {}\nexport const HIGHLIGHT_COLOR_ONE = 1\nexport const HIGHLIGHT_COLOR_TWO = 2\nexport const HIGHLIGHT_COLOR_SIX = 3\n",
	})
	return base, sid, bare, opts
}

// Under All on a repo page, a query of two or more characters adds the
// Symbols and Code groups for that repo: declarations by name with a kind
// glyph, the first matching lines with the match marked, and a row that
// counts every code match.
func TestNavSearch_SymbolsAndCodeGroups(t *testing.T) {
	t.Parallel()
	base, sid, _, _ := navCodeFixture(t)
	_, body := navGet(t, searchURL(base, url.Values{"q": {"highlight"}, "repo": {"alice/code"}}), sid)
	assertSearchFragment(t, body)
	assertContainsEach(t, body,
		`data-search-group="symbols"`,
		`data-search-item="symbol"`,
		`href="/alice/code/blob/main/ui/highlight.go#L5"`,
		`data-symbol-kind="f"`,
		`data-symbol-kind="T"`,
		`>Highlight</mark>Cache`,
		`ui/highlight.go:3</span>`,
		`data-search-group="code"`,
		`data-search-item="code"`,
		`>highlight.go:5</span>`,
		`data-search-code-all`,
		`All 8 code matches in 3 files`,
	)
	// The code hit shows its line with the match marked.
	var marked bool
	for _, item := range htmltest.Parse(t, body).All(`[data-search-item="code"]`) {
		if strings.Contains(item.Text(), "func Highlight(s string) string {") && item.Has(`mark:contains("Highlight")`) {
			marked = true
		}
	}
	if !marked {
		t.Errorf("no code result shows the marked line func Highlight(s string) string {\n%s", body)
	}
	// Exact names lead, then prefixes: Highlight and highlight before
	// HighlightCache.
	if a, b := strings.Index(body, `ui/highlight.go:5</span>`), strings.Index(body, `ui/highlight.go:3</span>`); a < 0 || b < 0 || a > b {
		t.Errorf("exact symbol should rank before its prefix match:\n%s", body)
	}
	// Beside Code, three symbols show; the rest sit behind a "more" row
	// that expands the group in place.
	assertContainsEach(t, body, `data-search-more="symbols"`, `>4 more symbols</button>`)
	if n := strings.Count(body, `data-search-item="symbol"`); n != 3 {
		t.Errorf("symbol rows = %d; want 3", n)
	}
	if n := strings.Count(body, `data-search-item="code"`); n != 3 {
		t.Errorf("code rows = %d; want 3", n)
	}
	_, body = navGet(t, searchURL(base, url.Values{"q": {"highlight"}, "repo": {"alice/code"}, "expand": {"symbols"}}), sid)
	if n := strings.Count(body, `data-search-item="symbol"`); n != 7 || strings.Contains(body, `data-search-more="symbols"`) {
		t.Errorf("expanded symbols = %d rows (want 7, no more row):\n%s", n, body)
	}

	// File content is escaped like any other text.
	_, body = navGet(t, searchURL(base, url.Values{"q": {"alert"}, "repo": {"alice/code"}}), sid)
	assertSearchFragment(t, body)
	assertContainsEach(t, body, `&lt;script&gt;<mark`)

	// Not for one character, not under another chip, not off a repo page.
	for _, v := range []url.Values{
		{"q": {"h"}, "repo": {"alice/code"}},
		{"q": {"highlight"}, "repo": {"alice/code"}, "kind": {"files"}},
		{"q": {"highlight"}, "repo": {"alice/code"}, "kind": {"reviews"}},
		{"q": {"highlight"}},
	} {
		_, body := navGet(t, searchURL(base, v), sid)
		for _, group := range []string{`data-search-group="symbols"`, `data-search-group="code"`, `data-search-code-all`} {
			if strings.Contains(body, group) {
				t.Errorf("%v shows %s:\n%s", v, group, body)
			}
		}
	}
}

// Symbols and Code follow the browsed rev like Files, and link to it.
func TestNavSearch_CodeFollowsTheBrowsedRev(t *testing.T) {
	t.Parallel()
	base, sid, bare, _ := navCodeFixture(t)
	seedSearchBranch(t, bare, "next", map[string]string{"ui/paint.go": "package ui\n\nfunc Highlighter() {}\n"})
	_, body := navGet(t, searchURL(base, url.Values{"q": {"highlight"}, "repo": {"alice/code"}, "rev": {"next"}}), sid)
	assertContainsEach(t, body,
		`href="/alice/code/blob/next/ui/paint.go#L3"`,
		`All 1 code match in 1 file`,
	)
	if strings.Contains(body, `HighlightCache`) || strings.Contains(body, `/blob/main/`) {
		t.Errorf("rev=next showed default-branch code:\n%s", body)
	}
}

// More matching files than the group shows add a "N more files" row, which
// expands the group.
func TestNavSearch_MoreFilesExpands(t *testing.T) {
	t.Parallel()
	base, sid, opts := searchFixture(t)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	bare := testutil.MustRegisterRepo(t, opts, "alice", "many", alice.ULID)
	files := map[string]string{}
	for i := range 8 {
		files["pkg/widget"+strconv.Itoa(i)+".go"] = "x"
	}
	seedSearchFiles(t, bare, files)
	_, body := navGet(t, searchURL(base, url.Values{"q": {"widget"}, "repo": {"alice/many"}}), sid)
	// Beside Code, three files show.
	assertContainsEach(t, body, `data-search-more="files"`, `>5 more files</button>`)
	// Alone (one character: no Code group), five do.
	_, one := navGet(t, searchURL(base, url.Values{"q": {"w"}, "repo": {"alice/many"}}), sid)
	assertContainsEach(t, one, `>3 more files</button>`)
	_, body = navGet(t, searchURL(base, url.Values{"q": {"widget"}, "repo": {"alice/many"}, "expand": {"files"}}), sid)
	if n := strings.Count(body, `data-search-item="file"`); n != 8 || strings.Contains(body, `data-search-more="files"`) {
		t.Errorf("expanded files = %d rows (want 8, no more row):\n%s", n, body)
	}
}

// A query that reads as a commit id finds the page repo's commit under
// Commits, and the landed review that landed it under Reviews; the
// Commits chip narrows to that group, and a page with no repo looks up no
// commits.
func TestNavSearch_CommitIDFindsTheCommitAndItsLandedReview(t *testing.T) {
	t.Parallel()
	base, sid, opts := searchFixture(t)
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	bare := testutil.RepoPath(t, opts, "alice", "app")
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "main").Output()
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.TrimSpace(string(out))
	at := "2026-09-01T00:00:00Z"
	rv := &store.Review{
		ReviewID: "R831", Repo: "alice/app", BranchName: "feature", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: alice.ULID, Title: "seed the app",
		Status: store.StatusLanded, CreatedAt: at, LandedAt: at, LandedCommitSHA: sha,
		LandedByULID: alice.ULID,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			TipSHA: sha, TipTreeSHA: strings.Repeat("3", 40),
			BaseSHA: strings.Repeat("4", 40), BaseTreeSHA: strings.Repeat("5", 40),
			CommitSHAs: []string{sha}, BranchPushID: "p1",
			CreatedAt: at, PushedByULID: alice.ULID,
		}},
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rv, ""); err != nil {
		t.Fatal(err)
	}

	q := strings.ToUpper(sha[:6])
	_, body := navGet(t, searchURL(base, url.Values{"q": {q}, "repo": {"alice/app"}}), sid)
	assertSearchFragment(t, body)
	assertContainsEach(t, body,
		`data-search-group="commits"`,
		`id="global-search-commit-0"`,
		`data-search-item="commit"`,
		`href="/alice/app/commit/`+sha+`"`,
		// The typed prefix is marked on the short id.
		`>`+sha[:6]+`</mark>`+sha[6:8]+`</span>`,
		`>seed</span>`,
		`alice/app · via R831 · landed by alice · `,
		`href="/alice/app/reviews/R831"`,
		`data-search-landed>landed</span>`,
	)
	if strings.Index(body, `data-search-group="commits"`) > strings.Index(body, `data-search-group="reviews"`) {
		t.Errorf("commits should come before reviews:\n%s", body)
	}

	// The Commits chip shows only commits.
	_, body = navGet(t, searchURL(base, url.Values{"q": {sha[:6]}, "repo": {"alice/app"}, "kind": {"commits"}}), sid)
	assertContainsEach(t, body, `href="/alice/app/commit/`+sha+`"`)
	if strings.Contains(body, `data-search-item="review"`) {
		t.Errorf("kind=commits leaked reviews:\n%s", body)
	}
	_, body = navGet(t, searchURL(base, url.Values{"q": {"sse"}, "repo": {"alice/app"}, "kind": {"commits"}}), sid)
	assertContainsEach(t, body, `Commits match by SHA: type 4 to 40 hex characters.`)

	// Off a repo page there are no commit rows, but the landed review
	// still matches, and the note says where commit search works.
	_, body = navGet(t, searchURL(base, url.Values{"q": {sha[:6]}}), sid)
	assertContainsEach(t, body, `href="/alice/app/reviews/R831"`, `data-search-landed`, `Commit search works inside a repo.`)
	if strings.Contains(body, `data-search-item="commit"`) {
		t.Errorf("a page without a repo should not list commits:\n%s", body)
	}
	// A word that is not a SHA gets no commits note under All.
	_, body = navGet(t, searchURL(base, url.Values{"q": {"sse"}}), sid)
	if strings.Contains(body, `data-search-commits-note`) {
		t.Errorf("a non-SHA query shows the commits note:\n%s", body)
	}
}
