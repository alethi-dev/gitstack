package log

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"sync/atomic"
	"syscall"
)

type ctxAttrsKey struct{}

// appliedKey marks a context whose attrs an outer contextHandler already
// added to the record, so a contextHandler nested deeper in the chain (Set
// wraps every logger it installs, including ones built on top of an earlier
// L().Handler()) does not add them twice.
type appliedKey struct{}

// errorSeenKey marks a context whose Error record an outer contextHandler
// already passed to the OnError func.
type errorSeenKey struct{}

var onError atomic.Pointer[func(context.Context)]

// OnError has f called with the context of every record logged at Error
// level, once a record, after a canceled request's errors are moved down
// to Info. The server counts the error lines of background jobs with it
// (errcount). f must be cheap and must not log. nil removes it.
func OnError(f func(context.Context)) {
	if f == nil {
		onError.Store(nil)
		return
	}
	onError.Store(&f)
}

// ContextWith returns a copy of ctx carrying args (slog key/value pairs or
// slog.Attr values) that every *Context log call made with ctx, or a context
// derived from it, adds to its record. The HTTP server uses it to stamp each
// request's request_id on all of that request's log lines.
func ContextWith(ctx context.Context, args ...any) context.Context {
	if len(args) == 0 {
		return ctx
	}
	var r slog.Record
	r.Add(args...)
	attrs := append([]slog.Attr(nil), contextAttrs(ctx)...)
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a)
		return true
	})
	return context.WithValue(ctx, ctxAttrsKey{}, attrs)
}

func contextAttrs(ctx context.Context) []slog.Attr {
	if ctx == nil {
		return nil
	}
	attrs, _ := ctx.Value(ctxAttrsKey{}).([]slog.Attr)
	return attrs
}

// contextHandler adds the attrs ContextWith stored on the context to each
// record before passing it on.
type contextHandler struct {
	inner slog.Handler
}

func (h contextHandler) Enabled(ctx context.Context, lvl slog.Level) bool {
	return h.inner.Enabled(ctx, lvl)
}

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError && canceled(ctx, r) {
		// A request the client gave up on (a closed tab, a dropped
		// connection) fails its reads with context.Canceled, or with the
		// signal that stopped its git; that is not the server failing, so it logs at Info and never reaches the
		// Error-level exception capture (analytics.slogCaptureHandler).
		if !h.inner.Enabled(ctx, slog.LevelInfo) {
			return nil
		}
		r = r.Clone()
		r.Level = slog.LevelInfo
	}
	if r.Level >= slog.LevelError && ctx != nil && ctx.Value(errorSeenKey{}) == nil {
		if f := onError.Load(); f != nil {
			(*f)(ctx)
		}
		ctx = context.WithValue(ctx, errorSeenKey{}, true)
	}
	if attrs := contextAttrs(ctx); len(attrs) > 0 && ctx.Value(appliedKey{}) == nil {
		r = r.Clone()
		r.AddAttrs(attrs...)
		ctx = context.WithValue(ctx, appliedKey{}, true)
	}
	return h.inner.Handle(ctx, r)
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{inner: h.inner.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{inner: h.inner.WithGroup(name)}
}

// canceled reports whether one of r's error attrs is a canceled request's:
// context.Canceled, or a command ended by a signal once ctx was canceled.
// exec.CommandContext stops a command whose context ends and returns the
// signal, not context.Canceled, so ctx tells that from a command something
// else killed (the kernel, out of memory). A deadline that passed
// (context.DeadlineExceeded) stays an error: that is the server too slow,
// not the client gone.
func canceled(ctx context.Context, r slog.Record) bool {
	gone := ctx != nil && errors.Is(ctx.Err(), context.Canceled)
	found := false
	r.Attrs(func(a slog.Attr) bool {
		err, ok := a.Value.Any().(error)
		found = ok && (errors.Is(err, context.Canceled) || gone && signaled(err))
		return !found
	})
	return found
}

// signaled reports whether err is a command's that ended on a signal.
func signaled(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	ws, ok := exit.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled()
}
