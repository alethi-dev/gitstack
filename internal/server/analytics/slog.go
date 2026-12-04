package analytics

import (
	"context"
	"log/slog"
	"strings"
)

// slogCaptureHandler forwards Error-level records to PostHog as
// exceptions while delegating everything (including the Error record
// itself) to the wrapped handler. Installed once at server startup by
// the analytics graft node; the gs CLI never installs it.
type slogCaptureHandler struct {
	inner  slog.Handler
	client *Client
}

// NewSlogCaptureHandler wraps inner so Error-level records are also
// captured as PostHog exceptions. With a disabled client it still
// delegates correctly (captures become no-ops).
func NewSlogCaptureHandler(inner slog.Handler, client *Client) slog.Handler {
	return &slogCaptureHandler{inner: inner, client: client}
}

func (h *slogCaptureHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *slogCaptureHandler) Handle(ctx context.Context, rec slog.Record) error {
	if rec.Level >= slog.LevelError && h.client.Enabled() {
		var parts []string
		rec.Attrs(func(a slog.Attr) bool {
			parts = append(parts, a.Key+"="+a.Value.String())
			return true
		})
		h.client.captureLogException(ctx, rec.Message, strings.Join(parts, " "))
	}
	return h.inner.Handle(ctx, rec)
}

func (h *slogCaptureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &slogCaptureHandler{inner: h.inner.WithAttrs(attrs), client: h.client}
}

func (h *slogCaptureHandler) WithGroup(name string) slog.Handler {
	return &slogCaptureHandler{inner: h.inner.WithGroup(name), client: h.client}
}
