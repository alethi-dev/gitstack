package telemetry

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestHostOnlyStripsScheme(t *testing.T) {
	cases := map[string]string{
		"https://us.i.posthog.com":        "us.i.posthog.com",
		"https://us.i.posthog.com/":       "us.i.posthog.com",
		"http://localhost:8000":           "localhost:8000",
		"http://localhost:8000/v1/traces": "localhost:8000",
		"us.i.posthog.com":                "us.i.posthog.com",
		"":                                "",
	}
	for in, want := range cases {
		if got := hostOnly(in); got != want {
			t.Errorf("hostOnly(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDisabledTelemetryIsInert(t *testing.T) {
	var tp *Telemetry // nil receiver must not panic
	if tp.Enabled() {
		t.Fatal("nil telemetry reports enabled")
	}
	tp.RecordServerRequest(context.Background(), "/x", "GET", 200, 0.1) // no panic
	if h := tp.LogHandler(); h != nil {
		t.Fatal("nil telemetry returned a log handler")
	}
	if err := tp.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Disabled by config (no token) is also inert.
	d, err := New(context.Background(), Config{Enabled: true, Token: ""})
	if err != nil {
		t.Fatal(err)
	}
	if d.Enabled() {
		t.Fatal("empty-token telemetry reports enabled")
	}
}

func TestEnabledTelemetryConstructs(t *testing.T) {
	// Hermetic: Endpoint overrides Host, pinning the exporters to a dead
	// loopback so neither New nor Shutdown's flush dials the real PostHog ingest.
	tp, err := New(context.Background(), Config{
		Enabled: true, Token: "phc_test",
		Host: "https://us.i.posthog.com", Endpoint: "127.0.0.1:1", SampleRate: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !tp.Enabled() {
		t.Fatal("enabled telemetry reports disabled")
	}
	if tp.Tracer() == nil || tp.LogHandler() == nil {
		t.Fatal("tracer/loghandler nil on enabled telemetry")
	}
	// Recording must not panic and must be non-blocking.
	tp.RecordServerRequest(context.Background(), "/repos/{ns}/{name}", "GET", 200, 0.01)

	// Shutdown must not hang or panic. Its flush hits the dead loopback and is
	// refused instantly, so it returns an export error we deliberately ignore
	// (asserting a clean nil would require a reachable OTLP endpoint).
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tp.Shutdown(ctx)
}

// A self-host has no PostHog key: with an OTLP endpoint URL of its own,
// traces, metrics and logs go to the standard OTLP/HTTP paths under it,
// with the headers OTEL_EXPORTER_OTLP_HEADERS names.
func TestSelfHostCollector(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "authorization=Bearer collector-token")
	var mu sync.Mutex
	got := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		got[r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
	}))
	defer srv.Close()

	tel, err := New(context.Background(), Config{Enabled: true, Endpoint: srv.URL + "/", SampleRate: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !tel.Enabled() || tel.Target() != srv.URL {
		t.Fatalf("Enabled %v, Target %q; want true, %q", tel.Enabled(), tel.Target(), srv.URL)
	}
	ctx, end := tel.Span(context.Background(), "push")
	end()
	tel.RecordServerRequest(ctx, "/x", "GET", 200, 0.01)
	_ = slog.New(tel.LogHandler()).Handler().Handle(ctx, slog.NewRecord(time.Now(), slog.LevelError, "boom", 0))
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := tel.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range []string{"/v1/traces", "/v1/metrics", "/v1/logs"} {
		if got[p] != "Bearer collector-token" {
			t.Errorf("%s: Authorization %q; want the collector's header (requests %v)", p, got[p], got)
		}
	}
}

// Without a PostHog key, an endpoint that is no http(s) URL leaves
// telemetry off rather than stopping the server; with neither, it is off.
func TestSelfHostCollectorNeedsAURL(t *testing.T) {
	for _, endpoint := range []string{"", "collector:4318", "ftp://collector"} {
		tel, err := New(context.Background(), Config{Enabled: true, Endpoint: endpoint})
		if err != nil || tel.Enabled() {
			t.Errorf("New(endpoint %q) = enabled %v, %v; want off and no error", endpoint, tel.Enabled(), err)
		}
	}
}
