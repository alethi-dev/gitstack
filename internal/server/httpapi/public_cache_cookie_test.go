package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// publicCacheRoutes are the routes that answer with a Cache-Control a
// shared cache may store (grep for `"public` in httpapi and ui/server).
// A new one belongs here.
var publicCacheRoutes = []string{
	"/robots.txt",
	"/sitemap.xml",
	"/changelog.xml",
	"/docs/reviews.md",
	"/blog/introducing-gitstack.md",
	"/blog/rss.xml",
	"/docs/search-index.json",
	"/docs/search-index.json?v=stale",
	"/static/shell.js",
	"/og/console.png",
}

// A signed-in visitor whose session is past its renewal point, or one
// whose cookie names no session, gets a Set-Cookie on an ordinary page.
// On a publicly cacheable response that cookie must not be sent: the CDN
// in front of production could store it with the response and hand it to
// the next visitor.
func TestPublicCacheRoutesNeverSetCookie(t *testing.T) {
	t.Parallel()
	uid := mustULID(t)
	h, sess := newTestServerWithUIRoutesAndSessions(t, []users.User{{
		ULID: uid, Handle: "joel", DisplayName: "Joel", CreatedAt: "2026-05-22T00:00:00Z",
	}})
	ctx := context.Background()
	const sid = "sess-public-cache"
	// Past halfway, so the first request that may renew it does. Put once:
	// a public route that spent the renewal would leave nothing for the
	// private request below.
	sess.Put(ctx, sid, sessions.Session{
		UserULID: uid, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour),
	})
	for _, cookie := range []string{sid, "no-such-session"} {
		for _, path := range publicCacheRoutes {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: cookie})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			cc := w.Result().Header.Get("Cache-Control")
			if !strings.Contains(cc, "public") {
				t.Errorf("GET %s = %d with Cache-Control %q; the list names it as publicly cacheable", path, w.Code, cc)
				continue
			}
			if sc := w.Result().Header.Values("Set-Cookie"); len(sc) != 0 {
				t.Errorf("GET %s (cookie %s) is publicly cacheable (%q) and set %q", path, cookie, cc, sc)
			}
		}
	}

	// No public route spent the renewal: its cookie could not go out.
	if got, _ := sess.Get(ctx, sid); time.Until(got.ExpiresAt) >= 2*time.Hour {
		t.Errorf("a public response renewed the session to %v without sending its cookie", got.ExpiresAt)
	}

	// The same session on a private page is renewed, and the cookie follows.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	cookies := w.Result().Cookies()
	if len(w.Result().Header.Values("Set-Cookie")) != 1 || len(cookies) != 1 {
		t.Fatalf("private response did not renew the session cookie: %q", w.Result().Header.Values("Set-Cookie"))
	}
	if minAge := int((sessions.TTL / 2).Seconds()); cookies[0].MaxAge <= minAge {
		t.Errorf("renewed cookie Max-Age = %d; want > %d", cookies[0].MaxAge, minAge)
	}
	if got, _ := sess.Get(ctx, sid); time.Until(got.ExpiresAt) <= sessions.TTL/2 {
		t.Errorf("private response left the session expiring at %v; want renewed past TTL/2", got.ExpiresAt)
	}
}
