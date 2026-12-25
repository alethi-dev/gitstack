package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/ui"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/snaptest"
)

// These tests pin the pages and JSON the web UI serves from the diffs
// fixture (review, branch, uncovered, commit, history, settings pages, the
// code search, references and navbar search answers), byte for byte after
// normalizing relative times and built asset names, and the git processes
// behind code search, so moving their reads behind the gitserver boundary
// changes neither.
// Regenerate with -update only for an intended change.

type readsEnv struct {
	base string
	sid  string
	fx   reviewfixture.DiffsRepo
	opts uiserver.Options
}

// readsNow is the clock the History page goldens were recorded at.
var readsNow = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

func newReadsEnv(t *testing.T, ns string) *readsEnv {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		// History's activity bar spans the days up to now: pin now so the
		// page goldens don't shift at midnight.
		o.HistoryNow = func() time.Time { return readsNow }
	})
	fx := reviewfixture.BuildDiffs(t, opts.RepoRoot, ns)
	for ulid, handle := range map[string]string{
		reviewfixture.Owner:    reviewfixture.OwnerHandle,
		reviewfixture.Writer:   reviewfixture.WriterHandle,
		reviewfixture.Reviewer: reviewfixture.ReviewerHandle,
	} {
		if err := opts.Users.Add(context.Background(), users.User{ULID: ulid, Handle: handle, DisplayName: strings.ToUpper(handle), CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := opts.Repos.Create(context.Background(), fx.Rec); err != nil {
		t.Fatal(err)
	}
	sid := "characterize-session"
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: reviewfixture.Owner, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	return &readsEnv{base: hs.URL, sid: sid, fx: fx, opts: opts}
}

func (e *readsEnv) get(t *testing.T, path string, header map[string]string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.base+path, nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: e.sid})
	for k, v := range header {
		req.Header.Set(k, v)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}

// relTimeRE matches the relative times pages print ("5m ago", "4 months
// ago", "just now"), which move with the wall clock.
var relTimeRE = regexp.MustCompile(`\b(\d+ ?(s|m|h|d|w|mo|y|sec|secs|min|mins|hr|hrs|second|seconds|minute|minutes|hour|hours|day|days|week|weeks|month|months|year|years)|an? (second|minute|hour|day|week|month|year)) ago\b|\bjust now\b|\byesterday\b`)

// testOriginRE matches the test server's origin, whose port changes every
// run; absolute URLs (canonical, og:url) carry it.
var testOriginRE = regexp.MustCompile(`http://127\.0\.0\.1:\d+`)

// modulePreloadRE matches the vite modulepreload links a built UI bundle
// adds to a page. CI builds the bundle before the Go tests; local runs
// often have none, or an older one, so pages are compared in the unbuilt
// form.
var modulePreloadRE = regexp.MustCompile(`<link rel="modulepreload" href="/static/dist/[^"]*">`)

// unhashAssets turns each content-hashed file the embedded vite manifest
// names ("diff-viewer-D3fnANDJ.js") back into the plain name an unbuilt
// checkout serves ("diff-viewer.js"). It touches only files the bundle
// built: guessing the hash from the name alone would read the "-overview"
// of an unbuilt "stack-overview.js" as one.
var unhashAssets = sync.OnceValue(func() *strings.Replacer {
	f, err := ui.StaticFS.Open("static/dist/.vite/manifest.json")
	if err != nil {
		return strings.NewReplacer()
	}
	defer f.Close()
	var entries map[string]struct {
		File string `json:"file"`
	}
	if err := json.NewDecoder(f).Decode(&entries); err != nil {
		return strings.NewReplacer()
	}
	hash := regexp.MustCompile(`-[A-Za-z0-9_-]{8}\.js$`)
	var pairs []string
	for _, e := range entries {
		pairs = append(pairs, "/static/dist/"+e.File, "/static/dist/"+hash.ReplaceAllString(e.File, ".js"))
	}
	return strings.NewReplacer(pairs...)
})

func normalizePage(body string) string {
	body = testOriginRE.ReplaceAllString(body, "http://ORIGIN")
	body = modulePreloadRE.ReplaceAllString(body, "")
	body = unhashAssets().Replace(body)
	return relTimeRE.ReplaceAllString(body, "REL_TIME")
}

// TestCharacterizeReadPages pins every page and fragment whose reads move.
func TestCharacterizeReadPages(t *testing.T) {
	t.Parallel()
	e := newReadsEnv(t, "acme")
	c := e.fx.Commits
	repo := "/acme/diffs"
	q := func(v url.Values) string { return "?" + v.Encode() }
	hx := map[string]string{"HX-Request": "true", "HX-Target": "history-results"}
	pages := []struct {
		name, path string
		header     map[string]string
	}{
		{"review_r1", repo + "/reviews/R1/2", nil},
		{"review_r1_latest", repo + "/reviews/R1", nil},
		{"review_r1_patchset1", repo + "/reviews/R1/2" + q(url.Values{"base": {"patchset:1"}}), nil},
		{"review_r1_ps1", repo + "/reviews/R1/1", nil},
		{"review_r2", repo + "/reviews/R2/1", nil},
		{"review_r3", repo + "/reviews/R3/1", nil},
		{"review_r6_clash", repo + "/reviews/R6/2" + q(url.Values{"base": {"patchset:1"}}), nil},
		{"review_bad_base", repo + "/reviews/R1/2" + q(url.Values{"base": {"nope"}}), nil},
		{"branch_feat", repo + "/branches/feat", nil},
		{"uncovered_feat", repo + "/branches/feat/uncovered", nil},
		{"uncovered_pr", repo + "/branches/pr/uncovered", nil},
		{"commit_a1", repo + "/commit/" + c["a1"], nil},
		{"commit_root", repo + "/commit/" + c["m0"], nil},
		{"commit_merge", repo + "/commit/" + c["g1"], nil},
		{"commit_bogus", repo + "/commit/bogus", nil},
		{"history_commits", repo + "/history/commits", nil},
		{"history_commits_feat_path", repo + "/history/commits" + q(url.Values{"branch": {"feat"}, "path": {"main.go"}}), nil},
		{"history_commits_bad_branch", repo + "/history/commits" + q(url.Values{"branch": {"nope"}}), nil},
		{"history_commits_live_jump", repo + "/history/commits" + q(url.Values{"branch": {"feat"}, "q": {c["a1"][:7]}}), hx},
		{"history_commits_jump", repo + "/history/commits" + q(url.Values{"branch": {"feat"}, "q": {c["a1"][:7]}, "jump": {"1"}}), nil},
		{"history_reviews", repo + "/history" + q(url.Values{"branch": {"feat"}}), nil},
		{"history_paths", repo + "/history/paths" + q(url.Values{"branch": {"feat"}, "pq": {"ma"}}), nil},
		{"last_change", repo + "/-/last-change" + q(url.Values{"rev": {"feat"}, "path": {"main.go"}, "branch": {"feat"}}), nil},
		{"last_change_root", repo + "/-/last-change" + q(url.Values{"rev": {c["u1"]}}), nil},
		{"preview_ok", repo + "/reviews/from-branches/preview" + q(url.Values{"base": {"main"}, "compare": {"delta"}}), nil},
		{"preview_stacked", repo + "/reviews/from-branches/preview" + q(url.Values{"base": {"main"}, "compare": {"feat"}}), nil},
		{"settings", repo + "/settings", nil},
		{"repo_home_missing", "/acme/nope", nil},
		{"stacks_missing", "/acme/nope/stacks", nil},
		{"code_search", repo + "/-/code-search" + q(url.Values{"q": {"total"}}), nil},
		{"code_search_regex", repo + "/-/code-search" + q(url.Values{"q": {`help\w+`}, "regex": {"1"}, "paths": {"*.go"}, "limit": {"2"}, "rev": {"feat"}}), nil},
		{"code_search_word_case", repo + "/-/code-search" + q(url.Values{"q": {"Greeter"}, "word": {"1"}, "case": {"1"}}), nil},
		{"code_search_bad", repo + "/-/code-search" + q(url.Values{"q": {"("}, "regex": {"1"}}), nil},
		{"code_search_unknown_rev", repo + "/-/code-search" + q(url.Values{"q": {"x"}, "rev": {"nope"}}), nil},
		{"references_helper", repo + "/-/references" + q(url.Values{"name": {"helper"}, "path": {"main.go"}, "line": {"37"}, "call": {"1"}}), nil},
		{"references_local", repo + "/-/references" + q(url.Values{"name": {"total"}, "path": {"main.go"}, "line": {"31"}, "tokens": {"1"}}), nil},
		{"references_member", repo + "/-/references" + q(url.Values{"name": {"count"}, "path": {"main.go"}, "line": {"18"}, "member": {"1"}, "qual": {"g"}, "tokens": {"defs"}}), nil},
		{"references_plain", repo + "/-/references" + q(url.Values{"name": {"Greeter"}, "tokens": {"1"}}), nil},
		{"nav_code", "/-/nav/code" + q(url.Values{"repo": {"acme/diffs"}, "rev": {"main"}, "q": {"total"}}), nil},
		{"nav_code_bad", "/-/nav/code" + q(url.Values{"repo": {"acme/diffs"}, "q": {"("}, "regex": {"1"}}), nil},
		{"nav_code_preview", "/-/nav/code/preview" + q(url.Values{"repo": {"acme/diffs"}, "rev": {"main"}, "path": {"main.go"}, "line": {"31"}, "q": {"total"}}), nil},
		{"nav_code_preview_missing", "/-/nav/code/preview" + q(url.Values{"repo": {"acme/diffs"}, "rev": {"main"}, "path": {"nope.go"}, "line": {"1"}}), nil},
		{"nav_code_preview_binary", "/-/nav/code/preview" + q(url.Values{"repo": {"acme/diffs"}, "rev": {"main"}, "path": {"logo.png"}, "line": {"1"}}), nil},
		{"nav_search", "/-/nav/search" + q(url.Values{"repo": {"acme/diffs"}, "rev": {"main"}, "q": {"greet"}}), nil},
		{"nav_search_files", "/-/nav/search" + q(url.Values{"repo": {"acme/diffs"}, "rev": {"feat"}, "q": {"name"}}), nil},
		{"nav_search_sha", "/-/nav/search" + q(url.Values{"repo": {"acme/diffs"}, "q": {c["a1"][:7]}}), nil},
		{"nav_search_goto_branch", "/-/nav/search" + q(url.Values{"repo": {"acme/diffs"}, "q": {"go to feat"}}), nil},
		{"nav_search_bad_repo", "/-/nav/search" + q(url.Values{"repo": {"acme/no..pe"}, "q": {"x"}}), nil},
	}
	for _, p := range pages {
		status, h, body := e.get(t, p.path, p.header)
		out := "status: " + strconv.Itoa(status) + "\n"
		if loc := h.Get("Location"); loc != "" {
			out += "location: " + loc + "\n"
		}
		out += "\n" + normalizePage(body)
		snaptest.AssertSnapshot(t, []byte(out), "characterize_page_"+p.name+".html")
	}
}

// TestCharacterizeSearchGitCost pins the git processes behind code search,
// references and the navbar's code preview, cold and warm.
func TestCharacterizeSearchGitCost(t *testing.T) {
	e := newReadsEnv(t, "scost")
	count := fixtures.CountGit(t, e.fx.Rec.ID, e.fx.Bare)
	repo := "/scost/diffs"
	steps := []struct {
		name string
		path string
		max  int
	}{
		{"code search cold", repo + "/-/code-search?q=total", 3},
		{"code search warm", repo + "/-/code-search?q=helper", 0},
		{"references cold", repo + "/-/references?name=total&path=main.go&line=31&tokens=1", 0},
		{"references warm", repo + "/-/references?name=total&path=main.go&line=31&tokens=1", 0},
		{"nav preview", "/-/nav/code/preview?repo=scost/diffs&rev=main&path=main.go&line=31&q=total", 0},
		{"nav search", "/-/nav/search?repo=scost/diffs&rev=main&q=greet", 5},
		{"last change", repo + "/-/last-change?rev=main&path=main.go", 3},
	}
	for _, st := range steps {
		status, _, body := e.get(t, st.path, nil)
		if status != http.StatusOK {
			t.Fatalf("%s: %d %s", st.name, status, body)
		}
		got := count()
		t.Logf("%s: %d git processes", st.name, len(got))
		if len(got) > st.max {
			t.Errorf("%s: %d git processes; want at most %d:\n%s", st.name, len(got), st.max, strings.Join(got, "\n"))
		}
	}
}
