package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// newGoGetServer is a server with the UI's routes mounted, so a test sees
// the lookup answered ahead of them, and two repos of alice's: pub
// (public) and priv (private).
func newGoGetServer(t *testing.T) *Server {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	alice := users.User{ULID: "01HZZZZZZZZZZZZZZZZZZZAAAA", Handle: "alice", CreatedAt: "2026-12-01T00:00:00Z"}
	if err := us.Add(context.Background(), alice); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	rps := registry.NewPostgresStore(sqlDB)
	for name, vis := range map[string]registry.Visibility{"pub": registry.VisibilityPublic, "priv": registry.VisibilityPrivate} {
		if err := rps.Create(context.Background(), registry.Repo{
			ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: alice.ULID,
			CreatedAt: "2026-12-01T00:00:00Z", Visibility: vis,
		}); err != nil {
			t.Fatalf("seed repo %s: %v", name, err)
		}
	}
	sess := sessions.NewStore(nil)
	ds := devices.NewPostgresStore(sqlDB)
	bus := events.New()
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t), Hosted: true}
	srv, err := New(cfg, "", us, rps, sess, ds, bus)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Hosted: true, Users: us, Repos: rps, RepoRoot: cfg.RepoRoot, Sessions: sess, Bus: bus, Devices: ds,
		Feedback: feedback.NewPostgresStore(sqlDB),
	}); err != nil {
		t.Fatalf("uiserver.RegisterRoutes: %v", err)
	}
	return srv
}

func goGetRequest(t *testing.T, srv *Server, method, target, ua string) (int, string) {
	t.Helper()
	r := httptest.NewRequest(method, "https://gitstack.test"+target, nil)
	if ua != "" {
		r.Header.Set("User-Agent", ua)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	body, _ := io.ReadAll(w.Result().Body)
	return w.Code, string(body)
}

// goImportTags is the pair of tags the page carries for ns/name.
func goImportTags(ns, name string) []string {
	home := "https://gitstack.test/" + ns + "/" + name
	prefix := "gitstack.test/" + ns + "/" + name
	return []string{
		`<meta name="go-import" content="` + prefix + ` git ` + home + `.git">`,
		`<meta name="go-source" content="` + prefix + ` ` + home + ` ` + home + `/tree/HEAD{/dir} ` + home + `/blob/HEAD{/dir}/{file}#L{line}">`,
	}
}

// The repo root and any package path below it answer with the repo's
// tags, for public, private and missing repos alike; the private and
// missing answers are the same page but for the name.
func TestGoGetAnswersEveryRepoPath(t *testing.T) {
	t.Parallel()
	srv := newGoGetServer(t)
	for _, tc := range []struct{ path, ns, name string }{
		{"/alice/pub", "alice", "pub"},
		{"/alice/pub/", "alice", "pub"},
		{"/alice/pub/cmd/tool", "alice", "pub"},
		{"/alice/pub.git", "alice", "pub"},
		{"/alice/priv/cmd/tool", "alice", "priv"},
		{"/alice/nope/cmd/tool", "alice", "nope"},
		{"/nobody/nope", "nobody", "nope"},
	} {
		code, body := goGetRequest(t, srv, http.MethodGet, tc.path+"?go-get=1", "")
		if code != http.StatusOK {
			t.Errorf("GET %s?go-get=1: %d; want 200\n%s", tc.path, code, body)
			continue
		}
		for _, tag := range goImportTags(tc.ns, tc.name) {
			if !strings.Contains(body, tag) {
				t.Errorf("GET %s?go-get=1: no %s in\n%s", tc.path, tag, body)
			}
		}
	}
	_, priv := goGetRequest(t, srv, http.MethodGet, "/alice/priv?go-get=1", "")
	_, missing := goGetRequest(t, srv, http.MethodGet, "/alice/nope?go-get=1", "")
	if strings.ReplaceAll(priv, "/priv", "/nope") != missing {
		t.Errorf("private and missing repos answer differently:\n%s\n---\n%s", priv, missing)
	}
}

// A path that cannot be a repo, a request without go-get=1, and a POST
// all go on to the routes.
func TestGoGetLeavesOtherRequestsToTheRoutes(t *testing.T) {
	t.Parallel()
	srv := newGoGetServer(t)
	for _, tc := range []struct{ method, target string }{
		{http.MethodGet, "/alice?go-get=1"},
		{http.MethodGet, "/?go-get=1"},
		{http.MethodGet, "/api/v1/health?go-get=1"},
		{http.MethodGet, "/login/x?go-get=1"},
		{http.MethodGet, "/alice/pub/cmd/tool"},
		{http.MethodGet, "/alice/pub?go-get=0"},
		{http.MethodPost, "/alice/pub?go-get=1"},
	} {
		_, body := goGetRequest(t, srv, tc.method, tc.target, "")
		if strings.Contains(body, `name="go-import"`) {
			t.Errorf("%s %s answered with a go-import tag", tc.method, tc.target)
		}
	}
}

// A lookup of a repo that exists is counted, with who asked and which
// package; a lookup of a path no repo has is not.
func TestGoGetCountsLookupsOfRepos(t *testing.T) {
	t.Parallel()
	srv := newGoGetServer(t)
	rec := captureAnalytics(t, srv)
	goGetRequest(t, srv, http.MethodGet, "/alice/pub/cmd/tool?go-get=1", "GoCommand/1 (+https://go.dev/cmd/go)")
	goGetRequest(t, srv, http.MethodGet, "/alice/priv?go-get=1", "")
	goGetRequest(t, srv, http.MethodGet, "/alice/nope?go-get=1", "GoCommand/1 (+https://go.dev/cmd/go)")
	got := rec.flush(t)
	if len(got) != 2 {
		t.Fatalf("captured %d events; want 2: %+v", len(got), got)
	}
	want := []map[string]any{
		{"repo": "alice/pub", "visibility": "public", "package": "cmd/tool", "client": "go"},
		{"repo": "alice/priv", "visibility": "private", "package": "", "client": "other"},
	}
	for i, e := range got {
		if e.name != "go_import_resolved" || e.distinctID != healthDistinctID {
			t.Errorf("event %d = %s for %s; want go_import_resolved for %s", i, e.name, e.distinctID, healthDistinctID)
		}
		for k, v := range want[i] {
			if e.props[k] != v {
				t.Errorf("event %d %s = %v; want %v", i, k, e.props[k], v)
			}
		}
	}
}

func TestGoClient(t *testing.T) {
	for ua, want := range map[string]string{
		"GoCommand/1 (+https://go.dev/cmd/go)":            "go",
		"GoModuleMirror/1.0 (+https://proxy.golang.org)":  "other",
		"Go-http-client/1.1":                              "other",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)": "other",
		"": "other",
	} {
		if got := goClient(ua); got != want {
			t.Errorf("goClient(%q) = %q; want %q", ua, got, want)
		}
	}
}

