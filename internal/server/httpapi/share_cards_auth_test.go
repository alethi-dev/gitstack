package httpapi

import (
	"net/http"
	"testing"
)

// TestShareCardsSkipAuth: share cards (/og/...) are public, CDN-cached
// files, so the auth middleware reads no credentials on them: a bad
// token does not turn a card into a 401, and a dead session cookie is not
// cleared on a response a CDN will cache.
func TestShareCardsSkipAuth(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t)
	for name, set := range map[string]func(*http.Request){
		"bad bearer":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") },
		"dead session": func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "gs_session", Value: "dead"}) },
	} {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequest("GET", ts.URL+"/og/docs/reviews.png", nil)
			if err != nil {
				t.Fatal(err)
			}
			set(req)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Errorf("status %d; want 200", res.StatusCode)
			}
			if c := res.Header.Get("Set-Cookie"); c != "" {
				t.Errorf("Set-Cookie = %q on a share card", c)
			}
		})
	}
}
