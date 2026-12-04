package httpapi

import (
	"net/http"
	"testing"
)

// The deny() path must tailor the unauthenticated response per audience:
// static assets are public, the JSON API gets a bare 401 (no browser
// popup), and only git smart-HTTP gets a Basic challenge (that last case is
// TestPrivateRepoOracleAnonymousGit in repo_existence_oracle_test.go).

func TestDeny_StaticAssetsArePublic(t *testing.T) {
	t.Parallel()
	ts, _ := newServerWithUsers(t, nil)
	res, err := http.Get(ts.URL + "/static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		t.Errorf("static asset returned 401; should be public")
	}
	if c := res.Header.Get("WWW-Authenticate"); c != "" {
		t.Errorf("static asset sent challenge %q; want none", c)
	}
}

func TestDeny_APIHasNoBasicChallenge(t *testing.T) {
	t.Parallel()
	ts, _ := newServerWithUsers(t, nil)
	res, err := http.Get(ts.URL + "/api/v1/me")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", res.StatusCode)
	}
	if c := res.Header.Get("WWW-Authenticate"); c != "" {
		t.Errorf("API sent Basic challenge %q; browsers would pop a dialog", c)
	}
}
