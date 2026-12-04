package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const deployedSHA = "0123456789abcdef0123456789abcdef01234567"

// healthServer answers the health check with each reply in turn, the last
// one from then on.
func healthServer(t *testing.T, replies ...func(w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			http.NotFound(w, r)
			return
		}
		i := min(int(n.Add(1))-1, len(replies)-1)
		replies[i](w)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func reply(build string, status int, body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set(serverVersionHeader, build)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func waitFor(srv *httptest.Server, timeout time.Duration) error {
	return WaitHealthy(context.Background(), HealthWait{
		URL: srv.URL, Commit: deployedSHA, Timeout: timeout, Poll: time.Millisecond,
		Log: func(string, ...any) {},
	})
}

const (
	newBuild = "2026.11.01-0123456"
	oldBuild = "2026.10.31-fedcba9"
	ready    = `{"app":{"ready":true,"since":"2026-11-01T13:00:00Z"},"db":"ok"}`
	closed   = `{"app":{"ready":false,"waiting_on":"database","since":"2026-11-01T13:00:00Z"},"db":"waiting"}`
)

// The old build serving, then the new one with its gate closed, then open:
// the wait ends once the new build says it is ready.
func TestWaitHealthyWaitsForTheBuildAndTheGate(t *testing.T) {
	srv := healthServer(t,
		reply(oldBuild, 200, ready),
		reply(newBuild, 200, closed),
		reply(newBuild, 200, ready),
	)
	if err := waitFor(srv, 5*time.Second); err != nil {
		t.Fatalf("WaitHealthy = %v; want nil", err)
	}
}

// A gate that never opens fails the deploy, naming the step it waits on.
func TestWaitHealthyFailsOnAClosedGate(t *testing.T) {
	srv := healthServer(t, reply(newBuild, 200, closed))
	err := waitFor(srv, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), `waiting on "database"`) {
		t.Fatalf("WaitHealthy = %v; want a failure naming the step the gate waits on", err)
	}
}

// The previous build still answering is not success.
func TestWaitHealthyFailsWhileTheOldBuildServes(t *testing.T) {
	srv := healthServer(t, reply(oldBuild, 200, ready))
	err := waitFor(srv, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), oldBuild) {
		t.Fatalf("WaitHealthy = %v; want a failure naming the build that answers", err)
	}
}

// An unhealthy check from the new build is not success either.
func TestWaitHealthyFailsOnAnUnhealthyCheck(t *testing.T) {
	srv := healthServer(t, reply(newBuild, 503, `{"error":"component unavailable"}`))
	err := waitFor(srv, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("WaitHealthy = %v; want a failure naming the status", err)
	}
}

// A build stamped with its release names the commit in its metadata, and
// an older build ID still names it after the "-", so a rollback to a build
// from before release stamping is still recognized.
func TestWaitHealthyReadsBothBuildIDForms(t *testing.T) {
	for _, build := range []string{"0.12.0+2026.11.01.0123456", newBuild} {
		srv := healthServer(t, reply(oldBuild, 200, ready), reply(build, 200, ready))
		if err := waitFor(srv, 5*time.Second); err != nil {
			t.Errorf("build %q: WaitHealthy = %v; want nil", build, err)
		}
	}
	srv := healthServer(t, reply("0.12.0+2026.11.01.fedcba9", 200, ready))
	if err := waitFor(srv, 300*time.Millisecond); err == nil {
		t.Error("WaitHealthy = nil for another commit's release build; want a failure")
	}
}

func TestBuildCommit(t *testing.T) {
	for build, want := range map[string]string{
		"0.12.0+2026.11.01.a1b2c3d":      "a1b2c3d",
		"0.12.0-rc.1+2026.11.01.a1b2c3d": "a1b2c3d",
		"2026.10.18-076b461":             "076b461",
		"0.12.0":                         "",
		"dev":                            "",
		"":                               "",
	} {
		if got := buildCommit(build); got != want {
			t.Errorf("buildCommit(%q) = %q; want %q", build, got, want)
		}
	}
}

// A build from before the gate has no app state: its 200 is enough.
func TestWaitHealthyAcceptsABuildWithoutTheGate(t *testing.T) {
	srv := healthServer(t, reply(newBuild, 200, `{"db":"ok","version":"0.1.0"}`))
	if err := waitFor(srv, 5*time.Second); err != nil {
		t.Fatalf("WaitHealthy = %v; want nil for a build without the gate", err)
	}
}
