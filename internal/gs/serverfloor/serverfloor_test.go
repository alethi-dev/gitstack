package serverfloor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/serverstate"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

// fakeServer answers its health endpoint with the version in *version and
// counts the calls.
type fakeServer struct {
	*httptest.Server
	version atomic.Value // string
	probes  atomic.Int32
}

func newFakeServer(t *testing.T, version string) *fakeServer {
	t.Helper()
	f := &fakeServer{}
	f.version.Store(version)
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		f.probes.Add(1)
		if v := f.version.Load().(string); v != "" {
			w.Header().Set(protocol.HeaderServer, v)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func checker(t *testing.T, c *clock) Checker {
	return Checker{
		Floor: "0.11.0",
		Path:  filepath.Join(t.TempDir(), serverstate.FileName),
		Now:   c.now,
		Probe: Probe,
	}
}

func TestRequire(t *testing.T) {
	for _, tc := range []struct {
		version string
		refused bool
	}{
		{"0.10.4", true},
		{"0.11.0-rc.1", true},
		{"0.11.0", false},
		{"0.12.1+2026.11.01.a1b2c3d", false},
		{"0.11.0+2026.11.01.a1b2c3d", false},
		{"dev", false},
		{"2026.10.18-05db118", false}, // a hosted build ID from before release stamping
		{"", false},                   // says nothing: not refused
		{"not a version", false},      // ignored as hostile, so unknown
	} {
		srv := newFakeServer(t, tc.version)
		c := checker(t, &clock{time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)})
		err := c.Require(context.Background(), srv.URL)
		if got := IsRefusal(err); got != tc.refused || (!tc.refused && err != nil) {
			t.Errorf("server %q: Require = %v; want refused %v", tc.version, err, tc.refused)
			continue
		}
		if !tc.refused {
			continue
		}
		if clierr.Code(err) != Code {
			t.Errorf("server %q: code %q; want %s", tc.version, clierr.Code(err), Code)
		}
		d := clierr.Describe(err)
		if d.Hint != "" || !strings.Contains(d.Message, "Ask the server's admin to upgrade it") ||
			!strings.Contains(d.Message, tc.version) || !strings.Contains(d.Message, "0.11.0") {
			t.Errorf("server %q: envelope %+v; want both versions, the admin, and no hint", tc.version, d)
		}
	}
}

// A version recorded within the hour is trusted; after it, the server is
// asked again.
func TestRequireProbesOncePerHour(t *testing.T) {
	srv := newFakeServer(t, "0.11.2")
	clk := &clock{time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)}
	c := checker(t, clk)
	for i := 0; i < 3; i++ {
		if err := c.Require(context.Background(), srv.URL); err != nil {
			t.Fatal(err)
		}
		clk.t = clk.t.Add(10 * time.Minute)
	}
	if n := srv.probes.Load(); n != 1 {
		t.Fatalf("probes in 30 minutes = %d; want 1", n)
	}
	clk.t = clk.t.Add(time.Hour)
	if err := c.Require(context.Background(), srv.URL); err != nil {
		t.Fatal(err)
	}
	if n := srv.probes.Load(); n != 2 {
		t.Fatalf("probes after an hour = %d; want 2", n)
	}
}

// A recorded version below the floor is asked again before refusing, so
// the admin's upgrade counts at once, without waiting out the hour.
func TestRequireReprobesBeforeRefusing(t *testing.T) {
	srv := newFakeServer(t, "0.10.0")
	clk := &clock{time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)}
	c := checker(t, clk)
	if err := c.Require(context.Background(), srv.URL); !IsRefusal(err) {
		t.Fatalf("old server: %v; want a refusal", err)
	}
	srv.version.Store("0.11.0")
	clk.t = clk.t.Add(time.Minute)
	if err := c.Require(context.Background(), srv.URL); err != nil {
		t.Fatalf("after the upgrade: %v; want nil", err)
	}
	if n := srv.probes.Load(); n != 2 {
		t.Fatalf("probes = %d; want 2", n)
	}
	if got := serverstate.Get(c.Path, srv.URL).Version; got != "0.11.0" {
		t.Fatalf("recorded version = %q; want 0.11.0", got)
	}
}

// A server that cannot be asked is not refused on what is on file: the
// command goes on and fails, if it does, with its own words.
func TestRequireUnreachableIsNotARefusal(t *testing.T) {
	srv := newFakeServer(t, "0.10.0")
	clk := &clock{time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)}
	c := checker(t, clk)
	if err := c.Require(context.Background(), srv.URL); !IsRefusal(err) {
		t.Fatalf("old server: %v; want a refusal", err)
	}
	srv.Close()
	if err := c.Require(context.Background(), srv.URL); err != nil {
		t.Fatalf("unreachable: %v; want nil", err)
	}
	if err := c.Require(context.Background(), ""); err != nil {
		t.Fatalf("no server: %v; want nil", err)
	}
}

// A server that refuses this gs answers the probe with 426; that refusal
// is returned as itself, never as server_upgrade_required.
func TestRequirePassesTheServersOwnRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(protocol.HeaderServer, "0.13.0")
		w.Header().Set(protocol.HeaderMinClient, "0.12.0")
		w.WriteHeader(http.StatusUpgradeRequired)
	}))
	defer srv.Close()
	c := checker(t, &clock{time.Now()})
	err := c.Require(context.Background(), srv.URL)
	var oe *gshttp.OutdatedError
	if !errors.As(err, &oe) || IsRefusal(err) {
		t.Fatalf("Require = %v; want the server's *gshttp.OutdatedError", err)
	}
}
