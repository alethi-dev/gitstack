package methods

import (
	"context"
	"fmt"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// OIDC is OIDC sign-in's method name.
const OIDC = users.MethodOIDC

// CodeOIDCReauthStale is the re-authentication page's refusal when the
// provider's ID token did not show a fresh sign-in (no auth_time, or an
// old one): it may have signed the person in silently.
const CodeOIDCReauthStale = "oidc_reauth_stale"

// CodeOIDCUnavailable is the refusal when the provider cannot be reached,
// or too many sign-ins are in progress to begin one.
const CodeOIDCUnavailable = "oidc_unavailable"

// OIDCMethod is sign-in with the server's one OpenID Connect provider. An
// identity works only at the issuer the server is configured with: one
// for an issuer the server has since left reads as for that issuer and
// does not count. A re-authentication is a round trip through the
// provider with prompt=login and max_age=0, whose callback
// (/auth/oidc/callback) finishes it and requires a recent auth_time.
type OIDCMethod struct {
	Users users.Store
	// Issuer is the configured issuer, normalized (identities.provider).
	Issuer string
	// ProviderName labels the method: the provider's configured name.
	ProviderName string
	// Reauth sends the browser to the provider to re-authenticate in.User
	// and returns the authorization URL; a Refused error is a refusal the
	// page shows. Nil when OIDC is not configured.
	Reauth func(w http.ResponseWriter, r *http.Request, in Reauth) (string, error)
}

// Name is OIDC.
func (OIDCMethod) Name() string { return OIDC }

// Label is the provider's name.
func (o OIDCMethod) Label() string { return o.ProviderName }

// Usable reports whether a provider is configured. A provider that cannot
// be reached right now is still the server's: its identities keep
// counting, and a sign-in says it is unavailable.
func (o OIDCMethod) Usable() bool { return o.Reauth != nil && o.Users != nil && o.Issuer != "" }

// Has reports whether u has an identity at the configured issuer.
func (o OIDCMethod) Has(ctx context.Context, u *users.User) (bool, error) {
	ids, err := o.Users.Identities(ctx, u.ULID)
	if err != nil {
		return false, fmt.Errorf("oidc method: identities: %w", err)
	}
	for _, id := range ids {
		if o.Works(id) {
			return true, nil
		}
	}
	return false, nil
}

// Works reports whether id is an identity at the configured issuer.
func (o OIDCMethod) Works(id users.Identity) bool {
	return id.Method == OIDC && o.Issuer != "" && id.Provider == o.Issuer
}

// BeginReauth sends the browser to the provider.
func (o OIDCMethod) BeginReauth(w http.ResponseWriter, r *http.Request, in Reauth) (Step, error) {
	u, err := o.Reauth(w, r, in)
	if err != nil {
		return Step{}, err
	}
	return Step{Redirect: u}, nil
}
