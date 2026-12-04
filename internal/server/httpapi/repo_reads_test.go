package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// readsFixture is alice/site, private, with this history:
//
//	main:    c1 (README.md, src/foo.go, src/bar/baz.go) <- c2 (src/foo.go)
//	feature: c1 <- f1 (README.md, docs/guide.md)
//	user/topic: f1 <- t1 (docs/guide.md)
//	orphan:  o1, sharing no history with the rest
//
// so main...feature is f1 alone, while main..feature also undoes c2.
type readsFixture struct {
	ts                  *httptest.Server
	bare                string
	c1, c2, f1          string
	when1, when2, when3 time.Time
}

func newReadsFixture(t *testing.T) readsFixture {
	t.Helper()
	alice, bob := aliceUser(), bobUser()
	rec := registry.Repo{
		ID:         repotest.ID("alice", "site"),
		Namespace:  "alice",
		Name:       "site",
		OwnerULID:  alice.ULID,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Visibility: registry.VisibilityPrivate,
	}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob}, []registry.Repo{rec})
	bare := registeredBare(t, srv, "alice", "site")
	if err := os.RemoveAll(bare); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	f := readsFixture{ts: ts, bare: bare}
	f.when1 = time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	f.when2 = f.when1.Add(time.Hour)
	f.when3 = f.when1.Add(2 * time.Hour)
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{
			Ref: "refs/heads/main", Message: "initial fixture", Ident: "Ada <ada@example.com>", When: f.when1,
			Files: map[string]string{
				"README.md":      "# fixture\n",
				"src/foo.go":     "package foo\n\nfunc Foo() string { return \"foo\" }\n",
				"src/bar/baz.go": "package bar\n\nfunc Baz() string { return foo.Foo() }\n",
			},
		},
		gittest.Commit{
			Ref: "refs/heads/main", Parent: gittest.Mark(1), Message: "foo: louder", Ident: "Bo <bo@example.com>", When: f.when2,
			Files: map[string]string{"src/foo.go": "package foo\n\nfunc Foo() string { return \"FOO\" }\n"},
		},
		gittest.Commit{
			Ref: "refs/heads/feature", Parent: gittest.Mark(1), Message: "docs: guide", Ident: "Cy <cy@example.com>", When: f.when3,
			Files: map[string]string{"README.md": "# fixture\n\nSee docs.\n", "docs/guide.md": "Call Foo.\n"},
		},
		gittest.Commit{
			Ref: "refs/heads/user/topic", Parent: gittest.Mark(3), Message: "docs: twice", When: f.when3,
			Files: map[string]string{"docs/guide.md": "Call Foo twice.\n"},
		},
		gittest.Commit{Ref: "refs/heads/orphan", Message: "orphan", When: f.when3, Files: map[string]string{"x": "x\n"}},
	)
	f.c1, f.c2, f.f1 = ids[0], ids[1], ids[2]
	return f
}

// getJSON GETs path as alice, checks the status and decodes the body into
// out (nil skips decoding).
func (f readsFixture) getJSON(t *testing.T, path string, wantStatus int, out any) {
	t.Helper()
	res := doAuthGET(t, f.ts, path, aliceToken)
	defer res.Body.Close()
	if res.StatusCode != wantStatus {
		t.Fatalf("GET %s: status = %d, want %d", path, res.StatusCode, wantStatus)
	}
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			t.Fatalf("GET %s: decode: %v", path, err)
		}
	}
}

// errCode GETs path as alice and returns the error envelope's code.
func (f readsFixture) errCode(t *testing.T, path string, wantStatus int) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	f.getJSON(t, path, wantStatus, &body)
	return body.Error.Code
}

