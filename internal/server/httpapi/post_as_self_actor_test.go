package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func reqWithUser(u *users.User) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	return r.WithContext(context.WithValue(r.Context(), ctxKeyUser, u))
}

func TestWriteBackActorBlocksWhenPostAsSelfButNoToken(t *testing.T) {
	t.Parallel()
	s := &Server{}
	w := httptest.NewRecorder()
	_, ok := s.writeBackActor(w, reqWithUser(&users.User{Handle: "j", ULID: "u1", PostAsSelf: true}), "ns")
	if ok {
		t.Fatalf("writeBackActor ok = true; want false (blocked)")
	}
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d; want 403", w.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body.Error.Code != "github_user_auth_required" {
		t.Fatalf("error code = %q; want github_user_auth_required", body.Error.Code)
	}
}

// A stored token sealed under another GITSTACK_SECRET_KEY asks the user to
// reconnect, as a missing one does, rather than failing as an internal error.
func TestWriteBackActorAsksToReconnectWhenTokenDoesNotDecrypt(t *testing.T) {
	t.Parallel()
	sealed, err := githubapp.SealSecret("old key", "gho_token")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{token: "new key"}
	w := httptest.NewRecorder()
	u := &users.User{Handle: "j", ULID: "u1", PostAsSelf: true, GitHubAppAccessToken: sealed}
	if _, ok := s.writeBackActor(w, reqWithUser(u), "ns"); ok {
		t.Fatalf("writeBackActor ok = true; want false (blocked)")
	}
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d; want 403", w.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body.Error.Code != "github_user_auth_required" {
		t.Fatalf("error code = %q; want github_user_auth_required", body.Error.Code)
	}
}

func TestWriteBackActorBotPathWhenToggleOff(t *testing.T) {
	t.Parallel()
	s := &Server{}
	w := httptest.NewRecorder()
	act, ok := s.writeBackActor(w, reqWithUser(&users.User{Handle: "j", ULID: "u1"}), "ns")
	if !ok {
		t.Fatalf("ok = false; want true (bot path)")
	}
	if act.ActingToken != "" {
		t.Fatalf("ActingToken = %q; want empty (bot path)", act.ActingToken)
	}
	if act.Handle != "j" || act.ULID != "u1" {
		t.Fatalf("actor = %+v; want handle j ulid u1", act)
	}
}

func TestMePostAsSelfBlocksEnableWithoutToken(t *testing.T) {
	t.Parallel()
	s := &Server{}
	r := httptest.NewRequest(http.MethodPut, "/api/v1/me/post-as-self", strings.NewReader(`{"enabled":true}`))
	r = r.WithContext(context.WithValue(r.Context(), ctxKeyUser, &users.User{Handle: "j", ULID: "u1"}))
	w := httptest.NewRecorder()
	s.handleMePostAsSelf(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d; want 403 (enable needs a connected identity)", w.Code)
	}
}

// With no GitHub App on the server there is nothing to connect: posting as
// yourself answers github_app_disabled in plain words, with no auth_url
// (the Connect GitHub start would only 503).
func TestWriteBackActorSaysPlainlyWhenGitHubAppDisabled(t *testing.T) {
	t.Parallel()
	access, err := githubapp.SealSecret("k", "gho_old")
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := githubapp.SealSecret("k", "ghr_refresh")
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := githubapp.NewProvider(config.GitHubAppConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{token: "k", ghAppProvider: disabled}
	u := &users.User{Handle: "j", ULID: "u1", PostAsSelf: true, GitHubID: 7, GitHubLogin: "j-gh",
		GitHubAppAccessToken: access, GitHubAppAccessTokenExpiresAt: "2020-01-01T00:00:00Z", GitHubAppRefreshToken: refresh}
	w := httptest.NewRecorder()
	if _, ok := s.writeBackActor(w, reqWithUser(u), "ns"); ok {
		t.Fatalf("writeBackActor ok = true; want false")
	}
	var body struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusServiceUnavailable || body.Error.Code != "github_app_disabled" ||
		body.Error.Message != "GitHub isn't set up on this server." || body.Error.Details["auth_url"] != nil {
		t.Fatalf("answer = %d %+v; want 503 github_app_disabled with no auth_url", w.Code, body.Error)
	}
}
