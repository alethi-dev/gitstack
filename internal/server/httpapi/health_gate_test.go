package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/readygate"
)

// While the ready gate is closed the health check still answers 200, says
// which step the gate waits on and since when, keeps the step's error out
// of its public body, and leaves the database unprobed. Every other request
// gets the gate's 503. Once the gate opens the check reports it ready.
func TestHealthReportsTheReadyGate(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	srv.WithAdminDB(dbtest.Open(t))
	gate := readygate.New()
	release := make(chan struct{})
	gate.Prepare("database", func(ctx context.Context) error {
		select {
		case <-release:
			return nil
		default:
			return errors.New("dial tcp 10.0.0.7:5432: connection refused")
		}
	})
	srv.WithReadyGate(gate)
	h := gate.Wrap(srv.Handler())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { gate.Run(ctx); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); gate.Status().Err == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the gate never tried the database")
		}
	}

	health := func() (int, map[string]any, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/health", nil))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("health body %q: %v", rec.Body.String(), err)
		}
		return rec.Code, out, rec.Body.String()
	}
	code, out, body := health()
	app, _ := out["app"].(map[string]any)
	if code != http.StatusOK || app["ready"] != false || app["waiting_on"] != "database" || app["since"] == "" || out["db"] != "waiting" {
		t.Fatalf("closed gate health = %d %s; want 200, waiting on database, db waiting", code, body)
	}
	for _, leak := range []string{"10.0.0.7", "connection refused"} {
		if strings.Contains(body, leak) {
			t.Fatalf("health body leaks %q: %s", leak, body)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/me", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(protocol.HeaderServer) == "" {
		t.Fatalf("closed gate /api/v1/me = %d, %s %q; want 503 naming the build", rec.Code, protocol.HeaderServer, rec.Header().Get(protocol.HeaderServer))
	}
	// A probe carrying credentials is not authenticated while the gate is
	// closed: no user or device read before the database is ready.
	if code := bearerHealth(h, "nope"); code != http.StatusOK {
		t.Fatalf("closed gate health with an unknown token = %d; want 200, its credentials unread", code)
	}

	close(release) // the next attempt, a second from now, succeeds
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the gate did not open after the database came back")
	}
	code, out, body = health()
	app, _ = out["app"].(map[string]any)
	if code != http.StatusOK || app["ready"] != true || app["waiting_on"] != nil || out["db"] != "ok" {
		t.Fatalf("open gate health = %d %s; want 200 and ready", code, body)
	}
	if code := bearerHealth(h, "nope"); code != http.StatusUnauthorized {
		t.Fatalf("open gate health with an unknown token = %d; want 401, as before the gate", code)
	}
}

// The ready check answers 503 while the gate is closed and while its
// warm-ups run, naming what it waits on, then answers as the health check.
func TestReadyWaitsForTheGateAndWarmUps(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	srv.WithAdminDB(dbtest.Open(t))
	gate := readygate.New()
	release := make(chan struct{})
	gate.Prepare("database", func(ctx context.Context) error {
		<-release
		return nil
	})
	warmed := gate.WarmUp("repo caches")
	srv.WithReadyGate(gate)
	h := gate.Wrap(srv.Handler())
	ready := func() (int, map[string]any, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/ready", nil))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("ready body %q: %v", rec.Body.String(), err)
		}
		return rec.Code, out, rec.Body.String()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go gate.Run(ctx)
	code, out, body := ready()
	if app, _ := out["app"].(map[string]any); code != http.StatusServiceUnavailable || app["ready"] != false {
		t.Fatalf("closed gate ready = %d %s; want 503, not ready", code, body)
	}
	close(release)
	select {
	case <-gate.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the gate did not open")
	}
	code, out, body = ready()
	if app, _ := out["app"].(map[string]any); code != http.StatusServiceUnavailable || app["ready"] != true || app["warming"] != "repo caches" {
		t.Fatalf("warming ready = %d %s; want 503, ready, warming repo caches", code, body)
	}
	warmed()
	code, out, body = ready()
	if app, _ := out["app"].(map[string]any); code != http.StatusOK || app["warm"] != true || out["db"] != "ok" {
		t.Fatalf("warm ready = %d %s; want 200, warm, db ok", code, body)
	}
}

func bearerHealth(h http.Handler, token string) int {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	h.ServeHTTP(rec, req)
	return rec.Code
}
