package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// POST /api/v1/tokens makes a token the caller can then use, shown once,
// audited; it checks the repo, the caller's access and the request.
func TestTokenCreate(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	status, _, body := f.call(t, bobToken, "POST", "/api/v1/tokens",
		`{"repo":"alice/demo","scopes":["push"],"branches":["sync-*"],"name":"upstream sync","expires_in":"30d"}`)
	if status != 201 {
		t.Fatalf("create = %d %v", status, body)
	}
	plain, _ := body["token"].(string)
	if !strings.HasPrefix(plain, "gst_") || body["repo"] != "alice/demo" || body["name"] != "upstream sync" || body["agent"] != true {
		t.Errorf("create answer = %v", body)
	}
	if got, _ := body["scopes"].([]any); len(got) != 2 || got[0] != "read" || got[1] != "push" {
		t.Errorf("scopes = %v, want [read push]", body["scopes"])
	}
	exp, err := time.Parse(time.RFC3339, body["expires_at"].(string))
	if err != nil || time.Until(exp) < 29*24*time.Hour || time.Until(exp) > 31*24*time.Hour {
		t.Errorf("expires_at = %v (%v), want 30 days out", body["expires_at"], err)
	}
	if f.auditRows(t, "token.create", body["id"].(string)) != 1 {
		t.Error("the new token is not audited")
	}
	if status, _, self := f.call(t, plain, "GET", "/api/v1/tokens/self", ""); status != 200 {
		t.Errorf("the new token's self = %d %v", status, self)
	} else if tok, _ := self["token"].(map[string]any); tok["id"] != body["id"] || tok["token"] != nil || tok["repo"] != "alice/demo" {
		t.Errorf("self = %v", self)
	} else if _, ok := tok["last_used_ip"]; ok {
		t.Errorf("self shows where the token was last used from: %v", tok)
	} else if u, _ := self["user"].(map[string]any); u["handle"] != f.bob.Handle {
		t.Errorf("self user = %v", self["user"])
	}

	// Ninety days unless asked.
	status, _, body = f.call(t, bobToken, "POST", "/api/v1/tokens", `{"repo":"alice/demo","name":"read"}`)
	if status != 201 {
		t.Fatalf("default create = %d %v", status, body)
	}
	if exp, _ := time.Parse(time.RFC3339, body["expires_at"].(string)); time.Until(exp) < 89*24*time.Hour || time.Until(exp) > 91*24*time.Hour {
		t.Errorf("default expires_at = %v, want 90 days out", body["expires_at"])
	}

	mustCreateRepo(t, f.srv, "alice", "private")
	mustCreateRepo(t, f.srv, "alice", "public")
	if err := f.srv.repos.SetVisibility(context.Background(), "alice", "public", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"bad JSON", `{`, 400, "bad_request"},
		{"no repo", `{"name":"x"}`, 400, "invalid_repo"},
		{"unknown repo", `{"repo":"alice/nope","name":"x"}`, 404, "not_found"},
		{"a private repo it cannot read", `{"repo":"alice/private","name":"x"}`, 404, "not_found"},
		{"a repo it cannot write", `{"repo":"alice/public","name":"x"}`, 403, "forbidden"},
		{"unknown scope", `{"repo":"alice/demo","name":"x","scopes":["admin"]}`, 400, "invalid_scope"},
		{"push with no branch", `{"repo":"alice/demo","name":"x","scopes":["push"]}`, 400, "invalid_scope"},
		{"branches with no push", `{"repo":"alice/demo","name":"x","branches":["a"]}`, 400, "invalid_scope"},
		{"bad pattern", `{"repo":"alice/demo","name":"x","scopes":["push"],"branches":["[a"]}`, 400, "invalid_scope"},
		{"no name", `{"repo":"alice/demo"}`, 400, "invalid_name"},
		{"long name", `{"repo":"alice/demo","name":"` + strings.Repeat("n", 101) + `"}`, 400, "invalid_name"},
		{"name with a newline", `{"repo":"alice/demo","name":"ci\nbot"}`, 400, "invalid_name"},
		{"name with an escape", `{"repo":"alice/demo","name":"ci\u001b[31m"}`, 400, "invalid_name"},
		{"past a year", `{"repo":"alice/demo","name":"x","expires_in":"366d"}`, 400, "invalid_expiry"},
		{"under an hour", `{"repo":"alice/demo","name":"x","expires_in":"30m"}`, 400, "invalid_expiry"},
		{"garbled expiry", `{"repo":"alice/demo","name":"x","expires_in":"soon"}`, 400, "invalid_expiry"},
	} {
		if status, code, body := f.call(t, bobToken, "POST", "/api/v1/tokens", tc.body); status != tc.status || code != tc.code {
			t.Errorf("%s: %d %s (%v), want %d %s", tc.name, status, code, body, tc.status, tc.code)
		}
	}
	if status, code, _ := f.call(t, "", "POST", "/api/v1/tokens", `{"repo":"alice/demo","name":"x"}`); status != 401 {
		t.Errorf("anonymous create = %d %s, want 401", status, code)
	}
}

