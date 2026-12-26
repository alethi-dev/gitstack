package review

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// A scoped token's refusal reads as what the token may do, with a next:
// step, and never as a session to sign in to again.
func TestAPIErrorScopedToken(t *testing.T) {
	cases := []struct {
		status          int
		body, msg, hint string
	}{
		{
			403,
			`{"error":{"code":"token_scope","message":"this token may read alice/dotfiles and push only sync-upstream there; it cannot be used for POST /api/v1/repos/alice/dotfiles/reviews/R3/land"}}`,
			"this token may read alice/dotfiles and push only sync-upstream there; it cannot be used for POST /api/v1/repos/alice/dotfiles/reviews/R3/land",
			"run it with your own login instead (unset GS_TOKEN)",
		},
		{
			401,
			`{"error":{"code":"token_expired","message":"this token expired on 2027-03-24; make a new one"}}`,
			"this token expired on 2027-03-24",
			"make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN",
		},
	}
	for _, tc := range cases {
		d := clierr.Describe(apiError(tc.status, []byte(tc.body)))
		if d.Message != tc.msg || d.Hint != tc.hint {
			t.Errorf("apiError(%d) = %+v\nwant message %q, hint %q", tc.status, d, tc.msg, tc.hint)
		}
	}
}

func TestAPIErrorRevokedScopedToken(t *testing.T) {
	t.Setenv("GS_TOKEN", "gst_abc")
	d := clierr.Describe(apiError(401, []byte(`{"error":{"code":"unauthorized"}}`)))
	if d.Message != "the server rejected this token: it was revoked, or belongs to another server" || !strings.Contains(d.Hint, "gs token create") {
		t.Errorf("apiError(401) = %+v", d)
	}
}
