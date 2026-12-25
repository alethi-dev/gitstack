package httpapi

import (
	"context"
	"encoding/json"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/release"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestVersionHeadersAlwaysSet(t *testing.T) {
	t.Parallel()
	s := &Server{}
	h := s.versionGate("")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/ping", nil))
	if rec.Header().Get(protocol.HeaderServer) == "" {
		t.Error("missing server version header")
	}
}

func TestVersionGateRejectsOldClient(t *testing.T) {
	t.Parallel()
	s := &Server{}
	h := s.versionGate("1.5.0")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not run")
	}))
	req := httptest.NewRequest("POST", "/api/v1/thing", nil)
	req.Header.Set(protocol.HeaderClient, "1.4.0")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUpgradeRequired {
		t.Errorf("status = %d, want 426", rec.Code)
	}
	var body struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body = %s: %v", rec.Body.String(), err)
	}
	if body.Error.Code != "client_upgrade_required" || body.Error.Details["min"] != "1.5.0" {
		t.Errorf("body = %s, want code client_upgrade_required with min 1.5.0", rec.Body.String())
	}
	if got := rec.Header().Get(protocol.HeaderMinClient); got != "1.5.0" {
		t.Errorf("min-client header = %q, want 1.5.0", got)
	}
}

// TestVersionGateFloorOnlyForGsClients: the floor applies to requests that
// say which gs they are. One without X-GS-Client-Version (the web UI, curl,
// another API client) is not a gs client and passes, still told the
// server's versions; a current gs passes too.
func TestVersionGateFloorOnlyForGsClients(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, client string
	}{
		{"no header", ""},
		{"at the floor", "1.5.0"},
		{"above the floor", "1.6.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{}
			ran := false
			h := s.versionGate("1.5.0")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran = true }))
			req := httptest.NewRequest("GET", "/api/v1/repos/alice/site", nil)
			if tc.client != "" {
				req.Header.Set(protocol.HeaderClient, tc.client)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if !ran {
				t.Fatalf("status = %d; the request must reach the handler", rec.Code)
			}
			if got := rec.Header().Get(protocol.HeaderMinClient); got != "1.5.0" {
				t.Errorf("min-client header = %q, want 1.5.0", got)
			}
			if rec.Header().Get(protocol.HeaderServer) == "" {
				t.Error("missing server version header")
			}
		})
	}
}

func TestVersionGateAllowsDevClient(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"dev", "devel"} {
		s := &Server{}
		ran := false
		h := s.versionGate("1.5.0")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran = true }))
		req := httptest.NewRequest("GET", "/api/v1/thing", nil)
		req.Header.Set(protocol.HeaderClient, v)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if !ran {
			t.Errorf("%s client must pass", v)
		}
	}
}

// A server built without a config (a test server) still holds gs to the
// built-in floor and says so on every response.
func TestVersionFloorDefaultsToBuiltIn(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	rps := registry.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	srv, err := New(&config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t)}, "test-token", us, rps, sess, seedDevicesForUsers(t, nil, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for _, tc := range []struct {
		client string
		want   int
	}{
		{"0.1.0", http.StatusUpgradeRequired},
		{buildinfo.MinClient, http.StatusOK},
		{"dev", http.StatusOK},
		{"", http.StatusOK},
	} {
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/health", nil)
		if tc.client != "" {
			req.Header.Set(protocol.HeaderClient, tc.client)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("client %q: status %d; want %d", tc.client, res.StatusCode, tc.want)
		}
		if got := res.Header.Get(protocol.HeaderMinClient); got != buildinfo.MinClient {
			t.Errorf("client %q: min-client header %q; want %q", tc.client, got, buildinfo.MinClient)
		}
	}
}

func TestVersionGateSetsLatestClientHeader(t *testing.T) {
	t.Parallel()
	s := &Server{release: release.NewStatic("0.9.9")}
	h := s.versionGate("")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/ping", nil))
	if got := rec.Header().Get(protocol.HeaderLatestClient); got != "0.9.9" {
		t.Errorf("latest-client header = %q, want 0.9.9", got)
	}
}

func TestVersionGateOmitsLatestHeaderWhenUnknown(t *testing.T) {
	t.Parallel()
	s := &Server{} // nil release
	h := s.versionGate("")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/ping", nil))
	if got := rec.Header().Get(protocol.HeaderLatestClient); got != "" {
		t.Errorf("latest-client header = %q, want empty", got)
	}
}

// TestVersionFloorOnRealRouter drives the floor through the real router:
// on /api/v1 an old gs is refused and a request with no gs version is
// served, and git smart-HTTP, a separate route tree, never meets the
// floor, whatever the request says.
func TestVersionFloorOnRealRouter(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	if err := us.Add(context.Background(), alice); err != nil {
		t.Fatal(err)
	}
	rps := registry.NewPostgresStore(sqlDB)
	if err := rps.Create(context.Background(), registry.Repo{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site",
		OwnerULID: alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPublic}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t), MinClientVersion: "99.0.0"}
	sess := sessions.NewStore(nil)
	srv, err := New(cfg, "test-token", us, rps, sess, seedDevicesForUsers(t, []users.User{alice}, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	wireTestSizes(srv, sqlDB)
	if err := repotest.Create(cfg.RepoRoot, "alice", "site"); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	get := func(path, client string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		if client != "" {
			req.Header.Set(protocol.HeaderClient, client)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	for _, tc := range []struct {
		path, client string
		want         int
	}{
		{"/api/v1/me", "1.0.0", http.StatusUpgradeRequired},
		{"/api/v1/me", "", http.StatusOK},
		{"/alice/site.git/info/refs?service=git-upload-pack", "", http.StatusOK},
		{"/alice/site.git/info/refs?service=git-upload-pack", "1.0.0", http.StatusOK},
	} {
		res := get(tc.path, tc.client)
		if res.StatusCode != tc.want {
			t.Errorf("GET %s (client %q) = %d; want %d", tc.path, tc.client, res.StatusCode, tc.want)
		}
		if strings.HasPrefix(tc.path, "/api/v1/") && res.Header.Get(protocol.HeaderMinClient) != "99.0.0" {
			t.Errorf("GET %s: min-client header = %q; want 99.0.0", tc.path, res.Header.Get(protocol.HeaderMinClient))
		}
	}
}
