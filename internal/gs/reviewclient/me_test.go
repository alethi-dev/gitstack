package reviewclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/config"
)

// A scoped token may not read /me; Me asks /tokens/self for its user.
func TestMe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/me":
			_, _ = w.Write([]byte(`{"ulid":"01JDEV","handle":"alice"}`))
		case "/api/v1/tokens/self":
			_, _ = w.Write([]byte(`{"token":{"id":"01JTOK"},"user":{"ulid":"01JTOKUSER","handle":"bot-owner"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	for token, want := range map[string]Me{
		"devtok":  {ULID: "01JDEV", Handle: "alice"},
		"gst_abc": {ULID: "01JTOKUSER", Handle: "bot-owner"},
	} {
		got, err := New(&config.Config{Server: srv.URL, Token: token}).Me(context.Background())
		if err != nil || got != want {
			t.Errorf("Me with %s = %+v, %v; want %+v", token, got, err, want)
		}
	}
}

func TestAPIErrorScopedToken(t *testing.T) {
	err := &APIError{Status: 403, Code: "token_scope", Message: "this token may read alice/dotfiles and push only sync-upstream there; it may not change feature"}
	d := clierr.Describe(err)
	if d.Code != "token_scope" || d.Message != err.Message ||
		d.Hint != "push sync-upstream, or make a token that allows feature: gs token create --repo alice/dotfiles --push feature --name <name>" {
		t.Errorf("Describe = %+v", d)
	}
}

// A revoked scoped token gets a plain 401; gs says what to do about it.
func TestAPIErrorRevokedScopedToken(t *testing.T) {
	t.Setenv("GS_TOKEN", "gst_abc")
	d := clierr.Describe(&APIError{Status: 401, Code: "unauthorized", Body: `{"error":{"code":"unauthorized"}}`})
	if d.Code != clierr.CodeTokenRejected || d.Message != "the server rejected this token: it was revoked, or belongs to another server" ||
		d.Hint != "make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN" {
		t.Errorf("Describe = %+v", d)
	}
}
