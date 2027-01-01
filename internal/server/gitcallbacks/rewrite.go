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
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Rewriter is the app's part of a history rewrite, on the app database,
// which is the one the storage core keeps refs in.
type Rewriter struct{ DB *sql.DB }

var _ local.Rewriter = Rewriter{}

// CommitRewrite implements local.Rewriter: the audit log's record of it.
func (Rewriter) CommitRewrite(ctx context.Context, tx refstore.Tx, rw local.AppliedRewrite) error {
	id, err := ulid.New()
	if err != nil {
		return fmt.Errorf("gitcallbacks: rewrite: mint an audit id: %w", err)
	}
	args, err := json.Marshal(map[string]any{
		"rewrite": rw.ID, "reason": rw.Reason, "old_tip": rw.OldTip, "new_tip": rw.NewTip, "commits": rw.Rewritten,
	})
	if err != nil {
		return err
	}
	err = db.CommitRewrite(ctx, tx, rw.Repo.ID, db.InsertAdminAuditParams{
		ID: id, ActorUlid: rw.ActorULID, Action: "repo.rewrite_history", TargetType: "repo", TargetID: rw.Repo.ID,
		Args: string(args), CreatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if errors.Is(err, db.ErrRevertUnfinished) {
		return &gitserver.RewriteRefusal{Code: gitserver.RewriteBusy,
			Message: "the server is reverting a land that broke the base branch; try again once that is done"}
	}
	return err
}

// UpdateRewritten implements local.Rewriter.
func (r Rewriter) UpdateRewritten(ctx context.Context, rw local.RewrittenRepo) error {
	return db.UpdateRewritten(ctx, r.DB, rw.Repo.ID, rw.Commits, rw.Files)
}
