package requestid

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/alethi-dev/gitstack/internal/log"
)

var idShape = regexp.MustCompile(`^[a-z2-7]{10}$`)

func TestNewShapeAndUniqueness(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := New()
		if !idShape.MatchString(id) {
			t.Fatalf("New() = %q, want 10 lowercase base32 chars", id)
		}
		if seen[id] {
			t.Fatalf("New() repeated %q", id)
		}
		seen[id] = true
	}
}

func TestMiddlewareSetsHeaderContextAndLogAttr(t *testing.T) {
	var buf bytes.Buffer
	log.Init(log.WithWriter(&buf))
	t.Cleanup(func() { log.Init() })

	var inCtx string
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inCtx = From(r.Context())
		log.InfoContext(r.Context(), "handled")
	}))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set(Header, "client-chosen")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	got := rec.Header().Get(Header)
	if !idShape.MatchString(got) {
		t.Fatalf("X-Request-Id = %q, want a minted ID (inbound header must be ignored)", got)
	}
	if inCtx != got {
		t.Errorf("From(ctx) = %q, want header value %q", inCtx, got)
	}
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("log line not JSON: %v\n%s", err, buf.String())
	}
	if line[LogKey] != got {
		t.Errorf("log line %s = %v, want %q", LogKey, line[LogKey], got)
	}
}

func TestMiddlewareFreshIDPerRequest(t *testing.T) {
	h := Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	a, b := httptest.NewRecorder(), httptest.NewRecorder()
	h.ServeHTTP(a, httptest.NewRequest(http.MethodGet, "/", nil))
	h.ServeHTTP(b, httptest.NewRequest(http.MethodGet, "/", nil))
	if a.Header().Get(Header) == b.Header().Get(Header) {
		t.Errorf("two requests shared ID %q", a.Header().Get(Header))
	}
}

func TestFromOutsideRequest(t *testing.T) {
	if got := From(t.Context()); got != "" {
		t.Errorf("From(background) = %q, want empty", got)
	}
}
