package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// gitArgvLog records every git command line the code search engine runs.
type gitArgvLog struct {
	mu    sync.Mutex
	calls [][]string
}

func (l *gitArgvLog) command(ctx context.Context, opts gitcmd.Options, args ...string) *exec.Cmd {
	cmd := gitcmd.Command(ctx, opts, args...)
	l.mu.Lock()
	l.calls = append(l.calls, slices.Clone(cmd.Args))
	l.mu.Unlock()
	return cmd
}

func (l *gitArgvLog) all() [][]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

type codeSearchEnv struct {
	base    string
	alice   string // alice's session: she owns alice/app
	aliceID string
	bob     string // bob's session: no grant on alice/app
	opts    uiserver.Options
	argv    *gitArgvLog
	mainSHA string
	bare    string // alice/app's bare repo
}

// codeSearchFixture boots a server with a private repo alice/app holding
// a few source files, its owner alice, and a stranger bob.
func codeSearchFixture(t *testing.T) *codeSearchEnv {
	t.Helper()
	argv := &gitArgvLog{}
	engine := codesearch.New(codesearch.Options{Command: argv.command})
	t.Cleanup(engine.Close)
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) { o.Search = local.New(o.RepoRoot, local.WithCodeSearch(engine)) })
	env := &codeSearchEnv{base: hs.URL, opts: opts, argv: argv}
	session := func(handle string) (string, string) {
		uid, _ := ulid.New()
		if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: handle, CreatedAt: "2026-09-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		sid := randID(t)
		opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
		return uid, sid
	}
	aliceID, aliceSID := session("alice")
	_, bobSID := session("bob")
	env.alice, env.bob, env.aliceID = aliceSID, bobSID, aliceID
	bare := testutil.MustRegisterRepo(t, opts, "alice", "app", aliceID)
	env.bare = bare
	seedSearchFiles(t, bare, map[string]string{
		"ui/highlight.go": "package ui\n\n// Highlight colors code.\nfunc Highlight(s string) string { return s }\n",
		"ui/view.go":      "package ui\n\nfunc v() { Highlight(\"<script>alert(1)</script>\") }\n",
		"cmd/main.go":     "package main\n\nfunc main() { ui.Highlight(\"x\") }\n",
	})
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "refs/heads/main").Output()
	if err != nil {
		t.Fatal(err)
	}
	env.mainSHA = strings.TrimSpace(string(out))
	return env
}

// get fetches path with the session (if any) and does not follow redirects.
func (env *codeSearchEnv) get(t *testing.T, path string, v url.Values, sid string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, env.base+path+"?"+v.Encode(), nil)
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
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

const (
	refsPath   = "/alice/app/-/references"
	searchPath = "/alice/app/-/code-search"
)

func TestReferencesEndpoint(t *testing.T) {
	t.Parallel()
	env := codeSearchFixture(t)
	status, h, body := env.get(t, refsPath, url.Values{"name": {"Highlight"}, "path": {"ui/view.go"}}, env.alice)
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	if ct := h.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
	if h.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", h.Get("Cache-Control"))
	}
	// File content is JSON data, never markup.
	if strings.Contains(body, "<script") {
		t.Errorf("body carries raw markup: %s", body)
	}
	var refs codesearch.References
	if err := json.Unmarshal([]byte(body), &refs); err != nil {
		t.Fatal(err)
	}
	if refs.SHA != env.mainSHA || refs.Name != "Highlight" {
		t.Errorf("sha=%q name=%q", refs.SHA, refs.Name)
	}
	if refs.DefinitionCount != 1 || refs.Definitions[0].Path != "ui/highlight.go" || refs.Definitions[0].Line != 4 {
		t.Errorf("definitions = %+v", refs.Definitions)
	}
	var files []string
	for _, f := range refs.Files {
		files = append(files, f.Path)
	}
	if got := strings.Join(files, ","); got != "ui/view.go,ui/highlight.go,cmd/main.go" {
		t.Errorf("use files = %q", got)
	}
	if !strings.Contains(refs.Files[0].Uses[0].Text, `<script>`) {
		t.Errorf("use text = %q", refs.Files[0].Uses[0].Text)
	}

	// A branch name and the full commit id resolve to the same commit.
	for _, rev := range []string{"main", env.mainSHA} {
		status, _, body := env.get(t, refsPath, url.Values{"name": {"Highlight"}, "rev": {rev}}, env.alice)
		if status != http.StatusOK || !strings.Contains(body, env.mainSHA) {
			t.Errorf("rev %q: %d %s", rev, status, body)
		}
	}
}

