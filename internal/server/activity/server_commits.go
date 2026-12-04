package activity

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// ServerCommit is a commit the server wrote with a person as its git
// author (users.CommitIdentity): a squash land, a server revert, a commit
// through the API.
type ServerCommit struct {
	SHA      string
	UserULID string
}

// RecordServerCommits records commits the server wrote in repoID, each
// authored as its user (server_commits), in one transaction. The commit
// index counts a commit authored with a GitStack noreply address only when
// it is recorded here for that user. A commit recorded already keeps its
// first row. It runs synchronously, before the move that carries the
// commits kicks the index; a failure is logged and swallowed, like every
// Record method, and leaves those commits off the chart if their email is
// a GitStack noreply.
func (r *Recorder) RecordServerCommits(ctx context.Context, repoID string, commits []ServerCommit) {
	if r == nil || repoID == "" || len(commits) == 0 {
		return
	}
	err := db.Tx(ctx, r.writeDB, func(q *db.Queries) error {
		for _, c := range commits {
			if c.SHA == "" || c.UserULID == "" {
				continue
			}
			if err := q.InsertServerCommit(ctx, db.InsertServerCommitParams{RepoID: repoID, SHA: c.SHA, UserULID: c.UserULID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		log.WarnContext(ctx, "activity: server commits", "repo", repoID, "commits", len(commits), "err", err)
	}
}

// serverCommits is every commit the server wrote in repoID, by id: the
// user each was authored as.
func serverCommits(ctx context.Context, q *db.Queries, repoID string) (map[string]string, error) {
	rows, err := q.ListServerCommits(ctx, repoID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.SHA] = r.UserULID
	}
	return out, nil
}