// GET /api/v1/tokens lists the caller's tokens only, never a hash or a
// plaintext; DELETE revokes at once, for the token's user or an admin of
// its repo, and is not found for anyone else. A scoped token does none of
// the three.
func TestTokensListAndRevoke(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	bobPlain, bobTok := f.mint(t, f.bob, "alice", "demo", "sync-*")
	_, eveTok := f.mint(t, f.eve, "alice", "demo")

	status, _, body := f.call(t, bobToken, "GET", "/api/v1/tokens", "")
	list, _ := body["tokens"].([]any)
	if status != 200 || len(list) != 1 {
		t.Fatalf("list = %d %v, want bob's one token", status, body)
	}
	row := list[0].(map[string]any)
	if row["id"] != bobTok.ID || row["repo"] != "alice/demo" || row["expired"] != false || row["last_used_at"] != "" || row["last_used_ip"] != "" {
		t.Errorf("row = %v", row)
	}
	for _, k := range []string{"token", "hash"} {
		if _, ok := row[k]; ok {
			t.Errorf("the list shows %s", k)
		}
	}

	for _, tc := range []struct {
		method, path, body string
	}{
		{"POST", "/api/v1/tokens", `{"repo":"alice/demo","name":"x"}`},
		{"GET", "/api/v1/tokens", ""},
		{"DELETE", "/api/v1/tokens/" + bobTok.ID, ""},
	} {
		if status, code, _ := f.call(t, bobPlain, tc.method, tc.path, tc.body); status != 403 || code != "token_scope" {
			t.Errorf("scoped token %s %s = %d %s, want 403 token_scope", tc.method, tc.path, status, code)
		}
	}
	if status, code, _ := f.call(t, bobToken, "GET", "/api/v1/tokens/self", ""); status != 404 || code != "not_scoped" {
		t.Errorf("self with a device token = %d %s, want 404 not_scoped", status, code)
	}

	// Eve writes the repo but is no admin of it: bob's token is not hers.
	if status, code, _ := f.call(t, eveToken, "DELETE", "/api/v1/tokens/"+bobTok.ID, ""); status != 404 || code != "not_found" {
		t.Errorf("eve revoking bob's token = %d %s, want 404", status, code)
	}
	if status, _, body := f.call(t, bobToken, "DELETE", "/api/v1/tokens/"+bobTok.ID, ""); status != 204 {
		t.Fatalf("bob revoking his token = %d %v", status, body)
	}
	if status, _, _ := f.call(t, bobPlain, "GET", "/api/v1/repos/alice/demo", ""); status != 401 {
		t.Errorf("revoked token = %d, want 401", status)
	}
	if status, _, _ := f.call(t, bobToken, "DELETE", "/api/v1/tokens/"+bobTok.ID, ""); status != 404 {
		t.Errorf("second revoke = %d, want 404", status)
	}
	if f.auditRows(t, "token.revoke", bobTok.ID) != 1 {
		t.Error("the revoke is not audited")
	}
	// Alice owns the repo, so she may revoke eve's token on it.
	if status, _, body := f.call(t, aliceToken, "DELETE", "/api/v1/tokens/"+eveTok.ID, ""); status != 204 {
		t.Errorf("repo owner revoking eve's token = %d %v", status, body)
	}
	// A site admin may revoke any token.
	_, carolTok := f.mint(t, f.eve, "alice", "demo")
	root := adminUser()
	if err := f.srv.RevokeScopedToken(context.Background(), &root, carolTok.ID); err != nil {
		t.Errorf("site admin revoke: %v", err)
	}
}

// Signing a user out everywhere, disabling them, or recovering their
// account revokes their scoped tokens with their devices, and the audit
// row counts them.
func TestSignOutRevokesScopedTokens(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	ctx := context.Background()
	const path = "/api/v1/repos/alice/demo"
	alive := func(tok string) bool {
		t.Helper()
		status, _, _ := f.call(t, tok, "GET", path, "")
		return status == 200
	}

	bobTok, _ := f.mint(t, f.bob, "alice", "demo")
	eveTok, _ := f.mint(t, f.eve, "alice", "demo")
	if err := f.srv.AdminSignOutUser(ctx, f.alice.ULID, f.bob.Handle, ""); err != nil {
		t.Fatal(err)
	}
	if alive(bobTok) {
		t.Error("bob's scoped token works after he was signed out everywhere")
	}
	if !alive(eveTok) {
		t.Error("eve's scoped token went with bob's sign-out")
	}
	var args string
	if err := f.db.QueryRow(`SELECT args FROM admin_audit WHERE action = 'user.logout' AND target_id = $1`, f.bob.Handle).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(args, `"scoped_tokens_revoked":1`) {
		t.Errorf("user.logout args = %s; want the scoped tokens counted", args)
	}

	disabled := true
	if _, err := f.srv.AdminSetUserAccess(ctx, f.alice.ULID, f.eve.Handle, users.AccessChange{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.tokens.ByUser(ctx, f.eve.ULID); len(n) != 0 {
		t.Errorf("a disabled user keeps %d scoped tokens", len(n))
	}

	f.mint(t, f.alice, "alice", "demo")
	f.mint(t, f.alice, "alice", "demo")
	if devs, scoped, err := f.srv.revokeDevices(ctx, f.alice.ULID); err != nil || scoped != 2 {
		t.Errorf("recovery revoked %d devices and %d scoped tokens (err %v); want 2 scoped tokens", devs, scoped, err)
	}

	// A delete that fails is reported, for the audit row to record.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := f.srv.revokeDevices(cancelled, f.alice.ULID); err == nil {
		t.Error("revokeDevices with a cancelled context = nil error; want the scoped tokens' delete to fail")
	}
}
