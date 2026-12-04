package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

func (s *Server) issueActor(r *http.Request) connect.Actor {
	u := ctxUser(r)
	if u == nil {
		return connect.Actor{}
	}
	return connect.Actor{Handle: u.Handle, ULID: u.ULID}
}

// writeBackActor resolves the identity a GitHub write-back runs as. With
// PostAsSelf off it returns a bot actor (empty ActingToken). With PostAsSelf on
// it loads/refreshes the user's GitHub user-to-server token so GitHub attributes
// the write to them; if that token is missing or unrefreshable it writes a 403
// "reconnect" response and returns ok=false (block-and-prompt, never silent bot).
func (s *Server) writeBackActor(w http.ResponseWriter, r *http.Request, namespace string) (connect.Actor, bool) {
	u := ctxUser(r)
	if u == nil {
		return connect.Actor{}, true
	}
	act := connect.Actor{Handle: u.Handle, ULID: u.ULID}
	if !u.PostAsSelf {
		return act, true
	}
	token, err := s.githubAppUserAccessToken(r.Context(), u)
	if err != nil {
		if errors.Is(err, githubapp.ErrDisabled) {
			writeGitHubAppDisabled(w)
			return connect.Actor{}, false
		}
		if githubNeedsReconnect(err) {
			writeErrDetails(w, http.StatusForbidden, "github_user_auth_required",
				u.GitHubConnectVerb()+" your GitHub account to post to GitHub as yourself.",
				map[string]any{"auth_url": githubAppUserAuthBackURL(namespace)})
			return connect.Actor{}, false
		}
		writeInternalErr(r.Context(), w, "github_app_user_token", err)
		return connect.Actor{}, false
	}
	act.ActingToken = token
	return act, true
}

// queueStackCloses queues the closes of the issues the stack on branch
// names once a land or abandon that closed completed has completed it
// (issues.Service.StackCompleted), and the close job delivers them. It
// reads the stack's reviews detached, with a deadline, so the response
// never waits on it.
func (s *Server) queueStackCloses(repoRec *registry.Repo, branch string, completed []string, by connect.Actor) {
	if s.issues == nil || repoRec == nil || branch == "" {
		return
	}
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		return
	}
	rec := *repoRec
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		defer recoverLogged(bg, "issues: queue a stack's closes")
		s.issues.StackCompleted(bg, rec, branch, completed, by)
	}()
}
