package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/ui/ogcard"
)

// A card whose render fails answers 500 with no-store and no ETag, replacing
// the card's public caching headers and the middleware's private default,
// so neither the CDN nor a browser keeps the error under the card's URL.
func TestServeCardRenderFailureIsNotCached(t *testing.T) {
	t.Parallel()
	var s Server
	w := httptest.NewRecorder()
	w.Header().Set("Cache-Control", "private, no-cache")
	r := httptest.NewRequest(http.MethodGet, "/og/repo/a/b.png", nil)
	r.Header.Set("Accept", "image/png")
	s.serveCard(w, r, "v1", func() (ogcard.Card, error) {
		return ogcard.Card{}, errors.New("boom")
	})
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d; want 500", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q; want no-store", got)
	}
	if got := w.Header().Get("ETag"); got != "" {
		t.Errorf("ETag = %q; want none", got)
	}
}
