package log

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"testing"
)

func TestContextWithAddsAttrsToContextCalls(t *testing.T) {
	var buf bytes.Buffer
	Init(WithWriter(&buf))
	t.Cleanup(func() { Init() })

	ctx := ContextWith(context.Background(), "request_id", "abc")
	ctx = ContextWith(ctx, "user", "dev")
	InfoContext(ctx, "hello", "k", "v")

	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, buf.String())
	}
	if rec["request_id"] != "abc" || rec["user"] != "dev" || rec["k"] != "v" {
		t.Errorf("missing context attrs: %v", rec)
	}
}

func TestContextWithNotAddedWithoutContext(t *testing.T) {
	var buf bytes.Buffer
	Init(WithWriter(&buf))
	t.Cleanup(func() { Init() })

	Info("plain")
	if strings.Contains(buf.String(), "request_id") {
		t.Errorf("plain call carried a context attr: %s", buf.String())
	}
}

// Set wraps every logger it installs, and the server builds new loggers on
// top of L().Handler() (the PostHog capture wrapper, the OTLP fanout). The
// attrs must still appear once per record, not once per layer.
func TestContextWithAppliedOnceThroughNestedSet(t *testing.T) {
	var buf bytes.Buffer
	Init(WithWriter(&buf))
	t.Cleanup(func() { Init() })
	Set(slog.New(slog.NewMultiHandler(L().Handler())))
	Set(slog.New(slog.NewMultiHandler(L().Handler())))

	InfoContext(ContextWith(context.Background(), "request_id", "abc"), "hello")
	if n := strings.Count(buf.String(), `"request_id"`); n != 1 {
		t.Errorf("request_id appears %d times, want 1: %s", n, buf.String())
	}
}

// An Error record whose error is a cancelled request logs at Info; a
// deadline that passed, or any other error, stays an Error.
func TestCanceledErrorLogsAtInfo(t *testing.T) {
	var buf bytes.Buffer
	Init(WithWriter(&buf))
	t.Cleanup(func() { Init() })

	wrapped := fmt.Errorf("lookup: %w", context.Canceled)
	cases := []struct {
		err  error
		want string
	}{
		{context.Canceled, "INFO"},
		{wrapped, "INFO"},
		{context.DeadlineExceeded, "ERROR"},
		{errors.New("disk I/O error"), "ERROR"},
	}
	for _, c := range cases {
		buf.Reset()
		Error("users store: lookup by ulid", "err", c.err)
		var rec map[string]any
		if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
			t.Fatalf("not JSON: %v\n%s", err, buf.String())
		}
		if rec["level"] != c.want {
			t.Errorf("err %v: level %v, want %s", c.err, rec["level"], c.want)
		}
	}
}

// A command stopped because its request was canceled returns the signal, not
// context.Canceled. It logs at Info only while the record's context is
// canceled: a command killed under a live request, one stopped at a deadline
// and one that failed on its own stay errors.
func TestCanceledCommandLogsAtInfo(t *testing.T) {
	var buf bytes.Buffer
	Init(WithWriter(&buf))
	t.Cleanup(func() { Init() })

	canceledCtx, cancel := context.WithCancel(context.Background())
	stopped := exec.CommandContext(canceledCtx, "sleep", "30")
	if err := stopped.Start(); err != nil {
		t.Fatal(err)
	}
	cancel()
	signalErr := stopped.Wait()
	if signalErr == nil || errors.Is(signalErr, context.Canceled) {
		t.Fatalf("stopped command's err = %v, want its signal", signalErr)
	}
	exitErr := exec.Command("sh", "-c", "exit 3").Run()
	expired, stop := context.WithTimeout(context.Background(), 0)
	defer stop()

	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{"canceled request", canceledCtx, fmt.Errorf("git rev-parse: %w", signalErr), "INFO"},
		{"live request", context.Background(), signalErr, "ERROR"},
		{"deadline passed", expired, signalErr, "ERROR"},
		{"failed on its own", canceledCtx, exitErr, "ERROR"},
	}
	for _, c := range cases {
		buf.Reset()
		ErrorContext(c.ctx, "internal error", "code", "diff_failed", "err", c.err)
		var rec map[string]any
		if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
			t.Fatalf("%s: not JSON: %v\n%s", c.name, err, buf.String())
		}
		if rec["level"] != c.want {
			t.Errorf("%s: level %v, want %s", c.name, rec["level"], c.want)
		}
	}
}

// Error-level handlers below the logger (the PostHog capture) never see
// a cancelled request's record at Error.
func TestCanceledErrorSkipsErrorHandlers(t *testing.T) {
	var levels []slog.Level
	Set(slog.New(levelRecorder{&levels}))
	t.Cleanup(func() { Init() })

	Error("users store: lookup by handle", "err", context.Canceled)
	Error("users store: lookup by handle", "err", errors.New("boom"))
	if len(levels) != 2 || levels[0] != slog.LevelInfo || levels[1] != slog.LevelError {
		t.Errorf("levels = %v; want [INFO ERROR]", levels)
	}
}

type levelRecorder struct{ levels *[]slog.Level }

func (h levelRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h levelRecorder) Handle(_ context.Context, r slog.Record) error {
	*h.levels = append(*h.levels, r.Level)
	return nil
}
func (h levelRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h levelRecorder) WithGroup(string) slog.Handler      { return h }

// OnError hears each Error record once, with its context, however many
// contextHandlers wrap the handler; a canceled request's error, moved down
// to Info, is not one.
func TestOnError(t *testing.T) {
	prev := L()
	t.Cleanup(func() { Set(prev); OnError(nil) })
	var buf bytes.Buffer
	Set(slog.New(slog.NewTextHandler(&buf, nil)))
	Set(slog.New(contextHandler{inner: L().Handler()})) // nested, as Set over L() makes it
	type k struct{}
	var got []any
	OnError(func(ctx context.Context) { got = append(got, ctx.Value(k{})) })
	ctx := context.WithValue(context.Background(), k{}, "job-a")
	ErrorContext(ctx, "failed")
	WarnContext(ctx, "only a warning")
	ErrorContext(ctx, "gone", "err", context.Canceled)
	Error("no context")
	if len(got) != 2 || got[0] != "job-a" || got[1] != nil {
		t.Errorf("OnError heard %v; want job-a once, then the context-less error", got)
	}
}
