package reporead

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func TestParseRevPath(t *testing.T) {
	for _, tc := range []struct{ in, rev, path string }{
		{"main:src/auth.go", "main", "src/auth.go"},
		{"main", "main", ""},
		{"main:", "main", ""},
		{"user/topic:/docs/", "user/topic", "docs"},
		{"HEAD~2:a:b", "HEAD~2", "a:b"},
	} {
		rev, path, err := ParseRevPath(tc.in)
		if err != nil || rev != tc.rev || path != tc.path {
			t.Errorf("ParseRevPath(%q) = %q, %q, %v; want %q, %q", tc.in, rev, path, err, tc.rev, tc.path)
		}
	}
	if _, _, err := ParseRevPath(":src"); err == nil {
		t.Error("ParseRevPath(:src) accepted a missing rev")
	}
}

func TestCheckCompareSpec(t *testing.T) {
	for _, ok := range []string{"main...fix", "main..fix", "main...user/topic", "abc123..def456"} {
		if err := CheckCompareSpec(ok); err != nil {
			t.Errorf("CheckCompareSpec(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"main", "...fix", "main..", "main...", ""} {
		if err := CheckCompareSpec(bad); err == nil {
			t.Errorf("CheckCompareSpec(%q) accepted", bad)
		}
	}
}

// fakeServer answers every request with status and body, recording the
// request URIs and bearer tokens it saw.
type fakeServer struct {
	uris, tokens []string
	status       int
	body         string
}

func (f *fakeServer) start(t *testing.T) *Client {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.uris = append(f.uris, r.URL.RequestURI())
		f.tokens = append(f.tokens, r.Header.Get("Authorization"))
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(f.body))
	}))
	t.Cleanup(ts.Close)
	return New(&config.Config{Server: ts.URL, Token: "tok"}, "acme", "web")
}

// Each read asks for the route and parameters the server serves, with
// branch names and paths escaped so a slash or space survives.
func TestClientRequests(t *testing.T) {
	f := &fakeServer{status: 200, body: "{}"}
	c := f.start(t)
	ctx := context.Background()
	steps := []struct {
		run  func() error
		want string
	}{
		{func() error { _, err := c.Ls(ctx, "user/topic", ""); return err },
			"/api/v1/repos/acme/web/tree/user%2Ftopic/"},
		{func() error { _, err := c.Ls(ctx, "main", "src/my dir"); return err },
			"/api/v1/repos/acme/web/tree/main/src/my%20dir"},
		{func() error {
			_, err := c.Search(ctx, SearchOptions{Query: "func Login", Rev: "dev", Regex: true, Paths: []string{"*.go", "cmd/**"}, Limit: 5})
			return err
		}, "/api/v1/repos/acme/web/search?limit=5&paths=%2A.go&paths=cmd%2F%2A%2A&q=func+Login&regex=1&rev=dev"},
		{func() error { _, err := c.Symbols(ctx, "Login", "", 0); return err },
			"/api/v1/repos/acme/web/symbols?q=Login"},
		{func() error {
			_, err := c.References(ctx, RefsOptions{Name: "Login", From: "src/a.go", Line: 12})
			return err
		}, "/api/v1/repos/acme/web/references?line=12&name=Login&path=src%2Fa.go"},
		{func() error { _, err := c.Log(ctx, "main", "src/auth.go", 20); return err },
			"/api/v1/repos/acme/web/log?limit=20&path=src%2Fauth.go&rev=main"},
		{func() error { _, err := c.Log(ctx, "", "", 0); return err },
			"/api/v1/repos/acme/web/log"},
		{func() error { _, err := c.Compare(ctx, "main...user/fix", "", true); return err },
			"/api/v1/repos/acme/web/compare/main...user/fix"},
		{func() error { _, err := c.Compare(ctx, "main..fix", "a.go", false); return err },
			"/api/v1/repos/acme/web/compare/main..fix?patch=0&path=a.go"},
	}
	for i, s := range steps {
		if err := s.run(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if got := f.uris[len(f.uris)-1]; got != s.want {
			t.Errorf("step %d: GET %s, want %s", i, got, s.want)
		}
	}
	for _, tok := range f.tokens {
		if tok != "Bearer tok" {
			t.Fatalf("Authorization = %q", tok)
		}
	}
}

func TestClientCatRaw(t *testing.T) {
	f := &fakeServer{status: 200, body: "package auth\n"}
	c := f.start(t)
	body, err := c.Cat(context.Background(), "main", "src/auth.go")
	if err != nil || string(body) != "package auth\n" {
		t.Fatalf("Cat = %q, %v", body, err)
	}
	if want := "/api/v1/repos/acme/web/blob/main/src/auth.go?raw=1"; f.uris[0] != want {
		t.Errorf("GET %s, want %s", f.uris[0], want)
	}
}

// Refusals become messages that say what to do.
func TestClientExplainsErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{401, `{"error":{"code":"unauthorized","message":"x"}}`, "run `gs login`"},
		{404, `{"error":{"code":"not_found","message":"not found"}}`, "repository acme/web not found (or you cannot read it)"},
		{404, `{"error":{"code":"unknown_rev","message":"rev not found: nope"}}`, "acme/web: rev not found: nope"},
		{404, "404 page not found\n", "the server does not support this request"},
		{403, `{"error":{"code":"forbidden","message":""}}`, "you cannot write to acme/web"},
	} {
		f := &fakeServer{status: tc.status, body: tc.body}
		c := f.start(t)
		_, err := c.Log(context.Background(), "nope", "", 0)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("status %d %s: err = %v, want it to contain %q", tc.status, tc.body, err, tc.want)
		}
		if _, err := c.Cat(context.Background(), "nope", "a"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Cat, status %d: err = %v, want it to contain %q", tc.status, err, tc.want)
		}
	}
	// The explained error still carries the server's code.
	f := &fakeServer{status: 404, body: `{"error":{"code":"path_not_found","message":"no such path"}}`}
	if _, err := f.start(t).Ls(context.Background(), "main", "nope"); !reviewclient.IsErrorCode(err, "path_not_found") {
		t.Errorf("Ls err = %v; want it to keep code path_not_found", err)
	}
}

