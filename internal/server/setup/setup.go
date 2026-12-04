package setup

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

// CookieName holds the setup token in the browser that entered it, so
// every setup request proves it again: the page at Path and the admin
// ceremony, which is under /auth/passkey with the other passkey
// ceremonies (their cookie is scoped to /auth). It is scoped to the site
// for both, and dropped once the server is claimed.
const (
	CookieName = "gs_setup"
	Path       = "/setup"
)

// Setup is whether the server is still unclaimed, and who may claim it.
// The hosted service has none (New's caller passes nil for it): it never
// shows the wizard.
type Setup struct {
	Token *Token
	// count is the number of user accounts.
	count   func(context.Context) (int64, error)
	claimed atomic.Bool
}

// New is the setup of a server whose user count is count, claimed with
// token.
func New(token *Token, count func(context.Context) (int64, error)) *Setup {
	return &Setup{Token: token, count: count}
}

// Open reports whether the server has no users yet, so the wizard is
// shown. Once a user exists it stays closed for the process's life
// without asking the database again. An error reading the count reads as
// closed: the wizard never shows on a server it cannot tell is empty.
func (s *Setup) Open(ctx context.Context) bool {
	if s == nil || s.claimed.Load() {
		return false
	}
	n, err := s.count(ctx)
	if err != nil {
		return false
	}
	if n > 0 {
		s.claimed.Store(true)
		return false
	}
	return true
}

// Claimed records that the first user now exists.
func (s *Setup) Claimed() {
	if s != nil {
		s.claimed.Store(true)
	}
}

// Authorized reports whether r carries the setup token (CookieName).
func (s *Setup) Authorized(r *http.Request) bool {
	if s == nil {
		return false
	}
	c, err := r.Cookie(CookieName)
	return err == nil && s.Token.Matches(c.Value)
}

// SetCookie keeps token in the browser for the setup pages. It is Secure
// as the session cookies are (clientip.Secure): X-Forwarded-Proto counts
// only from a proxy GITSTACK_TRUSTED_PROXIES trusts, or on a request that
// carries the Cloudflare origin secret.
func SetCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: token, Path: "/",
		HttpOnly: true, Secure: clientip.Secure(r),
		SameSite: http.SameSiteStrictMode, MaxAge: 3600,
	})
}

// ClearCookie drops the setup token once the server is claimed.
func ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}
