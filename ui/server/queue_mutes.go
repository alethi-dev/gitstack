package server

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Muted repos: the repos a person keeps out of their queue, for ones whose
// open stacks are meant to stay open (examples, test rigs). A mute is the
// person's own. It takes the repo's stacks out of what waits on them, on
// the dashboard and in the top bar (evaluateDashboardStates), and the
// repo's issues out of their assigned ones (assignedIssues); the repo and
// its pages stay as they are. They are managed in Settings, Queue.

// QueueMuteStore is the muted repos (queuemutes.Store): each user's repo
// ids.
type QueueMuteStore interface {
	List(ctx context.Context, userULID string) ([]string, error)
	Mute(ctx context.Context, userULID, repoID string) error
	Unmute(ctx context.Context, userULID, repoID string) error
}

// queueMutedRepos is the ids of the repos viewer muted. A list that cannot
// be read mutes nothing (logged): the queue then shows too much, never too
// little.
func (s *Server) queueMutedRepos(ctx context.Context, viewer *users.User) map[string]bool {
	if s.opts.QueueMutes == nil || viewer == nil {
		return nil
	}
	ids, err := s.opts.QueueMutes.List(ctx, viewer.ULID)
	if err != nil {
		log.WarnContext(ctx, "queue: muted repos", "user", viewer.ULID, "err", err)
		return nil
	}
	muted := make(map[string]bool, len(ids))
	for _, id := range ids {
		muted[id] = true
	}
	return muted
}
