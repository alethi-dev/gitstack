package httpapi

import (
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// TestDisabledUserTokenRejected verifies the auth middleware rejects a disabled
// user's bearer token rather than resolving them — this is what makes "disable"
// also revoke active credentials.
func TestDisabledUserTokenRejected(t *testing.T) {
	t.Parallel()
	bob := bobUser()
	bob.Disabled = true
	ts, _ := newServerWithUsers(t, []users.User{bob})

	res := doAuthGET(t, ts, "/api/v1/me", bobToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled user GET /me = %d; want 401", res.StatusCode)
	}
}

// TestEnabledUserTokenAccepted is the control: the same fixture without the
// disabled flag resolves normally.
func TestEnabledUserTokenAccepted(t *testing.T) {
	t.Parallel()
	bob := bobUser()
	ts, _ := newServerWithUsers(t, []users.User{bob})

	res := doAuthGET(t, ts, "/api/v1/me", bobToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("enabled user GET /me = %d; want 200", res.StatusCode)
	}
}
