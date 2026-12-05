package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	us := users.NewSQLiteStore(sqlDB)
	alice := users.User{ULID: "01HZZZZZZZZZZZZZZZZZZZAAAA", Handle: "alice", CreatedAt: "2026-12-01T00:00:00Z"}
	if err := us.Add(context.Background(), alice); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	rps := registry.NewSQLiteStore(sqlDB)
	for name, vis := range map[string]registry.Visibility{"pub": registry.VisibilityPublic, "priv": registry.VisibilityPrivate} {
		if err := rps.Create(context.Background(), registry.Repo{
			ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: alice.ULID,
			CreatedAt: "2026-12-01T00:00:00Z", Visibility: vis,
		}); err != nil {
			t.Fatalf("seed repo %s: %v", name, err)
		}
	}
	sess := sessions.NewStore(nil)
	ds := devices.NewSQLiteStore(sqlDB)
	bus := events.New()
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t), Hosted: true}
	srv, err := New(cfg, "", us, rps, sess, ds, bus)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Hosted: true, Users: us, Repos: rps, RepoRoot: cfg.RepoRoot, Sessions: sess, Bus: bus, Devices: ds,
		Feedback: feedback.NewSQLiteStore(sqlDB),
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
