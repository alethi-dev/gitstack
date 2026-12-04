package httpapinode

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/views"
)

// uiModeration adapts the JSON API's moderation to the repo settings
// page's Blocked section (uiserver.RepoModeration).
type uiModeration struct{ srv *httpapi.Server }

func (m uiModeration) Blocked(ctx context.Context, rec *registry.Repo) ([]views.RepoSettingsBlocked, error) {
	return m.srv.BlockedUsers(ctx, rec)
}

func (m uiModeration) Block(ctx context.Context, rec *registry.Repo, actor *users.User, handle string) error {
	_, _, err := m.srv.BlockUser(ctx, rec, actor, handle)
	switch {
	case errors.Is(err, httpapi.ErrUnknownUser):
		return uiserver.ErrBlockUnknownUser
	case errors.Is(err, httpapi.ErrCannotBlock):
		return uiserver.ErrCannotBlock
	}
	return err
}

func (m uiModeration) Unblock(ctx context.Context, rec *registry.Repo, handle string) error {
	_, err := m.srv.UnblockUser(ctx, rec, handle)
	return err
}
