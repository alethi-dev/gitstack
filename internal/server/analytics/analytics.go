// Package analytics is the thin GitStack wrapper around the PostHog Go
// SDK. The zero/nil Client is a safe no-op, so call sites never check
// whether analytics is configured — they just call Capture and friends.
package analytics

import (
	"context"
	"time"

	"github.com/posthog/posthog-go"
	"go.opentelemetry.io/otel/trace"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/requestid"
)

// enqueuer is the slice of posthog.Client this package uses. Narrow so
// tests can fake it without implementing the SDK's feature-flag surface.
type enqueuer interface {
	Enqueue(posthog.Message) error
	Close() error
}

// Client captures product events and exceptions. Nil and disabled
// clients no-op on every method.
type Client struct {
	ph   enqueuer
	key  string
	host string
}

// New returns a Client. An empty apiKey returns a disabled client; all
// methods become no-ops.
func New(apiKey, host string) *Client {
	if apiKey == "" {
		return &Client{}
	}
	ph, err := posthog.NewWithConfig(apiKey, posthog.Config{Endpoint: host})
	if err != nil {
		log.Error("posthog client init failed; analytics disabled", "err", err)
		return &Client{}
	}
	return &Client{ph: ph, key: apiKey, host: host}
}

// Enabled reports whether events will actually be sent.
func (c *Client) Enabled() bool { return c != nil && c.ph != nil }

// Key returns the publishable project API key ("" when disabled).
func (c *Client) Key() string {
	if c == nil {
		return ""
	}
	return c.key
}

// Host returns the upstream ingestion endpoint ("" when disabled).
func (c *Client) Host() string {
	if c == nil {
		return ""
	}
	return c.host
}

// Capture enqueues a product event for distinctID. Empty distinctID
// events are dropped — every call site passes a user ULID.
func (c *Client) Capture(distinctID, event string, props map[string]any) {
	if !c.Enabled() || distinctID == "" {
		return
	}
	p := posthog.NewProperties()
	for k, v := range props {
		p.Set(k, v)
	}
	// Enqueue failures are dropped silently: analytics must never feed
	// back into the logging path it instruments (the slog wrapper).
	_ = c.ph.Enqueue(posthog.Capture{
		DistinctId: distinctID,
		Event:      event,
		Properties: p,
	})
}

// captureLogException sends an Error-level log record as a PostHog
// exception. Type = the log message (stable across occurrences, so
// PostHog groups them); value = the flattened attrs. A record logged
// while serving a request carries the request's ID as request_id, so a
// user's error reference finds the event. One logged under a span carries
// trace_id and span_id (W3C hex), the trace to open in PostHog's tracing.
func (c *Client) captureLogException(ctx context.Context, msg, attrs string) {
	if !c.Enabled() {
		return
	}
	ex := posthog.NewDefaultException(time.Now(), "gitstack-server", msg, attrs)
	ex.Properties = posthog.NewProperties()
	if id := requestid.From(ctx); id != "" {
		ex.Properties.Set(requestid.LogKey, id)
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		ex.Properties.Set("trace_id", sc.TraceID().String())
		ex.Properties.Set("span_id", sc.SpanID().String())
	}
	_ = c.ph.Enqueue(withBuild(ex))
}

// withBuild tags a server exception with the build that raised it
// (buildinfo.Version: the build ID in production, "dev" locally), so an
// error can be tied to a deploy.
func withBuild(ex posthog.Exception) posthog.Exception {
	if ex.Properties == nil {
		ex.Properties = posthog.NewProperties()
	}
	ex.Properties.Set("build", buildinfo.Version)
	return ex
}

// Close flushes the async batch queue. Call on server shutdown.
func (c *Client) Close() error {
	if !c.Enabled() {
		return nil
	}
	return c.ph.Close()
}
