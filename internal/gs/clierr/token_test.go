package clierr

import "testing"

func TestTokenRefusal(t *testing.T) {
	cases := []struct {
		name, code, msg, wantMsg, wantHint string
	}{
		{
			"expired",
			CodeTokenExpired, "this token expired on 2027-03-24; make a new one",
			"this token expired on 2027-03-24",
			"make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN",
		},
		{
			"another branch",
			CodeTokenScope, "this token may read alice/dotfiles and push only sync-upstream there; it may not change feature",
			"this token may read alice/dotfiles and push only sync-upstream there; it may not change feature",
			"push sync-upstream, or make a token that allows feature: gs token create --repo alice/dotfiles --push feature --name <name>",
		},
		{
			"base branch",
			CodeTokenScope, "this token may read alice/dotfiles and push only sync-upstream there; it may not change main, the base branch",
			"this token may read alice/dotfiles and push only sync-upstream there; it may not change main, the base branch",
			"push a branch the token allows and open a review; a person lands it into the base branch",
		},
		{
			"land",
			CodeTokenScope, "this token may read alice/dotfiles and push only sync-upstream there; it cannot be used for POST /api/v1/repos/alice/dotfiles/reviews/R3/land",
			"this token may read alice/dotfiles and push only sync-upstream there; it cannot be used for POST /api/v1/repos/alice/dotfiles/reviews/R3/land",
			"run it with your own login instead (unset GS_TOKEN)",
		},
		{
			"read only token on the API",
			CodeTokenScope, "this token may only read alice/dotfiles; it cannot be used for POST /api/v1/repos/alice/dotfiles/reviews",
			"this token may only read alice/dotfiles; it cannot be used for POST /api/v1/repos/alice/dotfiles/reviews",
			"run it with your own login instead (unset GS_TOKEN)",
		},
		{
			"another repo",
			CodeTokenScope, "gs-token-scope: this token does not reach bob/site",
			"this token does not reach bob/site",
			"make a token for it: gs token create --repo bob/site --push <branch> --name <name>",
		},
		{
			"not the pusher's",
			CodeTokenScope, "gs-token-scope: this token does not belong to the pusher",
			"this token does not belong to the pusher",
			"make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, hint := TokenRefusal(tc.code, tc.msg)
			if msg != tc.wantMsg || hint != tc.wantHint {
				t.Errorf("TokenRefusal = %q, %q\nwant %q, %q", msg, hint, tc.wantMsg, tc.wantHint)
			}
		})
	}
}
