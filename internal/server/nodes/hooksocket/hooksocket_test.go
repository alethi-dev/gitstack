package hooksocketnode

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
)

// While the ready gate is closed a push hook gets a 503 in the hooks' own
// response shape, which the hook client decodes, prints and exits 1 on
// (for a curl stub, the message as the body, which it prints);
// once it opens the request reaches the push hooks.
func TestGatePushHooks(t *testing.T) {
	ready := false
	reached := 0
	h := gatePushHooks(func() bool { return ready }, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/hooks/pre-receive", nil))
	if rec.Code != http.StatusServiceUnavailable || reached != 0 {
		t.Fatalf("closed gate: status %d, reached %d", rec.Code, reached)
	}
	var res socket.Response
	if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
		t.Fatalf("closed gate's answer is not the hook response: %v", err)
	}
	if res.ExitCode != 1 || res.Stderr != startingMsg {
		t.Fatalf("closed gate's answer = %+v", res)
	}

	// A curl stub prints the body as it is.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, hookcli.CurlPath("pre-receive"), nil))
	if rec.Code != http.StatusServiceUnavailable || reached != 0 || rec.Body.String() != startingMsg {
		t.Fatalf("closed gate, curl stub: status %d, reached %d, body %q", rec.Code, reached, rec.Body.String())
	}

	ready = true
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/hooks/post-receive", nil))
	if rec.Code != http.StatusOK || reached != 1 {
		t.Fatalf("open gate: status %d, reached %d", rec.Code, reached)
	}
}
