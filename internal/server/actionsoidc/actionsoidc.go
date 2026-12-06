// Package actionsoidc verifies the OIDC tokens GitHub Actions issues to a
// workflow run (docs/design/2026-12-05-policy-star-checks.md, GitHub
// builders). A GitHub builder's workflow reports labels and findings to
// the checks API with its run's own token, requested with the GitStack
// server's URL as audience, rather than a long-lived builder token: the
// token names the repository, ref, commit and run it was issued to, so
// the server can accept a post only for the one check request that run
// answers. A builder token stored as an Actions secret would reach every
// workflow that runs in the mirror, a review's or a fork's included.
//
// The keys come from GitHub's JWKS, cached and fetched again when a token
// names a key id the cache lacks, so GitHub's key rotation needs nothing.
package actionsoidc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
)

// Issuer is GitHub Actions' OIDC issuer, and JWKSURL where its keys are.
const (
	Issuer  = "https://token.actions.githubusercontent.com"
	JWKSURL = Issuer + "/.well-known/jwks"
)

// Claims are the parts of an Actions token the checks API binds a post
// to (GitHub's "Understanding the OIDC token").
type Claims struct {
	// Repository is "owner/name"; RepositoryID GitHub's id for it, which
	// survives a rename.
	Repository   string `json:"repository"`
	RepositoryID string `json:"repository_id"`
	// Ref is the ref the run is on, like refs/heads/gitstack/ci/<id>.
	Ref string `json:"ref"`
	// SHA is the commit the run is on.
	SHA string `json:"sha"`
	// RunID is the workflow run's id.
	RunID string `json:"run_id"`
	// WorkflowRef is the top-level workflow file the run started from:
	// "owner/name/.github/workflows/ci.yml@refs/heads/main".
	WorkflowRef string `json:"workflow_ref"`
	// EventName is what started the run, like workflow_dispatch.
	EventName string `json:"event_name"`
}

// Verifier checks Actions tokens for one audience.
type Verifier struct {
	v *gooidc.IDTokenVerifier
}

// New is a Verifier of GitHub's tokens for audience, fetching GitHub's
// keys with client.
func New(audience string, client *http.Client) (*Verifier, error) {
	return NewFor(Issuer, JWKSURL, audience, client, nil)
}

// NewFor is New for issuer, with its keys at jwksURL and now as the clock
// (nil for time.Now): a test's own issuer and keys.
func NewFor(issuer, jwksURL, audience string, client *http.Client, now func() time.Time) (*Verifier, error) {
	audience = strings.TrimRight(strings.TrimSpace(audience), "/")
	if audience == "" {
		return nil, errors.New("actionsoidc: the server has no public URL to use as the audience")
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	// The key set keeps this context for every fetch it makes, so it is
	// never a request's.
	keys := gooidc.NewRemoteKeySet(gooidc.ClientContext(context.Background(), client), jwksURL)
	return &Verifier{v: gooidc.NewVerifier(issuer, keys, &gooidc.Config{
		ClientID:             audience,
		SupportedSigningAlgs: []string{gooidc.RS256},
		Now:                  now,
	})}, nil
}

// Verify checks raw's signature against the issuer's keys, and its
// issuer, audience and expiry, and answers its claims.
func (v *Verifier) Verify(ctx context.Context, raw string) (Claims, error) {
	tok, err := v.v.Verify(ctx, raw)
	if err != nil {
		return Claims{}, err
	}
	var c Claims
	if err := tok.Claims(&c); err != nil {
		return Claims{}, fmt.Errorf("actionsoidc: read the claims: %w", err)
	}
	if c.Repository == "" || c.Ref == "" || c.SHA == "" || c.RunID == "" {
		return Claims{}, errors.New("actionsoidc: the token lacks repository, ref, sha or run_id")
	}
	return c, nil
}

// LooksLikeJWT reports whether a bearer credential has a JWT's shape:
// three base64url parts, the first a JSON header. GitStack's own tokens
// never do.
func LooksLikeJWT(s string) bool {
	return strings.HasPrefix(s, "eyJ") && strings.Count(s, ".") == 2 && len(s) <= 16<<10
}
