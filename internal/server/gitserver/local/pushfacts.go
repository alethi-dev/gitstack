package local

import (
	"context"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/policyscript/policygit"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

var _ gitserver.PushFacts = (*Server)(nil)

// PushChange implements gitserver.PushFacts.
func (s *Server) PushChange(ctx context.Context, repo gitserver.RepoID, base, tip string) (policyscript.Change, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.PushChange", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (policyscript.Change, error) {
		return policygit.Build(ctx, bare, base, tip, "")
	})
}
