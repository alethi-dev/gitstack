package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// sharedServer is one server process of a deployment: its own Server and
// its own shared-state backend, over the database every server uses.
type sharedServer struct {
	srv *Server
	pg  *ttlstore.Postgres
	cli *clihandshake.Store
}

// newSharedServers starts n servers on one app database, as a deploy runs
// the old and the new server at once, and returns them with the user they
// share.
func newSharedServers(t *testing.T, n int) ([]sharedServer, string) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	uid, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{ULID: uid, Handle: "joel", DisplayName: "Joel", CreatedAt: "2026-11-21T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	ds := devices.NewPostgresStore(sqlDB)
	out := make([]sharedServer, n)
	for i := range out {
		srv, err := New(nil, "", us, registry.NewPostgresStore(sqlDB), sessions.NewStore(nil), ds, nil)
		if err != nil {
			t.Fatal(err)
		}
		pg, err := ttlstore.NewPostgres(sqlDB, sqlDB, "test-secret-key", nil)
		if err != nil {
			t.Fatal(err)
		}
		srv.WithAdminDB(sqlDB)
		srv.WithSharedState(pg)
		cli := clihandshake.NewSharedStore(pg, time.Now, ds)
		srv.WithCLIHandshake(cli)
		out[i] = sharedServer{srv: srv, pg: pg, cli: cli}
	}
	return out, uid
}

func postJSONTo(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

// TestCLILoginAcrossServers: gs login begins on one server, the browser
// approves it on the other, and the CLI's claim lands back on the first.
// With per-process handshakes the approval would find nothing.
func TestCLILoginAcrossServers(t *testing.T) {
	t.Parallel()
	servers, uid := newSharedServers(t, 2)
	a, b := servers[0], servers[1]

	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	w := postJSONTo(t, a.srv, "/api/v1/auth/cli/begin", `{"code_challenge":"`+sha256Hex(verifier)+`","device_name":"joel-mbp"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("begin on A = %d %s", w.Code, w.Body.String())
	}
	var begun struct {
		HandshakeID string `json:"handshake_id"`
	}
	if err := json.NewDecoder(w.Body).Decode(&begun); err != nil {
		t.Fatal(err)
	}

	// The confirm page on B sees the handshake A began and approves it.
	p, ok, err := b.cli.Lookup(context.Background(), begun.HandshakeID)
	if err != nil || !ok || p.DeviceName != "joel-mbp" {
		t.Fatalf("Lookup on B = %+v, %v, %v; want A's handshake", p, ok, err)
	}
	if err := b.cli.MarkReady(context.Background(), begun.HandshakeID, uid, "device-1", "plaintext-tok"); err != nil {
		t.Fatalf("MarkReady on B: %v", err)
	}

	claim := `{"handshake_id":"` + begun.HandshakeID + `","code_verifier":"` + verifier + `"}`
	w = postJSONTo(t, a.srv, "/api/v1/auth/cli/claim", claim)
	if w.Code != http.StatusOK {
		t.Fatalf("claim on A = %d %s; want 200", w.Code, w.Body.String())
	}
	var got struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil || got.Token != "plaintext-tok" {
		t.Fatalf("claim token = %q, %v; want the token B approved", got.Token, err)
	}
	// Claimed once, for the whole deployment.
	if w := postJSONTo(t, b.srv, "/api/v1/auth/cli/claim", claim); w.Code != http.StatusNotFound {
		t.Errorf("second claim on B = %d; want 404", w.Code)
	}
}

// TestGitHubStateAcrossServers: a GitHub sign-in's state stored by the
// server that sent the browser to GitHub is taken, once, by the server the
// callback reaches.
func TestGitHubStateAcrossServers(t *testing.T) {
	t.Parallel()
	servers, _ := newSharedServers(t, 2)
	a := githuboauth.NewSharedPendingStore(servers[0].pg, time.Now)
	b := githuboauth.NewSharedPendingStore(servers[1].pg, time.Now)
	ctx := context.Background()
	if err := a.Put(ctx, "state-1", githuboauth.Pending{Next: "/joel", ClientKey: "198.51.100.7", ExpiresAt: time.Now().Add(10 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	p, ok, err := b.Take(ctx, "state-1")
	if err != nil || !ok || p.Next != "/joel" {
		t.Fatalf("Take on B = %+v, %v, %v; want A's state", p, ok, err)
	}
	if _, ok, _ := a.Take(ctx, "state-1"); ok {
		t.Error("A took the state B already took")
	}
}

// TestCLIClaimWhileSharedStateIsDown: a claim whose store cannot answer
// keeps gs polling (425), never a 404 that would end the login.
func TestCLIClaimWhileSharedStateIsDown(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	dead := dbtest.Open(t)
	pg, err := ttlstore.NewPostgres(dead, dead, "test-secret-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithCLIHandshake(clihandshake.NewSharedStore(pg, time.Now, devices.NewPostgresStore(dbtest.Open(t))))
	closeDB(t, dead)

	w := postJSONTo(t, srv.Server, "/api/v1/auth/cli/claim", `{"handshake_id":"h","code_verifier":"v"}`)
	if w.Code != http.StatusTooEarly || w.Header().Get("Retry-After") == "" {
		t.Fatalf("claim = %d (Retry-After %q) %s; want 425 with Retry-After", w.Code, w.Header().Get("Retry-After"), w.Body.String())
	}
	w = postJSONTo(t, srv.Server, "/api/v1/auth/cli/begin", `{"code_challenge":"`+sha256Hex("v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")+`","device_name":"x"}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("begin = %d %s; want 503", w.Code, w.Body.String())
	}
}

func closeDB(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	if err := sqlDB.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
		t.Fatal(err)
	}
}

// TestRecoveryCodeLimitAcrossServers: the recovery code attempt budget is
// one for the deployment, so a client that spends it on one server is
// refused on the other.
func TestRecoveryCodeLimitAcrossServers(t *testing.T) {
	t.Parallel()
	servers, _ := newSharedServers(t, 2)
	ctx := context.Background()
	key := "198.51.100.9"
	for i := range recoveryCodeIPBurst {
		ok, err := servers[i%2].srv.recoveryCodeIPLimiter.Allow(ctx, key)
		if err != nil || !ok {
			t.Fatalf("attempt %d = %v, %v; want allowed", i, ok, err)
		}
	}
	for _, s := range servers {
		if ok, err := s.srv.recoveryCodeIPLimiter.Allow(ctx, key); err != nil || ok {
			t.Fatalf("attempt past the shared burst = %v, %v; want refused", ok, err)
		}
	}
}