func TestRepoSearch(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	var got searchResponse
	f.getJSON(t, "/api/v1/repos/alice/site/search?q=Foo", http.StatusOK, &got)
	if got.Rev != "main" || got.ResolvedSHA != f.c2 || got.Query != "Foo" {
		t.Fatalf("rev/sha/query = %q %q %q, want main %s Foo", got.Rev, got.ResolvedSHA, got.Query, f.c2)
	}
	if got.FileCount != 2 || len(got.Files) != 2 {
		t.Fatalf("files = %+v, want baz.go and foo.go", got.Files)
	}
	if got.Files[0].Path != "src/bar/baz.go" || got.Files[1].Path != "src/foo.go" {
		t.Fatalf("paths = %q, %q", got.Files[0].Path, got.Files[1].Path)
	}
	// Case-insensitive by default: "package foo" matches too.
	lines := got.Files[1].Lines
	if len(lines) != 2 {
		t.Fatalf("foo.go lines = %+v, want 2", lines)
	}
	line := lines[1]
	if line.Line != 3 || line.Text != `func Foo() string { return "FOO" }` || len(line.Ranges) == 0 {
		t.Fatalf("foo.go line = %+v", line)
	}
}

func TestRepoSearchOptions(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	var got searchResponse
	// An older rev, case-sensitive, limited to one path glob.
	f.getJSON(t, "/api/v1/repos/alice/site/search?q=foo&rev="+f.c1+"&case=1&paths=src/foo.go", http.StatusOK, &got)
	if got.ResolvedSHA != f.c1 || len(got.Files) != 1 || got.Files[0].Path != "src/foo.go" {
		t.Fatalf("got %+v", got)
	}
	// "package foo" and the "foo" string literal, case-sensitive.
	if n := len(got.Files[0].Lines); n != 2 {
		t.Fatalf("lines = %d, want 2: %+v", n, got.Files[0].Lines)
	}

	f.getJSON(t, "/api/v1/repos/alice/site/search?q=Fo%2B%5C(&regex=1", http.StatusOK, &got)
	if got.MatchCount != 2 {
		t.Fatalf("regex match count = %d, want 2", got.MatchCount)
	}

	f.getJSON(t, "/api/v1/repos/alice/site/search?q=o&limit=1", http.StatusOK, &got)
	if got.MatchCount != 1 || !got.Truncated {
		t.Fatalf("limit=1: match count %d truncated %v", got.MatchCount, got.Truncated)
	}
}

func TestRepoSearchErrors(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	for _, tc := range []struct {
		path   string
		status int
		code   string
	}{
		{"/api/v1/repos/alice/site/search", 400, "bad_request"},
		{"/api/v1/repos/alice/site/search?q=x&limit=0", 400, "bad_request"},
		{"/api/v1/repos/alice/site/search?q=(&regex=1", 400, "invalid_query"},
		{"/api/v1/repos/alice/site/search?q=x&rev=nope", 404, "unknown_rev"},
	} {
		if code := f.errCode(t, tc.path, tc.status); code != tc.code {
			t.Errorf("GET %s: code = %q, want %q", tc.path, code, tc.code)
		}
	}
}

func TestRepoSymbols(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	var got symbolsResponse
	f.getJSON(t, "/api/v1/repos/alice/site/symbols?q=foo", http.StatusOK, &got)
	if got.Rev != "main" || got.ResolvedSHA != f.c2 || got.Total != 1 || len(got.Symbols) != 1 {
		t.Fatalf("got %+v", got)
	}
	if sym := got.Symbols[0]; sym != (symbolResult{Name: "Foo", Kind: "func", Path: "src/foo.go", Line: 3}) {
		t.Fatalf("symbol = %+v", sym)
	}
	if code := f.errCode(t, "/api/v1/repos/alice/site/symbols", 400); code != "bad_request" {
		t.Errorf("missing q: code = %q", code)
	}
}

