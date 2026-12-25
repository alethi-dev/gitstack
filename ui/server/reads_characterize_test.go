package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/snaptest"
)

// These tests pin the JSON answers of code search and references over the
// diffs fixture, and the git processes behind them. TestReadPages checks the
// same fixture's pages.

type readsEnv struct {
	base string
	sid  string
	fx   reviewfixture.DiffsRepo
}

// readsNow is the clock the History pages render against.
var readsNow = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

func newReadsEnv(t *testing.T, ns string) *readsEnv {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		// History's activity strip spans the days up to now.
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
	return &readsEnv{base: hs.URL, sid: sid, fx: fx}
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

// TestCharacterizeCodeSearchAnswers pins the JSON the code search and
// references endpoints answer with, which the code browser and the diff
// viewer read. The golden holds one answer per line; regenerate it with
// -update only for an intended change.
func TestCharacterizeCodeSearchAnswers(t *testing.T) {
	t.Parallel()
	e := newReadsEnv(t, "acme")
	const search, references = "/acme/diffs/-/code-search", "/acme/diffs/-/references"
	requests := []struct {
		name, path string
		params     url.Values
	}{
		{"code_search", search, url.Values{"q": {"total"}}},
		{"code_search_regex", search, url.Values{"q": {`help\w+`}, "regex": {"1"}, "paths": {"*.go"}, "limit": {"2"}, "rev": {"feat"}}},
		{"code_search_word_case", search, url.Values{"q": {"Greeter"}, "word": {"1"}, "case": {"1"}}},
		{"code_search_bad", search, url.Values{"q": {"("}, "regex": {"1"}}},
		{"code_search_unknown_rev", search, url.Values{"q": {"x"}, "rev": {"nope"}}},
		{"references_helper", references, url.Values{"name": {"helper"}, "path": {"main.go"}, "line": {"37"}, "call": {"1"}}},
		{"references_local", references, url.Values{"name": {"total"}, "path": {"main.go"}, "line": {"31"}, "tokens": {"1"}}},
		{"references_member", references, url.Values{"name": {"count"}, "path": {"main.go"}, "line": {"18"}, "member": {"1"}, "qual": {"g"}, "tokens": {"defs"}}},
		{"references_plain", references, url.Values{"name": {"Greeter"}, "tokens": {"1"}}},
	}
	var lines []string
	for _, r := range requests {
		status, _, body := e.get(t, r.path+"?"+r.params.Encode(), nil)
		lines = append(lines, fmt.Sprintf("  %q: {\"status\": %d, \"body\": %s}", r.name, status, strings.TrimSpace(body)))
	}
	snaptest.AssertSnapshot(t, []byte("{\n"+strings.Join(lines, ",\n")+"\n}\n"), "characterize_code_search.json")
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
