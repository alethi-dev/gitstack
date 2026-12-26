package socket

import (
	"context"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
)

// authCapture is the app side of a pre-receive that records the push it
// is asked about.
type authCapture struct {
	gitserver.Callbacks
	got gitserver.PushAuthorization
}

func (a *authCapture) AuthorizePush(_ context.Context, req gitserver.PushAuthorization) (gitserver.Verdict, error) {
	a.got = req
	return gitserver.Verdict{Allow: true}, nil
}

func (a *authCapture) RepoPolicy(context.Context, gitserver.RepoID) (gitserver.RepoPolicy, error) {
	return gitserver.RepoPolicy{BaseBranch: "main"}, nil
}

// Pre-receive hands the app the scoped token the transport named in the
// hook's environment, and none when it named none. The variable is one
// the hooks forward from receive-pack's environment, which the transport
// sets; a push option never becomes it.
func TestAuthorizePushPassesTheScopedToken(t *testing.T) {
	cb := &authCapture{}
	s := &server{cb: cb}
	env := map[string]string{RepoIDEnv: "01REPO", RepoNameEnv: "alice/demo", PusherULIDEnv: "01PUSHER", PusherTokenEnv: "01TOKEN"}
	if ref := s.authorizePush(context.Background(), Request{GitEnv: env}); ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	if cb.got.TokenID != "01TOKEN" || cb.got.PusherULID != "01PUSHER" {
		t.Errorf("authorization = %+v; want the token and the pusher", cb.got)
	}
	delete(env, PusherTokenEnv)
	env["GIT_PUSH_OPTION_COUNT"] = "1"
	env["GIT_PUSH_OPTION_0"] = PusherTokenEnv + "=01FORGED"
	if ref := s.authorizePush(context.Background(), Request{GitEnv: env}); ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	if cb.got.TokenID != "" {
		t.Errorf("TokenID = %q with no token in the environment; want none", cb.got.TokenID)
	}
	if !slices.Contains(hookcli.ForwardedEnv, PusherTokenEnv) || slices.Contains(hookcli.ForwardedEnv, "GIT_PUSH_OPTION_0") {
		t.Errorf("the hooks forward %v; want %s and no push option", hookcli.ForwardedEnv, PusherTokenEnv)
	}
}

// A server-built push (an API commit or tag) made with a scoped token
// reaches the app with the token, as a git push does, so the token's rule
// judges it: it never gets its user's full write.
func TestServerPushPassesTheScopedToken(t *testing.T) {
	cb := &authCapture{}
	repo := gitserver.RepoIDFor("01REPO", "alice", "demo")
	if err := PrecheckServerPush(context.Background(), cb, t.TempDir(), repo, "01PUSHER", "01TOKEN", "refs/heads/feat", ""); err != nil {
		t.Fatalf("precheck: %v", err)
	}
	if cb.got.TokenID != "01TOKEN" || cb.got.PusherULID != "01PUSHER" {
		t.Errorf("authorization = %+v; want the token and the pusher", cb.got)
	}
	req := serverPushRequest(ServerPush{Repo: repo, PusherULID: "01PUSHER", PusherToken: "01TOKEN",
		Branch: Update{Ref: "refs/heads/feat", New: "1111111111111111111111111111111111111111"}})
	if req.GitEnv[PusherTokenEnv] != "01TOKEN" {
		t.Errorf("server push env = %v; want %s", req.GitEnv, PusherTokenEnv)
	}
}
