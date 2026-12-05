package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// hook serves the answers in order, one per request, repeating the last,
// and records each request's body.
func hook(t *testing.T, answers ...func(w http.ResponseWriter)) (*httptest.Server, *atomic.Int32, *[]string) {
	t.Helper()
	var n atomic.Int32
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s with Content-Type %q", r.Method, r.Header.Get("Content-Type"))
		}
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		i := int(n.Add(1)) - 1
		answers[min(i, len(answers)-1)](w)
	}))
	t.Cleanup(srv.Close)
	return srv, &n, &bodies
}

func status(code int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func testWebhook(url string, slept *[]time.Duration) Webhook {
	return Webhook{URL: url, Client: http.DefaultClient, Sleep: func(_ context.Context, d time.Duration) error {
		*slept = append(*slept, d)
		return nil
	}}
}

func TestWebhookPost(t *testing.T) {
	p := ReleaseMessages(testSite, "1.2.0", nil)[0]

	t.Run("success", func(t *testing.T) {
		srv, n, bodies := hook(t, status(http.StatusNoContent, ""))
		var slept []time.Duration
		if err := testWebhook(srv.URL, &slept).Post(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		var got Payload
		if n.Load() != 1 || json.Unmarshal([]byte((*bodies)[0]), &got) != nil || !strings.Contains(got.Content, "gs 1.2.0") {
			t.Fatalf("%d requests, body %v", n.Load(), *bodies)
		}
	})

	t.Run("429 waits retry_after once", func(t *testing.T) {
		srv, n, _ := hook(t, status(http.StatusTooManyRequests, `{"message":"You are being rate limited.","retry_after":1.5,"global":false}`), status(http.StatusNoContent, ""))
		var slept []time.Duration
		if err := testWebhook(srv.URL, &slept).Post(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		if n.Load() != 2 || len(slept) != 1 || slept[0] != 1500*time.Millisecond {
			t.Fatalf("%d requests, slept %v", n.Load(), slept)
		}
	})

	t.Run("a long rate limit gives up", func(t *testing.T) {
		srv, n, _ := hook(t, status(http.StatusTooManyRequests, `{"retry_after":600}`))
		var slept []time.Duration
		err := testWebhook(srv.URL, &slept).Post(context.Background(), p)
		if err == nil || n.Load() != 1 || len(slept) != 0 {
			t.Fatalf("err %v, %d requests, slept %v", err, n.Load(), slept)
		}
	})

	t.Run("5xx retries once, then fails", func(t *testing.T) {
		srv, n, _ := hook(t, status(http.StatusBadGateway, "bad gateway"))
		var slept []time.Duration
		err := testWebhook(srv.URL, &slept).Post(context.Background(), p)
		if err == nil || !strings.Contains(err.Error(), "502") || n.Load() != 2 || len(slept) != 1 {
			t.Fatalf("err %v, %d requests, slept %v", err, n.Load(), slept)
		}
	})

	t.Run("4xx fails at once with Discord's answer", func(t *testing.T) {
		srv, n, _ := hook(t, status(http.StatusBadRequest, `{"embeds":["0"],"message":"Invalid Form Body"}`))
		var slept []time.Duration
		err := testWebhook(srv.URL, &slept).Post(context.Background(), p)
		if err == nil || !strings.Contains(err.Error(), "Invalid Form Body") || n.Load() != 1 {
			t.Fatalf("err %v, %d requests", err, n.Load())
		}
	})

	t.Run("errors never carry the webhook URL", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL + "/api/webhooks/1/secret-token"
		srv.Close() // nothing listens: the request fails to connect
		var slept []time.Duration
		err := testWebhook(url, &slept).Post(context.Background(), p)
		if err == nil || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("err %v", err)
		}
		err = testWebhook("https://discord.example/api/webhooks/1/secret-token\x7f", &slept).Post(context.Background(), p)
		if err == nil || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("bad URL: err %v", err)
		}
	})
}