// The module mirror's fetch of a repo it may read is counted once per
// visit: its ls-remote and fetch both ask for the refs. Other clients, a
// push's ref advertisement and a private repo the mirror cannot read are
// not counted.
func TestGoMirrorFetchCountedOncePerVisit(t *testing.T) {
	t.Parallel()
	srv := newGoGetServer(t)
	rec := captureAnalytics(t, srv)
	const mirror = "GoModuleMirror/1.0 (+https://proxy.golang.org)"
	for _, tc := range []struct{ target, ua string }{
		{"/alice/pub.git/info/refs?service=git-upload-pack", mirror},
		{"/alice/pub.git/info/refs?service=git-upload-pack", mirror},
		{"/alice/pub.git/info/refs?service=git-upload-pack", "git/2.47.0"},
		{"/alice/pub.git/info/refs?service=git-receive-pack", mirror},
		{"/alice/priv.git/info/refs?service=git-upload-pack", mirror},
	} {
		goGetRequest(t, srv, http.MethodGet, tc.target, tc.ua)
	}
	got := rec.flush(t)
	if len(got) != 1 {
		t.Fatalf("captured %d events; want 1: %+v", len(got), got)
	}
	e := got[0]
	if e.name != "go_mirror_fetch" || e.distinctID != healthDistinctID || e.props["repo"] != "alice/pub" || e.props["visibility"] != "public" {
		t.Errorf("event = %+v; want go_mirror_fetch of alice/pub (public) for %s", e, healthDistinctID)
	}
}

func TestVisitWindow(t *testing.T) {
	var v visitWindow
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, step := range []struct {
		key  string
		at   time.Duration
		want bool
	}{
		{"a", 0, true},
		{"a", 2 * time.Second, false},
		{"b", 3 * time.Second, true},
		{"a", goMirrorWindow + time.Second, true},
		{"a", goMirrorWindow + 5*time.Second, false},
	} {
		if got := v.first(step.key, t0.Add(step.at)); got != step.want {
			t.Errorf("first(%s, +%s) = %v; want %v", step.key, step.at, got, step.want)
		}
	}
}