func TestRepoReferences(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	var got referencesResponse
	f.getJSON(t, "/api/v1/repos/alice/site/references?name=Foo&path=src/bar/baz.go", http.StatusOK, &got)
	if got.Name != "Foo" || got.ResolvedSHA != f.c2 {
		t.Fatalf("got %+v", got)
	}
	if len(got.Definitions) != 1 || got.Definitions[0].Path != "src/foo.go" || got.Definitions[0].Line != 3 {
		t.Fatalf("definitions = %+v", got.Definitions)
	}
	if got.UseCount != 1 || len(got.Files) != 1 || got.Files[0].Path != "src/bar/baz.go" || got.Files[0].Uses[0].Line != 3 {
		t.Fatalf("uses = %+v", got.Files)
	}
	for _, tc := range []struct{ path, code string }{
		{"/api/v1/repos/alice/site/references", "bad_request"},
		{"/api/v1/repos/alice/site/references?name=a-b", "bad_request"},
		{"/api/v1/repos/alice/site/references?name=Foo&line=0", "bad_request"},
		{"/api/v1/repos/alice/site/references?name=Foo&path=../x", "invalid_path"},
	} {
		if code := f.errCode(t, tc.path, 400); code != tc.code {
			t.Errorf("GET %s: code = %q, want %q", tc.path, code, tc.code)
		}
	}
}

func TestRepoLog(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	var got logResponse
	f.getJSON(t, "/api/v1/repos/alice/site/log", http.StatusOK, &got)
	if got.Rev != "main" || got.ResolvedSHA != f.c2 || got.More || len(got.Commits) != 2 {
		t.Fatalf("got %+v", got)
	}
	want := logCommit{SHA: f.c2, AuthorName: "Bo", CommittedAt: f.when2.Format(time.RFC3339), Subject: "foo: louder"}
	if got.Commits[0] != want || got.Commits[1].SHA != f.c1 {
		t.Fatalf("commits = %+v, want %+v first", got.Commits, want)
	}

	f.getJSON(t, "/api/v1/repos/alice/site/log?rev=feature&limit=1", http.StatusOK, &got)
	if got.Rev != "feature" || len(got.Commits) != 1 || got.Commits[0].SHA != f.f1 || !got.More {
		t.Fatalf("feature limit=1: %+v", got)
	}

	// A path filter: only c2 touched src/foo.go after c1 added it.
	f.getJSON(t, "/api/v1/repos/alice/site/log?path=src/foo.go&limit=1", http.StatusOK, &got)
	if got.Path != "src/foo.go" || len(got.Commits) != 1 || got.Commits[0].SHA != f.c2 || !got.More {
		t.Fatalf("path log: %+v", got)
	}
	f.getJSON(t, "/api/v1/repos/alice/site/log?path=README.md", http.StatusOK, &got)
	if len(got.Commits) != 1 || got.Commits[0].SHA != f.c1 || got.More {
		t.Fatalf("README log on main: %+v", got)
	}

	for _, tc := range []struct {
		path   string
		status int
		code   string
	}{
		{"/api/v1/repos/alice/site/log?rev=nope", 404, "unknown_rev"},
		{"/api/v1/repos/alice/site/log?limit=x", 400, "bad_request"},
		{"/api/v1/repos/alice/site/log?path=src/../x", 400, "invalid_path"},
	} {
		if code := f.errCode(t, tc.path, tc.status); code != tc.code {
			t.Errorf("GET %s: code = %q, want %q", tc.path, code, tc.code)
		}
	}
}