func plain(buf *bytes.Buffer) *render.Renderer {
	return render.New(buf, render.Options{Plain: true})
}

func TestPrintTree(t *testing.T) {
	var buf bytes.Buffer
	PrintTree(plain(&buf), &Tree{Entries: []TreeEntry{{Name: "src", Kind: "tree"}, {Name: "README.md", Kind: "blob"}}})
	if got, want := buf.String(), "src/\nREADME.md\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPrintSearch(t *testing.T) {
	var out, notes bytes.Buffer
	PrintSearch(plain(&out), &notes, &SearchResult{
		Files:      []SearchFile{{Path: "src/a.go", Lines: []Line{{Line: 3, Text: "func Login() {"}}}},
		MatchCount: 1, FileCount: 1, Truncated: true,
	})
	if got, want := out.String(), "src/a.go:3:func Login() {\n"; got != want {
		t.Errorf("out = %q, want %q", got, want)
	}
	if !strings.Contains(notes.String(), "more may exist") {
		t.Errorf("notes = %q", notes.String())
	}
}

func TestPrintRefs(t *testing.T) {
	var out, notes bytes.Buffer
	PrintRefs(plain(&out), &notes, &References{
		Name:            "Login",
		Definitions:     []Definition{{Path: "src/a.go", Line: Line{Line: 3, Text: "func Login() {"}}},
		Files:           []RefFile{{Path: "cmd/main.go", Uses: []Line{{Line: 9, Text: "\tauth.Login()"}}}},
		DefinitionCount: 1, UseCount: 1, FileCount: 1,
	})
	want := "def src/a.go:3: func Login() {\nuse cmd/main.go:9: \tauth.Login()\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
	if notes.Len() != 0 {
		t.Errorf("notes = %q", notes.String())
	}
}

func TestPrintLog(t *testing.T) {
	var out, notes bytes.Buffer
	PrintLog(plain(&out), &notes, &Log{More: true, Commits: []LogCommit{
		{SHA: "0123456789abcdef", AuthorName: "Ada", CommittedAt: "2026-09-01T12:00:00Z", Subject: "auth: login"},
		{SHA: "fedcba9876543210", AuthorName: "Bo Bo", CommittedAt: "2026-08-31T09:00:00Z", Subject: "init"},
	}})
	want := "0123456  2026-09-01  Ada    auth: login\nfedcba9  2026-08-31  Bo Bo  init\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
	if !strings.Contains(notes.String(), "--limit") {
		t.Errorf("notes = %q", notes.String())
	}
}

func TestPrintDiff(t *testing.T) {
	cmp := &Compare{Files: []CompareFile{
		{Path: "a.go", Status: "M", Added: 1, Removed: 2, Patch: "diff --git a/a.go b/a.go\n+x\n"},
		{Path: "new.go", OldPath: "old.go", Status: "R", PatchOmitted: true},
		{Path: "logo.png", Status: "A", Binary: true},
	}, Truncated: true}

	var out, notes bytes.Buffer
	PrintDiff(plain(&out), &notes, cmp, func(p string) string { return "gs repo diff acme/web main...fix -- " + p })
	if out.String() != "diff --git a/a.go b/a.go\n+x\n" {
		t.Errorf("diff = %q", out.String())
	}
	if !strings.Contains(notes.String(), "gs repo diff acme/web main...fix -- new.go") {
		t.Errorf("notes = %q", notes.String())
	}

	out.Reset()
	PrintDiffStat(plain(&out), cmp)
	want := "M  +1 -2   a.go\nR  +0 -0   old.go -> new.go\nA  binary  logo.png\n"
	if out.String() != want {
		t.Errorf("stat = %q, want %q", out.String(), want)
	}

	out.Reset()
	PrintNames(plain(&out), cmp)
	if out.String() != "a.go\nnew.go\nlogo.png\n" {
		t.Errorf("names = %q", out.String())
	}
}
