// Package moderation keeps what a repo's maintainers did to moderate it: the
// users they blocked and the comments they hid. A blocked user's pushes and
// comments on the repo are refused, their comments there are hidden, and
// their lanes in it are dropped when the block is made. Both live in the
// app database (repo_blocks, hidden_comments), keyed by ULID so a renamed
// account stays blocked, and go with the repo.
package moderation

import (
	"context"
	"database/sql"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Block is one blocked user.
type Block struct {
	UserULID  string `json:"user_ulid"`
	CreatedAt string `json:"created_at"`
	CreatedBy string `json:"created_by"`
}

// Store reads and writes blocks. A nil Store blocks no one.
type Store struct {
	q *db.Queries
}

// New returns a Store over the app database.
func New(sqlDB *sql.DB) *Store { return &Store{q: db.New(sqlDB)} }

// Block blocks userULID on ns/name, by the acting maintainer by. Blocking
// twice keeps the first record.
func (s *Store) Block(ctx context.Context, ns, name, userULID, by string) error {
	return s.q.UpsertRepoBlock(ctx, db.UpsertRepoBlockParams{
		Namespace: ns, Name: name, UserULID: userULID,
		CreatedAt: time.Now().UTC().Format(time.RFC3339), CreatedBy: by,
	})
}

// Unblock lifts a block; false when there was none.
func (s *Store) Unblock(ctx context.Context, ns, name, userULID string) (bool, error) {
	n, err := s.q.DeleteRepoBlock(ctx, db.DeleteRepoBlockParams{Namespace: ns, Name: name, UserULID: userULID})
	return n > 0, err
}

// IsBlocked reports whether userULID is blocked on ns/name.
func (s *Store) IsBlocked(ctx context.Context, ns, name, userULID string) (bool, error) {
	if s == nil || userULID == "" {
		return false, nil
	}
	n, err := s.q.IsRepoBlocked(ctx, db.IsRepoBlockedParams{Namespace: ns, Name: name, UserULID: userULID})
	return n > 0, err
}

// List is ns/name's blocks, oldest first.
func (s *Store) List(ctx context.Context, ns, name string) ([]Block, error) {
	if s == nil {
		return nil, nil
	}
	rows, err := s.q.ListRepoBlocks(ctx, db.ListRepoBlocksParams{Namespace: ns, Name: name})
	if err != nil {
		return nil, err
	}
	out := make([]Block, 0, len(rows))
	for _, r := range rows {
		out = append(out, Block{UserULID: r.UserULID, CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy})
	}
	return out, nil
}

// BlockedSet is ns/name's blocked ULIDs, for hiding their comments.
func (s *Store) BlockedSet(ctx context.Context, ns, name string) (map[string]bool, error) {
	list, err := s.List(ctx, ns, name)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(list))
	for _, b := range list {
		out[b.UserULID] = true
	}
	return out, nil
}

// ForgetUser drops every block of userULID, on account deletion.
func (s *Store) ForgetUser(ctx context.Context, userULID string) error {
	if s == nil {
		return nil
	}
	return s.q.DeleteRepoBlocksForUser(ctx, userULID)
}

// Hide hides comment commentID on ns/name, by the acting maintainer by.
func (s *Store) Hide(ctx context.Context, ns, name, commentID, by string) error {
	return s.q.UpsertHiddenComment(ctx, db.UpsertHiddenCommentParams{
		Namespace: ns, Name: name, CommentID: commentID,
		CreatedAt: time.Now().UTC().Format(time.RFC3339), CreatedBy: by,
	})
}

// Unhide shows a hidden comment again; false when it was not hidden.
func (s *Store) Unhide(ctx context.Context, ns, name, commentID string) (bool, error) {
	n, err := s.q.DeleteHiddenComment(ctx, db.DeleteHiddenCommentParams{Namespace: ns, Name: name, CommentID: commentID})
	return n > 0, err
}

// Hidden is what ns/name hides: the hidden comments and the blocked users,
// whose comments are hidden too.
type Hidden struct {
	Comments map[string]bool
	Authors  map[string]bool
}

// Empty reports whether nothing is hidden.
func (h Hidden) Empty() bool { return len(h.Comments) == 0 && len(h.Authors) == 0 }

// HiddenIn reads what ns/name hides. A nil Store hides nothing.
func (s *Store) HiddenIn(ctx context.Context, ns, name string) (Hidden, error) {
	if s == nil {
		return Hidden{}, nil
	}
	// The hidden comments and the blocked users, in one query.
	rows, err := s.q.ListHiddenCommentsAndBlocks(ctx, db.ListHiddenCommentsAndBlocksParams{Namespace: ns, Name: name})
	if err != nil {
		return Hidden{}, err
	}
	out := Hidden{Comments: map[string]bool{}, Authors: map[string]bool{}}
	for _, r := range rows {
		if r.Kind == "author" {
			out.Authors[r.ID] = true
		} else {
			out.Comments[r.ID] = true
		}
	}
	return out, nil
}
