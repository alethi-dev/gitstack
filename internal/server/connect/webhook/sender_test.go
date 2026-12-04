package webhook

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

// Post reads the body only up to its limit, and refuses a longer one.
func TestPostReadLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(strings.Repeat("x", 64)))
	}))
	t.Cleanup(srv.Close)
	s := Sender{AllowPrivate: true, AllowLoopback: true}
	p := Post{URL: srv.URL, Secret: "s", Event: "list", Delivery: "d", Body: []byte("{}"), Timeout: time.Second, ReadLimit: 64}
	res, err := s.Post(context.Background(), p)
	if err != nil || res.Status != http.StatusTeapot || len(res.Body) != 64 {
		t.Fatalf("Post = %d %q, %v", res.Status, res.Body, err)
	}
	p.ReadLimit = 63
	if _, err := s.Post(context.Background(), p); !errors.Is(err, ErrResponseTooLarge) {
		t.Errorf("Post over the limit = %v, want ErrResponseTooLarge", err)
	}
	p.ReadLimit = 0
	if res, err := s.Post(context.Background(), p); err != nil || res.Body != nil {
		t.Errorf("Post with no limit read %q, %v", res.Body, err)
	}
}

// A POST that gets no answer says why in a few words, and its text never
// carries the URL (its path and query may carry a secret) or the address
// the host resolved to, as Go's own error does; errors.Is still sees
// what is underneath.
func TestPostFailureTextHidesTheURL(t *testing.T) {
	const secretPath = "/hook/T0K3N?key=s3cret"
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	hold := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hold }))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(hold) })
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(untrusted.Close)

	// The detail goes to the server log, which is read outside the repo's
	// access model, so it must not carry the path or query either.
	var logs bytes.Buffer
	prev := log.L()
	log.Set(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { log.Set(prev) })

	loop := Sender{AllowPrivate: true, AllowLoopback: true}
	for _, tc := range []struct {
		name   string
		s      Sender
		url    string
		reason string
		is     error
	}{
		{"connection refused", loop, closedURL, "connection refused", nil},
		{"timed out", loop, slow.URL, "timed out", nil},
		{"TLS error", loop, untrusted.URL, "TLS error", nil},
		{"refused address", Sender{}, untrusted.URL, "GitStack does not deliver to that address", ErrRefusedAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Post{URL: tc.url + secretPath, Secret: "s", Event: "review", Delivery: "d", Body: []byte("{}"), Timeout: 300 * time.Millisecond}
			_, err := tc.s.Post(context.Background(), p)
			var re *ReachError
			if !errors.As(err, &re) {
				t.Fatalf("Post = %v (%T), want a *ReachError", err, err)
			}
			msg := err.Error()
			if !strings.Contains(msg, "("+tc.reason+")") {
				t.Errorf("error %q does not say %q", msg, tc.reason)
			}
			for _, leak := range []string{"T0K3N", "s3cret", "/hook", "127.0.0.1", "dial"} {
				if strings.Contains(msg, leak) {
					t.Errorf("error %q carries %q", msg, leak)
				}
			}
			for _, leak := range []string{"T0K3N", "s3cret", "/hook"} {
				if strings.Contains(logs.String(), leak) {
					t.Errorf("log %q carries %q", logs.String(), leak)
				}
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("errors.Is(%v, %v) = false", err, tc.is)
			}
		})
	}
}
