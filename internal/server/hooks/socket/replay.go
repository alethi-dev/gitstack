package socket

import (
	"context"
	"maps"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// Replay returns the cloud storage core's replay of a push whose
// post-receive never ran (repocache.Options.Replay;
// docs/design/2026-10-17-cloud-storage.md, "A push"): the server that ran
// the push died, or lost its lease, after receive-pack's ref transaction
// committed and before post-receive finished, and the next write of the
// repo finishes it. cb answers the app's questions as it does for the
// hooks. storagecore.Install installs it.
func Replay(cfg *config.Config, cb gitserver.Callbacks) repocache.ReplayFunc {
	return newServer(cfg, cb).replay
}

// replay does post-receive's work for p as its own post-receive would
// have (postReceive): the review records of a manifest push, the
// description retire of a branch delete. It runs as a hook inside the
// write it is replayed under, rejoining it by token in its cache dir
// (lockRepo's repolock.ForHook), and so never takes the lock. Its events,
// the push's ReviewsChanged and the BranchesMoved the app turns into the
// meter, the mirror push and the CI sweep, are returned for after the
// write ends, since the app's handlers write the repo back. What it would
// have told the client is logged.
//
// It runs only on a write it can rejoin: without one the work could not
// be fenced, so it refuses and the row waits.
func (s *server) replay(ctx context.Context, dir, token string, p repocache.PendingPush) (func(context.Context), error) {
	wl, err := repolock.ForHook(token, dir)
	if err != nil {
		return nil, err
	}
	// The hook's view of the write releases nothing.
	_ = wl.End(ctx)

	env := maps.Clone(p.Env)
	if env == nil {
		env = map[string]string{}
	}
	env[gitcmd.LeaseTokenEnv] = token
	req := Request{RepoPath: dir, GitEnv: env}
	for _, u := range p.Refs {
		req.Updates = append(req.Updates, Update{Old: orZero(u.Old), New: orZero(u.New), Ref: u.Name})
	}
	// The refs are committed: the records must land whatever the replayed
	// write's caller does next.
	ctx = context.WithoutCancel(ctx)
	log.InfoContext(ctx, "post-receive replay", "repo", req.RepoPath, "push", p.ID, "updates", len(req.Updates))
	stdout, stderr, events := s.postReceive(ctx, req)
	if stdout != "" || stderr != "" {
		log.InfoContext(ctx, "post-receive replay: the push's output", "repo", s.repoQual(req), "push", p.ID,
			"stdout", stdout, "stderr", stderr)
	}
	if repo, ok := s.repoID(req); ok {
		events = append(events, pushedBranches(repo, req))
	}
	return func(ctx context.Context) {
		for _, ev := range events {
			s.publish(ctx, ev)
		}
	}, nil
}
