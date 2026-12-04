package analytics

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/posthog/posthog-go"
	"go.opentelemetry.io/otel/trace"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/server/requestid"
)

func newTestLogger(c *Client) (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	inner := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	return slog.New(NewSlogCaptureHandler(inner, c)), &buf
}

func TestSlogCapturesErrorLevel(t *testing.T) {
	f := &fakeEnqueuer{}
	c := &Client{ph: f, key: "phc_x"}
	logger, buf := newTestLogger(c)

	logger.Error("internal error", "code", "store", "err", errors.New("disk full"))

	if len(f.msgs) != 1 {
		t.Fatalf("captured %d msgs, want 1", len(f.msgs))
	}
	ex, ok := f.msgs[0].(posthog.Exception)
	if !ok {
		t.Fatalf("msg type %T, want posthog.Exception", f.msgs[0])
	}
	if got := ex.Properties["build"]; got != buildinfo.Version {
		t.Errorf("build property = %v, want %q", got, buildinfo.Version)
	}
	if buf.Len() == 0 {
		t.Error("inner handler did not receive the record")
	}
}

func TestSlogIgnoresBelowError(t *testing.T) {
	f := &fakeEnqueuer{}
	c := &Client{ph: f, key: "phc_x"}
	logger, _ := newTestLogger(c)

	logger.Info("request", "status", 200)
	logger.Warn("slow query", "ms", 900)

	if len(f.msgs) != 0 {
		t.Errorf("captured %d msgs, want 0", len(f.msgs))
	}
}

func TestSlogWithAttrsAndGroupsStillCapture(t *testing.T) {
	f := &fakeEnqueuer{}
	c := &Client{ph: f, key: "phc_x"}
	logger, _ := newTestLogger(c)

	logger.With("repo", "joel/x").WithGroup("g").Error("boom", "err", errors.New("nope"))

	if len(f.msgs) != 1 {
		t.Fatalf("captured %d msgs, want 1", len(f.msgs))
	}
}

func TestSlogExceptionCarriesRequestID(t *testing.T) {
	f := &fakeEnqueuer{}
	c := &Client{ph: f, key: "phc_x"}
	logger, _ := newTestLogger(c)

	logger.ErrorContext(requestid.With(context.Background(), "abcdefgh23"), "boom")
	logger.Error("outside a request")

	if len(f.msgs) != 2 {
		t.Fatalf("captured %d msgs, want 2", len(f.msgs))
	}
	in := f.msgs[0].(posthog.Exception)
	if got := in.Properties[requestid.LogKey]; got != "abcdefgh23" {
		t.Errorf("request exception request_id = %v, want abcdefgh23", got)
	}
	out := f.msgs[1].(posthog.Exception)
	if _, ok := out.Properties[requestid.LogKey]; ok {
		t.Errorf("exception outside a request carries request_id: %v", out.Properties)
	}
}

func TestSlogExceptionCarriesTraceID(t *testing.T) {
	f := &fakeEnqueuer{}
	c := &Client{ph: f, key: "phc_x"}
	logger, _ := newTestLogger(c)

	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{0x5c, 0x72, 0x8d, 0xa6, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
		SpanID:     trace.SpanID{0xf5, 0xbd, 0xcc, 0xe2, 1, 2, 3, 4},
		TraceFlags: trace.FlagsSampled,
	})
	logger.ErrorContext(trace.ContextWithSpanContext(context.Background(), sc), "boom")
	logger.Error("outside a span")

	if len(f.msgs) != 2 {
		t.Fatalf("captured %d msgs, want 2", len(f.msgs))
	}
	in := f.msgs[0].(posthog.Exception)
	if got := in.Properties["trace_id"]; got != sc.TraceID().String() {
		t.Errorf("trace_id = %v, want %s", got, sc.TraceID())
	}
	if got := in.Properties["span_id"]; got != sc.SpanID().String() {
		t.Errorf("span_id = %v, want %s", got, sc.SpanID())
	}
	out := f.msgs[1].(posthog.Exception)
	if _, ok := out.Properties["trace_id"]; ok {
		t.Errorf("exception outside a span carries trace_id: %v", out.Properties)
	}
}
