// Package actionsoidctest is a stand-in for GitHub Actions' OIDC issuer in
// tests: a JWKS server with keys it can rotate, and tokens signed with
// them.
package actionsoidctest

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/alethi-dev/gitstack/internal/server/actionsoidc"
)

// Issuer is GitHub's issuer, as the tokens name it; its keys are served
// by the test's own JWKS server.
const Issuer = actionsoidc.Issuer

// Server signs tokens and serves the public keys to verify them.
type Server struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	key     *rsa.PrivateKey
	kid     string
	served  []jose.JSONWebKey
	fetches int
}

// New starts a JWKS server with one key.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{t: t}
	s.Rotate()
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.fetches++
		set := jose.JSONWebKeySet{Keys: append([]jose.JSONWebKey(nil), s.served...)}
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(set)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// Rotate signs with a new key from now on and serves it alongside the
// old ones.
func (s *Server) Rotate() {
	s.t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key, s.kid = key, "k"+strconv.Itoa(len(s.served)+1)
	s.served = append(s.served, jose.JSONWebKey{Key: &key.PublicKey, KeyID: s.kid, Algorithm: string(jose.RS256), Use: "sig"})
}

// Fetches counts the JWKS fetches so far.
func (s *Server) Fetches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetches
}

// Verifier is a verifier for audience that fetches this server's keys.
func (s *Server) Verifier(audience string) *actionsoidc.Verifier {
	s.t.Helper()
	v, err := actionsoidc.NewFor(Issuer, s.srv.URL, audience, s.srv.Client(), nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return v
}

// Claims are a token's claims: c's, plus iss, aud and exp.
func Claims(c actionsoidc.Claims, audience string, exp time.Time) map[string]any {
	return map[string]any{
		"iss": Issuer, "aud": audience, "exp": exp.Unix(), "iat": time.Now().Add(-time.Minute).Unix(),
		"repository": c.Repository, "repository_id": c.RepositoryID, "ref": c.Ref, "sha": c.SHA, "run_id": c.RunID,
		"workflow_ref": c.WorkflowRef, "event_name": c.EventName,
	}
}

// Sign is claims signed with the current key, as a compact JWT.
func (s *Server) Sign(claims map[string]any) string {
	s.t.Helper()
	s.mu.Lock()
	key, kid := s.key, s.kid
	s.mu.Unlock()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: kid}},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		s.t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		s.t.Fatal(err)
	}
	obj, err := signer.Sign(payload)
	if err != nil {
		s.t.Fatal(err)
	}
	raw, err := obj.CompactSerialize()
	if err != nil {
		s.t.Fatal(err)
	}
	return raw
}