func TestCodeSearchEndpoint(t *testing.T) {
	t.Parallel()
	env := codeSearchFixture(t)
	status, _, body := env.get(t, searchPath, url.Values{
		"q": {`func \w+`}, "regex": {"1"}, "case": {"true"}, "paths": {"ui/**,nothing/*"},
	}, env.alice)
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	var res codesearch.Result
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if res.SHA != env.mainSHA || res.FileCount != 2 || res.Files[0].Path != "ui/highlight.go" || res.Files[1].Path != "ui/view.go" {
		t.Fatalf("result = %+v", res)
	}
	status, _, body = env.get(t, searchPath, url.Values{"q": {"highlight"}, "word": {"1"}, "limit": {"2"}}, env.alice)
	if err := json.Unmarshal([]byte(body), &res); err != nil || status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	if res.MatchCount != 2 || !res.Truncated {
		t.Errorf("limited result = %+v", res)
	}
}

// A private repo reads exactly like a code browser page: 404 for a signed-in
// stranger, the login redirect for anonymous callers, and a missing repo
// looks the same as a hidden one.
func TestCodeSearchEndpoints_Authorization(t *testing.T) {
	t.Parallel()
	env := codeSearchFixture(t)
	params := map[string]url.Values{
		refsPath:   {"name": {"Highlight"}},
		searchPath: {"q": {"Highlight"}},
	}
	for path, v := range params {
		if status, _, body := env.get(t, path, v, env.bob); status != http.StatusNotFound || strings.Contains(body, "Highlight") {
			t.Errorf("%s as bob = %d %q; want 404", path, status, body)
		}
		status, h, _ := env.get(t, path, v, "")
		if status != http.StatusFound || !strings.HasPrefix(h.Get("Location"), "/login") {
			t.Errorf("%s anonymous = %d %q; want login redirect", path, status, h.Get("Location"))
		}
		missing := strings.Replace(path, "/app/", "/nope/", 1)
		if status, _, _ := env.get(t, missing, v, env.bob); status != http.StatusNotFound {
			t.Errorf("%s as bob = %d; want 404", missing, status)
		}
	}
	if n := len(env.argv.all()); n != 0 {
		t.Fatalf("denied requests ran git: %q", env.argv.all())
	}
	// Once public, anonymous callers may read it.
	if err := env.opts.Repos.SetVisibility(context.Background(), "alice", "app", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	if status, _, body := env.get(t, refsPath, url.Values{"name": {"Highlight"}}, ""); status != http.StatusOK {
		t.Errorf("public anonymous = %d %s", status, body)
	}
}

func TestCodeSearchEndpoints_RejectBadInput(t *testing.T) {
	t.Parallel()
	env := codeSearchFixture(t)
	cases := []struct {
		path string
		v    url.Values
		want int
	}{
		{refsPath, url.Values{}, http.StatusBadRequest},
		{refsPath, url.Values{"name": {"a-b"}}, http.StatusBadRequest},
		{refsPath, url.Values{"name": {strings.Repeat("a", 129)}}, http.StatusBadRequest},
		{searchPath, url.Values{}, http.StatusBadRequest},
		{searchPath, url.Values{"q": {strings.Repeat("a", 257)}}, http.StatusBadRequest},
		{searchPath, url.Values{"q": {"("}, "regex": {"1"}}, http.StatusBadRequest},
		{searchPath, url.Values{"q": {"a*"}, "regex": {"1"}}, http.StatusBadRequest},
		{searchPath, url.Values{"q": {"x"}, "paths": {"["}}, http.StatusBadRequest},
		{searchPath, url.Values{"q": {"x"}, "limit": {"-1"}}, http.StatusBadRequest},
		{searchPath, url.Values{"q": {"x"}, "rev": {"nope"}}, http.StatusNotFound},
		{searchPath, url.Values{"q": {"x"}, "rev": {strings.Repeat("1", 40)}}, http.StatusNotFound},
		{searchPath, url.Values{"q": {"x"}, "rev": {strings.Repeat("a", 300)}}, http.StatusBadRequest},
	}
	for _, c := range cases {
		status, h, body := env.get(t, c.path, c.v, env.alice)
		if status != c.want {
			t.Errorf("%s?%s = %d %s; want %d", c.path, c.v.Encode(), status, body, c.want)
		}
		var e struct{ Error string }
		if !strings.HasPrefix(h.Get("Content-Type"), "application/json") || json.Unmarshal([]byte(body), &e) != nil || e.Error == "" {
			t.Errorf("%s?%s error body = %q", c.path, c.v.Encode(), body)
		}
	}
}

// Argv- and shell-shaped input in every parameter is refused or matched as
// data: no git command line carries it and nothing runs.
func TestCodeSearchEndpoints_InjectionAttempts(t *testing.T) {
	t.Parallel()
	env := codeSearchFixture(t)
	marker := filepath.Join(t.TempDir(), "pwned")
	attacks := []string{
		"--open-files-in-pager=touch " + marker,
		"-O",
		"-Otouch " + marker,
		"$(touch " + marker + ")",
		"`touch " + marker + "`",
		"; touch " + marker,
		"main\n--open-files-in-pager=touch " + marker,
		"main\x00--output=" + marker,
		"--output=" + marker,
		"HEAD:ui/highlight.go",
	}
	for _, a := range attacks {
		env.get(t, refsPath, url.Values{"name": {a}}, env.alice)
		env.get(t, refsPath, url.Values{"name": {"Highlight"}, "rev": {a}}, env.alice)
		env.get(t, refsPath, url.Values{"name": {"Highlight"}, "path": {a}}, env.alice)
		env.get(t, searchPath, url.Values{"q": {a}}, env.alice)
		env.get(t, searchPath, url.Values{"q": {a}, "regex": {"1"}}, env.alice)
		env.get(t, searchPath, url.Values{"q": {"x"}, "paths": {a}}, env.alice)
		env.get(t, searchPath, url.Values{"q": {"x"}, "rev": {a}}, env.alice)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker exists: %v", err)
	}
	calls := env.argv.all()
	if len(calls) == 0 {
		t.Fatal("no searches ran")
	}
	for _, argv := range calls {
		tail := argv[slices.Index(argv, "--git-dir")+2:]
		ok := slices.Equal(tail, []string{"cat-file", "--batch"}) ||
			(len(tail) == 6 && slices.Equal(tail[:5], []string{"ls-tree", "-r", "-z", "-l", "--end-of-options"}) && tail[5] == env.mainSHA)
		if !ok {
			t.Errorf("unexpected git argv %q", argv)
		}
	}
}

// A click site resolves the name where it was clicked: a bare name to the
// enclosing function's parameter, a member access to the struct fields,
// and another file's "n, cost :=" binding is only ever a use. With
// tokens=1 every line carries its syntax runs, as text.
func TestReferencesEndpointResolvesClickSite(t *testing.T) {
	t.Parallel()
	env := codeSearchFixture(t)
	bare := testutil.MustRegisterRepo(t, env.opts, "alice", "res", env.aliceID)
	seedSearchFiles(t, bare, map[string]string{
		"lru.go":        "package cache\n\ntype lru struct {\n\tlimit int64\n\tcost  int64\n}\n\nfunc (c *lru) put(k string, cost int64) {\n\tif cost > c.limit {\n\t\treturn\n\t}\n\tc.cost += cost\n}\n",
		"other_test.go": "package cache\n\nfunc TestX() {\n\tif n, cost := size(); n > 0 {\n\t\t_ = cost\n\t}\n}\n",
	})
	get := func(v url.Values) codesearch.References {
		t.Helper()
		status, _, body := env.get(t, "/alice/res/-/references", v, env.alice)
		if status != http.StatusOK {
			t.Fatalf("status = %d: %s", status, body)
		}
		var refs codesearch.References
		if err := json.Unmarshal([]byte(body), &refs); err != nil {
			t.Fatal(err)
		}
		return refs
	}
	bare1 := get(url.Values{"name": {"cost"}, "path": {"lru.go"}, "line": {"12"}, "tokens": {"1"}})
	if len(bare1.Definitions) == 0 || bare1.Definitions[0].Line != 8 || bare1.Definitions[0].Kind != codesearch.DefLocal {
		t.Fatalf("bare cost: definitions = %+v, want lru.go:8 (local)", bare1.Definitions)
	}
	for _, d := range bare1.Definitions {
		if d.Path == "other_test.go" {
			t.Errorf("another file's := binding is a definition: %+v", d)
		}
	}
	def := bare1.Definitions[0]
	var spelled strings.Builder
	classes := map[string]bool{}
	for _, tok := range def.Tokens {
		spelled.WriteString(tok[1])
		classes[tok[0]] = true
	}
	if spelled.String() != def.Text || !classes["ts-keyword"] {
		t.Errorf("tokens %v do not spell %q with ts classes", def.Tokens, def.Text)
	}

	member := get(url.Values{"name": {"cost"}, "path": {"lru.go"}, "line": {"12"}, "member": {"1"}})
	if len(member.Definitions) == 0 || member.Definitions[0].Line != 5 || member.Definitions[0].Kind != codesearch.DefField {
		t.Errorf("member cost: definitions = %+v, want lru.go:5 (field)", member.Definitions)
	}
	if member.Definitions[0].Tokens != nil {
		t.Errorf("tokens without tokens=1: %v", member.Definitions[0].Tokens)
	}

	if status, _, _ := env.get(t, "/alice/res/-/references", url.Values{"name": {"cost"}, "line": {"-2"}}, env.alice); status != http.StatusBadRequest {
		t.Errorf("bad line: status = %d, want 400", status)
	}
}
