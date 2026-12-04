package server_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
)

func navCodeURL(base string, v url.Values) string {
	return base + "/-/nav/code?" + v.Encode()
}

func navPreviewURL(base string, v url.Values) string {
	return base + "/-/nav/code/preview?" + v.Encode()
}

// The code matches list: every match grouped by file, each row a link to
// the file at its line, the count swapped into the footer out of band.
func TestNavCode_ListsMatchesByFile(t *testing.T) {
	t.Parallel()
	base, sid, _, _ := navCodeFixture(t)
	status, body := navGet(t, navCodeURL(base, url.Values{"q": {"highlight"}, "repo": {"alice/code"}}), sid)
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, body)
	}
	assertSearchFragment(t, body)
	assertContainsEach(t, body,
		`data-code-file="ui/highlight.go"`,
		`data-code-file="web/hl.ts"`,
		`href="/alice/code/blob/main/ui/highlight.go#L5"`,
		`data-code-path="ui/highlight.go" data-code-line="5"`,
		`id="global-search-code-count" hx-swap-oob="true"`,
		`8 matches in 3 files`,
		// File text is escaped.
		`&lt;script&gt;alert(1)&lt;/script&gt;`,
	)
	if n := strings.Count(body, `data-code-item`); n != 8 {
		t.Errorf("rows = %d; want 8", n)
	}
}

func TestNavCode_Options(t *testing.T) {
	t.Parallel()
	base, sid, _, _ := navCodeFixture(t)
	count := func(v url.Values) (int, string) {
		t.Helper()
		v.Set("repo", "alice/code")
		_, body := navGet(t, navCodeURL(base, v), sid)
		return strings.Count(body, `data-code-item`), body
	}
	cases := []struct {
		v    url.Values
		want int
	}{
		// Match case: only "Highlight" as written.
		{url.Values{"q": {"Highlight"}, "case": {"1"}}, 2},
		// Whole word: highlight alone, not highlightLines or HIGHLIGHT_.
		{url.Values{"q": {"highlight"}, "word": {"1"}}, 3},
		// RE2.
		{url.Values{"q": {`highlight\w+\(`}, "regex": {"1"}}, 2},
		// Paths: include globs, "-" excludes, comma or space separated.
		{url.Values{"q": {"highlight"}, "paths": {"ui/**"}}, 4},
		{url.Values{"q": {"highlight"}, "paths": {"-*.ts"}}, 4},
		{url.Values{"q": {"highlight"}, "paths": {"ui/** -ui/lines.go"}}, 3},
		{url.Values{"q": {"highlight"}, "paths": {"web/*,ui/lines.go"}}, 5},
	}
	for _, c := range cases {
		if n, body := count(c.v); n != c.want {
			t.Errorf("%v: %d rows; want %d:\n%s", c.v, n, c.want, body)
		}
	}
	// A pattern or filter the engine refuses says why.
	_, body := count(url.Values{"q": {"(unclosed"}, "regex": {"1"}})
	assertContainsEach(t, body, `data-code-error`, `Invalid pattern: `)
	_, body = count(url.Values{"q": {"x"}, "paths": {"[z"}})
	assertContainsEach(t, body, `data-code-error`, `Invalid path filter: `)
	_, body = count(url.Values{"q": {"zzzz"}})
	assertContainsEach(t, body, `data-code-empty`, `No code matching &#34;zzzz&#34;`)
	_, body = count(url.Values{"q": {"  "}})
	assertContainsEach(t, body, `data-code-hint`)
}

// The preview: about fifteen lines around the match, highlighted, the
// matches marked, the enclosing function named, and an Open link.
func TestNavCode_Preview(t *testing.T) {
	t.Parallel()
	base, sid, _, _ := navCodeFixture(t)
	status, body := navGet(t, navPreviewURL(base, url.Values{
		"repo": {"alice/code"}, "path": {"ui/highlight.go"}, "line": {"6"}, "q": {"highlight"},
	}), sid)
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, body)
	}
	assertSearchFragment(t, body)
	preview := htmltest.Parse(t, body)
	preview.Assert(
		`[data-preview-code] > [data-preview-current]`,
		`a[href="/alice/code/blob/main/ui/highlight.go#L6"][data-preview-open]`,
		// Highlighted (the highlighter's token classes) and marked.
		`[data-preview-code] .ts-keyword`,
		`[data-preview-code] mark`,
	)
	preview.AssertText(`[data-preview-func]`, "in Highlight")
	if n := preview.Count(`[data-preview-code] > div`); n != 7 {
		t.Errorf("preview lines = %d; want the file's 7", n)
	}

	// File text is escaped in the preview too.
	_, body = navGet(t, navPreviewURL(base, url.Values{
		"repo": {"alice/code"}, "path": {"ui/lines.go"}, "line": {"3"}, "q": {"alert"},
	}), sid)
	assertSearchFragment(t, body)
	assertContainsEach(t, body, `&lt;script&gt;`)

	for path, note := range map[string]string{
		"ui/gone.go":   "not on this branch",
		"../../etc/pw": "not on this branch",
	} {
		_, body = navGet(t, navPreviewURL(base, url.Values{"repo": {"alice/code"}, "path": {path}, "line": {"1"}}), sid)
		assertContainsEach(t, body, `data-preview-note`, note)
	}
	for _, v := range []url.Values{
		{"repo": {"alice/code"}, "path": {"ui/highlight.go"}, "line": {"0"}},
		{"repo": {"alice/code"}, "path": {""}, "line": {"1"}},
	} {
		if status, _ := navGet(t, navPreviewURL(base, v), sid); status != http.StatusBadRequest {
			t.Errorf("%v: status %d; want 400", v, status)
		}
	}
}

// Both endpoints are signed-in only, and gate the repo like the quick
// search: a private repo the viewer cannot read is a 404.
func TestNavCode_Gated(t *testing.T) {
	t.Parallel()
	base, sid, _, opts := navCodeFixture(t)
	for _, u := range []string{
		navCodeURL(base, url.Values{"q": {"highlight"}, "repo": {"alice/code"}}),
		navPreviewURL(base, url.Values{"repo": {"alice/code"}, "path": {"ui/highlight.go"}, "line": {"1"}}),
	} {
		if status, _ := navGet(t, u, ""); status != http.StatusUnauthorized {
			t.Errorf("signed out %s = %d; want 401", u, status)
		}
	}
	// bob has no grant on alice's private repo.
	bobID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: bobID, Handle: "bob", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	bobSID := randID(t)
	opts.Sessions.Put(context.Background(), bobSID, sessions.Session{UserULID: bobID, CSRFToken: "csrf-bob", ExpiresAt: time.Now().Add(time.Hour)})
	for _, u := range []string{
		navCodeURL(base, url.Values{"q": {"highlight"}, "repo": {"alice/code"}}),
		navPreviewURL(base, url.Values{"repo": {"alice/code"}, "path": {"ui/highlight.go"}, "line": {"1"}}),
	} {
		status, body := navGet(t, u, bobSID)
		if status != http.StatusNotFound || strings.Contains(body, "highlight") {
			t.Errorf("bob %s = %d; want a bare 404:\n%s", u, status, body)
		}
	}
	if status, _ := navGet(t, navCodeURL(base, url.Values{"q": {"x"}}), sid); status != http.StatusBadRequest {
		t.Errorf("no repo = %d; want 400", status)
	}
}
