package gitcallbacks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Rewriter is the app's part of a history rewrite, on the app database,
// which is the one the storage core keeps refs in (local.Rewriter).
type Rewriter struct{ DB *sql.DB }

// CommitRewrite implements local.Rewriter: the audit log's record of it.
func (Rewriter) CommitRewrite(ctx context.Context, tx refstore.Tx, rw gitserver.AppliedRewrite) error {
	id, err := ulid.New()
	if err != nil {
		return fmt.Errorf("gitcallbacks: rewrite: mint an audit id: %w", err)
	}
	action := "repo.rewrite_history"
	switch {
	case rw.Undone:
		action = "repo.undo_rewrite_history"
	case rw.Recovered:
		action = "repo.recover_rewrite_history"
	}
	args, err := json.Marshal(map[string]any{
		"rewrite": rw.ID, "reason": rw.Reason, "old_tip": rw.OldTip, "new_tip": rw.NewTip, "commits": rw.Rewritten,
	})
	if err != nil {
		return err
	}
	err = db.CommitRewrite(ctx, tx, rw.Repo.ID, db.InsertAdminAuditParams{
		ID: id, ActorUlid: rw.ActorULID, Action: action, TargetType: "repo", TargetID: rw.Repo.ID,
		Args: string(args), CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}, rw.Recovered)
	if errors.Is(err, db.ErrRevertUnfinished) {
		return &gitserver.RewriteRefusal{Code: gitserver.RewriteBusy,
			Message: "the server is reverting a land that broke the base branch; try again once that is done"}
	}
	return err
}

// UpdateRewritten implements local.Rewriter.
func (r Rewriter) UpdateRewritten(ctx context.Context, rw gitserver.RewrittenRepo) error {
	return db.UpdateRewritten(ctx, r.DB, rw.Repo.ID, rw.Commits, rw.Files)
}
