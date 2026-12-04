// Package log is the project-wide logging proxy.
//
// Callers use log.Info / log.Error / log.InfoContext / etc. instead of
// importing log/slog directly. The underlying logger is set once at startup
// via Init, and may be swapped at any time via Set (e.g. for tests).
//
// Init must be called before any logging happens. If a log call is made
// before Init, it falls through to slog.Default() so tests don't crash.
package log

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
)

var current atomic.Pointer[slog.Logger]

// Option configures Init.
type Option func(*config)

type config struct {
	writer io.Writer
	level  string
}

// WithWriter routes log output to w (default os.Stderr).
func WithWriter(w io.Writer) Option { return func(c *config) { c.writer = w } }

// WithLevel sets the minimum level: "debug", "info", "warn", "error".
// Default "info".
func WithLevel(s string) Option { return func(c *config) { c.level = s } }

// Init builds and installs the global logger. Call once from main, before
// any other code logs.
func Init(opts ...Option) {
	c := config{writer: os.Stderr, level: "info"}
	for _, opt := range opts {
		opt(&c)
	}
	lv := ParseLevel(c.level)
	Set(slog.New(slog.NewJSONHandler(c.writer, &slog.HandlerOptions{Level: lv})))
}

// Set replaces the active logger. Useful for tests or runtime swaps. The
// installed logger adds ContextWith attrs to every *Context call, whatever
// handler l was built on.
func Set(l *slog.Logger) {
	if _, ok := l.Handler().(contextHandler); !ok {
		l = slog.New(contextHandler{inner: l.Handler()})
	}
	current.Store(l)
}

// L returns the active logger. Falls back to slog.Default() if Init was
// never called.
func L() *slog.Logger {
	if l := current.Load(); l != nil {
		return l
	}
	return slog.Default()
}

func Debug(msg string, args ...any) { L().Debug(msg, args...) }
func Info(msg string, args ...any)  { L().Info(msg, args...) }
func Warn(msg string, args ...any)  { L().Warn(msg, args...) }
func Error(msg string, args ...any) { L().Error(msg, args...) }

func DebugContext(ctx context.Context, msg string, args ...any) { L().DebugContext(ctx, msg, args...) }
func InfoContext(ctx context.Context, msg string, args ...any)  { L().InfoContext(ctx, msg, args...) }
func WarnContext(ctx context.Context, msg string, args ...any)  { L().WarnContext(ctx, msg, args...) }
func ErrorContext(ctx context.Context, msg string, args ...any) { L().ErrorContext(ctx, msg, args...) }
