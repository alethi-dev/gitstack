package actionsoidc_test

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/actionsoidc"
	"github.com/alethi-dev/gitstack/internal/server/actionsoidc/actionsoidctest"
)

const aud = "https://gitstack.test"

var run = actionsoidc.Claims{Repository: "acme/demo", RepositoryID: "77", Ref: "refs/heads/gitstack/ci/01JREQ",
	SHA: "1111111111111111111111111111111111111111", RunID: "42", WorkflowRef: "acme/demo/.github/workflows/ci.yml@refs/heads/gitstack/ci/01JREQ",
	EventName: "workflow_dispatch"}

func TestVerify(t *testing.T) {
	t.Parallel()
	iss := actionsoidctest.New(t)
	v := iss.Verifier(aud + "/")
	ctx := context.Background()

	got, err := v.Verify(ctx, iss.Sign(actionsoidctest.Claims(run, aud, time.Now().Add(5*time.Minute))))
	if err != nil {
		t.Fatal(err)
	}
	if got != run {
		t.Fatalf("claims = %+v, want %+v", got, run)
	}

	for name, claims := range map[string]map[string]any{
		"expired":   actionsoidctest.Claims(run, aud, time.Now().Add(-time.Minute)),
		"wrong aud": actionsoidctest.Claims(run, "https://elsewhere.test", time.Now().Add(time.Minute)),
		"wrong iss": func() map[string]any {
			c := actionsoidctest.Claims(run, aud, time.Now().Add(time.Minute))
			c["iss"] = "https://evil.test"
			return c
		}(),
		"no run_id": func() map[string]any {
			c := actionsoidctest.Claims(run, aud, time.Now().Add(time.Minute))
			delete(c, "run_id")
			return c
		}(),
		"no ref": func() map[string]any {
			c := actionsoidctest.Claims(run, aud, time.Now().Add(time.Minute))
			c["ref"] = ""
			return c
		}(),
		"multi aud": func() map[string]any {
			c := actionsoidctest.Claims(run, aud, time.Now().Add(time.Minute))
			c["aud"] = []string{"x"}
			return c
		}(),
	} {
		if _, err := v.Verify(ctx, iss.Sign(claims)); err == nil {
			t.Errorf("%s: verified", name)
		}
	}

	// A token signed by a key the issuer does not serve never verifies.
	other := actionsoidctest.New(t)
	if _, err := v.Verify(ctx, other.Sign(actionsoidctest.Claims(run, aud, time.Now().Add(time.Minute)))); err == nil {
		t.Error("a token signed with another issuer's key verified")
	}
}

// The keys are cached, and a token naming a key id the cache lacks
// fetches them again: GitHub's key rotation needs nothing.
func TestKeyRotation(t *testing.T) {
	t.Parallel()
	iss := actionsoidctest.New(t)
	v := iss.Verifier(aud)
	ctx := context.Background()
	claims := actionsoidctest.Claims(run, aud, time.Now().Add(5*time.Minute))
	for range 3 {
		if _, err := v.Verify(ctx, iss.Sign(claims)); err != nil {
			t.Fatal(err)
		}
	}
	if n := iss.Fetches(); n != 1 {
		t.Fatalf("JWKS fetched %d times for one key, want once", n)
	}
	iss.Rotate()
	if _, err := v.Verify(ctx, iss.Sign(claims)); err != nil {
		t.Fatalf("after a rotation: %v", err)
	}
	if n := iss.Fetches(); n != 2 {
		t.Fatalf("JWKS fetched %d times after a rotation, want twice", n)
	}
}

func TestLooksLikeJWT(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]bool{
		"eyJhbGciOiJSUzI1NiJ9.eyJ4IjoxfQ.c2ln": true,
		"gsi_abcdef":                           false,
		"eyJ.only-two":                         false,
		"plain.token.here":                     false,
	} {
		if got := actionsoidc.LooksLikeJWT(s); got != want {
			t.Errorf("LooksLikeJWT(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestNewNeedsAnAudience(t *testing.T) {
	t.Parallel()
	if _, err := actionsoidc.New(" ", nil); err == nil {
		t.Fatal("a verifier with no audience")
	}
}
