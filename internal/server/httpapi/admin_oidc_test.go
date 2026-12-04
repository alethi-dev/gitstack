package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc/oidctest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// The issuer rewrite moves the old issuer's identities to the configured
// one only with the confirmation phrase, all or nothing, and is audited; a
// dry run moves nothing, and a non-admin is refused.
func TestAdminOIDCRewriteIssuer(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	post := func(body, tok string) *http.Response {
		return doAuthReq(t, ts, http.MethodPost, "/api/v1/admin/oidc/rewrite-issuer", body, tok)
	}
	if res := post(`{"from":"https://old.example"}`, adminToken); res.StatusCode != http.StatusConflict || errCode(t, res) != "oidc_not_configured" {
		t.Fatalf("without OIDC = %d; want 409 oidc_not_configured", res.StatusCode)
	}

	iss, err := oidctest.New(oidctest.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer iss.Close()
	if err := srv.WithOIDC(context.Background(), oidc.Config{Issuer: iss.URL(), ClientID: iss.ClientID(), PublicURL: "https://gs.dev"}, false, oidc.Options{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const old = "https://old-sso.example/realms/acme"
	bob, _ := srv.users.ByHandle(ctx, "bob")
	if err := srv.users.AddIdentity(ctx, users.Identity{UserULID: bob.ULID, Method: users.MethodOIDC, Provider: old, Subject: "bob-sub"}); err != nil {
		t.Fatal(err)
	}
	moved := func() bool {
		_, ok, err := srv.users.ByIdentity(ctx, users.MethodOIDC, iss.URL(), "bob-sub")
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	if res := post(`{"from":"`+old+`"}`, bobToken); res.StatusCode != http.StatusForbidden {
		t.Errorf("non-admin = %d; want 403", res.StatusCode)
	}
	if res := post(`{"from":"`+old+`"}`, adminToken); res.StatusCode != http.StatusBadRequest || errCode(t, res) != "confirmation_required" {
		t.Errorf("unconfirmed = %d; want 400 confirmation_required", res.StatusCode)
	}
	if res := post(`{"from":"`+old+`","confirm":"yes"}`, adminToken); res.StatusCode != http.StatusBadRequest {
		t.Errorf("the wrong phrase = %d; want 400", res.StatusCode)
	}
	if res := post(`{"from":"`+iss.URL()+`/","confirm":"`+OIDCRewriteConfirm+`"}`, adminToken); res.StatusCode != http.StatusConflict || errCode(t, res) != "same_issuer" {
		t.Errorf("onto itself = %d; want 409 same_issuer", res.StatusCode)
	}
	dry := readJSON(t, post(`{"from":"`+old+`","dry_run":true}`, adminToken))
	if dry["identities"] != float64(1) || dry["to"] != iss.URL() || moved() {
		t.Fatalf("dry run = %v (moved %v)", dry, moved())
	}

	got := readJSON(t, post(`{"from":"`+old+`/","confirm":"`+OIDCRewriteConfirm+`"}`, adminToken))
	if got["identities"] != float64(1) || got["users"] != float64(1) || !moved() {
		t.Fatalf("rewrite = %v (moved %v)", got, moved())
	}
	audit := readJSON(t, doAuthGET(t, ts, "/api/v1/admin/audit", adminToken))
	rows, _ := audit["audit"].([]any)
	found := false
	for _, r := range rows {
		if m, _ := r.(map[string]any); m["action"] == "auth.oidc_issuer_rewrite" {
			found = true
		}
	}
	if !found {
		t.Errorf("audit = %v; want an auth.oidc_issuer_rewrite row", audit)
	}

	// A subject the new issuer has already refuses the whole move.
	if err := srv.users.AddIdentity(ctx, users.Identity{UserULID: bob.ULID, Method: users.MethodOIDC, Provider: old, Subject: "bob-sub"}); err != nil {
		t.Fatal(err)
	}
	if res := post(`{"from":"`+old+`","confirm":"`+OIDCRewriteConfirm+`"}`, adminToken); res.StatusCode != http.StatusConflict || errCode(t, res) != "identity_taken" {
		t.Errorf("colliding rewrite = %d; want 409 identity_taken", res.StatusCode)
	}
}