func TestRepoCompare(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	var got compareResponse
	f.getJSON(t, "/api/v1/repos/alice/site/compare/main...feature", http.StatusOK, &got)
	if got.Base != "main" || got.Head != "feature" || got.BaseSHA != f.c2 || got.HeadSHA != f.f1 {
		t.Fatalf("sides = %+v", got)
	}
	if !got.ThreeDot || got.DiffBase != f.c1 || got.Truncated {
		t.Fatalf("three_dot %v diff_base %s truncated %v, want true %s false", got.ThreeDot, got.DiffBase, got.Truncated, f.c1)
	}
	if len(got.Files) != 2 || got.Files[0].Path != "README.md" || got.Files[1].Path != "docs/guide.md" {
		t.Fatalf("files = %+v", got.Files)
	}
	readme, guide := got.Files[0], got.Files[1]
	if readme.Status != "M" || readme.Added != 2 || readme.Removed != 0 || guide.Status != "A" {
		t.Fatalf("rows = %+v / %+v", readme, guide)
	}
	if !strings.HasPrefix(readme.Patch, "diff --git a/README.md b/README.md\n") || !strings.Contains(readme.Patch, "+See docs.\n") {
		t.Fatalf("README patch = %q", readme.Patch)
	}

	// Two dots diff the tips directly, so main's own change shows up undone.
	f.getJSON(t, "/api/v1/repos/alice/site/compare/main..feature?patch=0", http.StatusOK, &got)
	if got.ThreeDot || got.DiffBase != f.c2 || len(got.Files) != 3 || got.Files[2].Path != "src/foo.go" || got.Files[2].Patch != "" {
		t.Fatalf("two-dot = %+v", got)
	}

	// One file, between two branches, one of them with a slash.
	f.getJSON(t, "/api/v1/repos/alice/site/compare/feature...user/topic?path=docs/guide.md", http.StatusOK, &got)
	if got.Head != "user/topic" || len(got.Files) != 1 || !strings.Contains(got.Files[0].Patch, "+Call Foo twice.\n") {
		t.Fatalf("one file = %+v", got)
	}

	for _, tc := range []struct {
		path   string
		status int
		code   string
	}{
		{"/api/v1/repos/alice/site/compare/main", 400, "invalid_compare"},
		{"/api/v1/repos/alice/site/compare/...feature", 400, "invalid_compare"},
		{"/api/v1/repos/alice/site/compare/main...nope", 404, "unknown_rev"},
		{"/api/v1/repos/alice/site/compare/main...orphan", 400, "no_merge_base"},
		{"/api/v1/repos/alice/site/compare/main...feature?path=src/foo.go", 404, "file_not_in_diff"},
		{"/api/v1/repos/alice/site/compare/main...feature?path=../x", 400, "invalid_path"},
	} {
		if code := f.errCode(t, tc.path, tc.status); code != tc.code {
			t.Errorf("GET %s: code = %q, want %q", tc.path, code, tc.code)
		}
	}
}

// Past compareMaxPatchFiles files, the rest are listed without a patch
// and the response says it was cut.
func TestRepoCompareCapsPatches(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	files := map[string]string{}
	for i := range compareMaxPatchFiles + 1 {
		files[fmt.Sprintf("many/f%03d.txt", i)] = "x\n"
	}
	gittest.WriteCommits(t, f.bare, gittest.Commit{Ref: "refs/heads/many", Parent: f.c2, Message: "many", Files: files})
	var got compareResponse
	f.getJSON(t, "/api/v1/repos/alice/site/compare/main...many", http.StatusOK, &got)
	if len(got.Files) != compareMaxPatchFiles+1 || !got.Truncated {
		t.Fatalf("files %d truncated %v", len(got.Files), got.Truncated)
	}
	if got.Files[compareMaxPatchFiles-1].Patch == "" || !got.Files[compareMaxPatchFiles].PatchOmitted || got.Files[compareMaxPatchFiles].Patch != "" {
		t.Fatalf("last two rows = %+v", got.Files[compareMaxPatchFiles-1:])
	}
}

// The content reads sit behind the repo read gate: a signed-in non-reader
// gets the same 404 as for a repo that does not exist.
func TestRepoContentReadsNeedRead(t *testing.T) {
	t.Parallel()
	f := newReadsFixture(t)
	for _, path := range []string{
		"/api/v1/repos/alice/site/search?q=Foo",
		"/api/v1/repos/alice/site/symbols?q=Foo",
		"/api/v1/repos/alice/site/references?name=Foo",
		"/api/v1/repos/alice/site/log",
		"/api/v1/repos/alice/site/compare/main...feature",
	} {
		res := doAuthGET(t, f.ts, path, bobToken)
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s as bob: status = %d, want 404", path, res.StatusCode)
		}
	}
}
