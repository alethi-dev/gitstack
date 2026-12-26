package local

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// CreateTag implements gitserver.Stacks: under the repo's write, it checks
// the commit exists and the tag does not, then moves the ref through
// socket.AcceptServerPush, so a tag made through the API meets every rule
// a pushed tag does (docs/design/2026-11-22-tags-and-git-verbs.md: who may
// write tags, create-only, the landed-commit rule) and publishes the same
// events (BranchesMoved.Tags: the mirror and tag builds).
func (st *Stacks) CreateTag(ctx context.Context, req gitserver.CreateTagRequest) (err error) {
	if !socket.ValidTagName(req.Tag) {
		return stackErr(400, "invalid_tag", "tag names follow git's ref name rules", nil)
	}
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return err
	}
	defer func() { st.srv.touchSize(req.Repo, bare) }()
	caller := ctx
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return err
	}
	locked := true
	defer func() {
		if locked {
			endWrite(ctx, wl, &err)
		}
	}()
	ctx, bare = wl.Context(ctx), wl.Dir()
	sha, err := resolveCommitRev(ctx, bare, req.SHA)
	if errors.Is(err, gitserver.ErrUnknownRev) || (err == nil && sha != req.SHA) {
		return stackErr(404, "unknown_commit", "the tag must point at a commit of this repo, named by its full id", nil)
	}
	if err != nil {
		return internalErr("read_commit", err)
	}
	ref := "refs/tags/" + req.Tag
	if _, err := refs.ReadTip(ctx, bare, ref); err == nil {
		return stackErr(409, "tag_exists", "tag "+req.Tag+" exists already; tags never move", map[string]any{"tag": req.Tag})
	} else if !errors.Is(err, refs.ErrNoSuchRef) {
		return internalErr("read_tag", err)
	}
	accepted, err := socket.AcceptServerPush(ctx, st.cb, socket.ServerPush{
		Bare: bare, Repo: req.Repo, PusherULID: req.ActorULID, PusherToken: req.ActorToken,
		Branch: socket.Update{Ref: ref, New: sha}, Limits: st.limits,
	})
	if err != nil {
		return pushErr(gitserver.CommitFilesRequest{Branch: req.Tag}, err)
	}
	locked = false
	endErr := wl.End(ctx)
	accepted.Publish(caller)
	if endErr != nil {
		return lockErr(endErr)
	}
	return nil
}
