package feedback

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// PostgresStore is the feedback Store on the app database. Item metadata,
// votes and screenshots live in the database: votes as one row per voter,
// so upvote is a single idempotent insert, and a screenshot's bytes in
// feedback_screenshots, beside its item, whose screenshot column keeps
// the file name the MIME type is read from.
type PostgresStore struct {
	sqlDB *sql.DB     // write pool; used by db.Tx
	q     *db.Queries // reads (read pool)
	qw    *db.Queries // writes (write pool)

	mu  sync.Mutex
	now func() time.Time
}

// NewPostgresStore binds one handle for both reads and writes.
func NewPostgresStore(sqlDB *sql.DB) *PostgresStore {
	return NewPostgresStoreRW(sqlDB, sqlDB)
}

// NewPostgresStoreRW splits reads onto readDB and writes onto writeDB.
func NewPostgresStoreRW(readDB, writeDB *sql.DB) *PostgresStore {
	return &PostgresStore{
		sqlDB: writeDB, q: db.New(readDB), qw: db.New(writeDB), now: time.Now,
	}
}

// SetNow overrides the store clock for tests.
func (s *PostgresStore) SetNow(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

func (s *PostgresStore) clock() func() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

func itemFromRow(r db.Feedback, voters []string) Item {
	return Item{
		ID: r.ID, Kind: Kind(r.Kind), Title: r.Title, Details: r.Details,
		CreatedAt: r.CreatedAt, AuthorULID: r.AuthorULID,
		Screenshot: r.Screenshot, Page: r.Page,
		Build: r.Build, UserAgent: r.UserAgent, GSVersion: r.GSVersion,
		Response:    r.Response,
		RespondedAt: r.RespondedAt, ResponderULID: r.ResponderUlid,
		Status: r.Status, Visibility: r.Visibility, ArchivedAt: r.ArchivedAt,
		VoterULIDs: voters,
	}
}

// withVotes joins every feedback vote onto rows and builds their Items.
func (s *PostgresStore) withVotes(ctx context.Context, rows []db.Feedback) []Item {
	votes, err := s.q.ListAllFeedbackVotes(ctx)
	if err != nil {
		log.Error("feedback store: list all votes", "err", err)
		return []Item{}
	}
	byID := map[string][]string{}
	for _, v := range votes {
		byID[v.FeedbackID] = append(byID[v.FeedbackID], v.UserULID)
	}
	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		out = append(out, itemFromRow(r, byID[r.ID]))
	}
	return out
}

func (s *PostgresStore) List(ctx context.Context) []Item {
	rows, err := s.q.ListFeedback(ctx)
	if err != nil {
		log.Error("feedback store: list items", "err", err)
		return []Item{}
	}
	return s.withVotes(ctx, rows)
}

// ListArchived returns only archived (soft-deleted) items, newest archive
// first. Active items are served by List.
func (s *PostgresStore) ListArchived(ctx context.Context) []Item {
	rows, err := s.q.ListArchivedFeedback(ctx)
	if err != nil {
		log.Error("feedback store: list archived items", "err", err)
		return []Item{}
	}
	return s.withVotes(ctx, rows)
}

func (s *PostgresStore) Get(ctx context.Context, id string) (Item, bool) {
	row, err := s.q.GetFeedback(ctx, id)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Error("feedback store: get item", "err", err)
		}
		return Item{}, false
	}
	voters, err := s.q.ListFeedbackVotes(ctx, id)
	if err != nil {
		log.Error("feedback store: get item votes", "err", err)
		return Item{}, false
	}
	return itemFromRow(row, voters), true
}

func (s *PostgresStore) Create(ctx context.Context, in CreateInput) (Item, error) {
	in, err := normalizeCreateInput(in)
	if err != nil {
		return Item{}, err
	}
	id, err := ulid.New()
	if err != nil {
		return Item{}, fmt.Errorf("mint feedback id: %w", err)
	}
	item := Item{
		ID: id, Kind: in.Kind, Title: in.Title, Details: in.Details,
		AuthorULID: in.AuthorULID, Page: in.Page, Visibility: in.Visibility,
		Build: in.Build, UserAgent: in.UserAgent, GSVersion: in.GSVersion,
		CreatedAt: s.clock()().UTC().Format(time.RFC3339),
	}
	var shot []byte
	if in.Screenshot != nil && len(in.Screenshot.Bytes) > 0 {
		item.Screenshot = id + ScreenshotExt(in.Screenshot.MIME)
		shot = in.Screenshot.Bytes
	}
	err = db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		if err := q.InsertFeedback(ctx, db.InsertFeedbackParams{
			ID: item.ID, Kind: string(item.Kind), Title: item.Title,
			Details: item.Details, CreatedAt: item.CreatedAt,
			AuthorULID: item.AuthorULID, Screenshot: item.Screenshot,
			Page: item.Page, Visibility: item.Visibility,
			Build: item.Build, UserAgent: item.UserAgent, GSVersion: item.GSVersion,
		}); err != nil {
			return err
		}
		if shot == nil {
			return nil
		}
		if err := q.InsertFeedbackScreenshot(ctx, db.InsertFeedbackScreenshotParams{FeedbackID: item.ID, Body: shot}); err != nil {
			return fmt.Errorf("write feedback screenshot: %w", err)
		}
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return item, nil
}

func (s *PostgresStore) Screenshot(ctx context.Context, id string) (string, []byte, error) {
	item, ok := s.Get(ctx, id)
	if !ok || item.Screenshot == "" {
		return "", nil, ErrNotFound
	}
	mime := ScreenshotMIME(item.Screenshot)
	if mime == "" {
		return "", nil, ErrNotFound
	}
	body, err := s.q.GetFeedbackScreenshot(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, ErrNotFound
		}
		return "", nil, err
	}
	return mime, body, nil
}

func (s *PostgresStore) Upvote(ctx context.Context, id, userULID string) (Item, error) {
	return s.setVote(ctx, id, userULID, true)
}

func (s *PostgresStore) Unvote(ctx context.Context, id, userULID string) (Item, error) {
	return s.setVote(ctx, id, userULID, false)
}

// setVote casts (on) or takes back (!on) userULID's vote on a public item.
// Both directions are idempotent: the vote row is inserted-or-ignored and
// deleted-if-present.
func (s *PostgresStore) setVote(ctx context.Context, id, userULID string, on bool) (Item, error) {
	userULID = strings.TrimSpace(userULID)
	if !ulid.Valid(userULID) {
		return Item{}, ErrVoterRequired
	}
	var out Item
	err := db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		row, err := q.GetFeedback(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		// A private item is off the board, so nobody else can have seen
		// it to vote on it.
		if row.Visibility != VisibilityPublic {
			return ErrPublicVotesOnly
		}
		if on {
			err = q.InsertFeedbackVote(ctx, db.InsertFeedbackVoteParams{FeedbackID: id, UserULID: userULID})
		} else {
			err = q.DeleteFeedbackVote(ctx, db.DeleteFeedbackVoteParams{FeedbackID: id, UserULID: userULID})
		}
		if err != nil {
			return err
		}
		voters, err := q.ListFeedbackVotes(ctx, id)
		if err != nil {
			return err
		}
		out = itemFromRow(row, voters)
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return out, nil
}

func (s *PostgresStore) Respond(ctx context.Context, id string, in RespondInput) (Item, error) {
	in, err := normalizeRespondInput(in)
	if err != nil {
		return Item{}, err
	}
	var out Item
	err = db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		row, err := q.GetFeedback(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		respondedAt := s.clock()().UTC().Format(time.RFC3339)
		if err := q.UpdateFeedbackResponse(ctx, db.UpdateFeedbackResponseParams{
			Response:      in.Response,
			RespondedAt:   respondedAt,
			ResponderUlid: in.ResponderULID,
			ID:            id,
		}); err != nil {
			return err
		}
		row.Response = in.Response
		row.RespondedAt = respondedAt
		row.ResponderUlid = in.ResponderULID
		voters, err := q.ListFeedbackVotes(ctx, id)
		if err != nil {
			return err
		}
		out = itemFromRow(row, voters)
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return out, nil
}

// SetStatus flips an item's open/resolved status. Status is orthogonal to the
// archive state, so it may be changed on an archived item as well.
func (s *PostgresStore) SetStatus(ctx context.Context, id, status string) error {
	status, err := NormalizeStatus(status)
	if err != nil {
		return err
	}
	n, err := s.qw.SetFeedbackStatus(ctx, db.SetFeedbackStatusParams{Status: status, ID: id})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Archive soft-deletes an item by stamping archived_at, hiding it from List
// (and every consumer built on it) while keeping the row recoverable via
// Restore. The status field is left untouched.
func (s *PostgresStore) Archive(ctx context.Context, id string) error {
	archivedAt := s.clock()().UTC().Format(time.RFC3339)
	n, err := s.qw.ArchiveFeedback(ctx, db.ArchiveFeedbackParams{ArchivedAt: archivedAt, ID: id})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Restore clears archived_at, returning a previously archived item to List
// with its prior status preserved.
func (s *PostgresStore) Restore(ctx context.Context, id string) error {
	n, err := s.qw.RestoreFeedback(ctx, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) Delete(ctx context.Context, id string) error {
	if _, ok := s.Get(ctx, id); !ok {
		return ErrNotFound
	}
	// The screenshot's row goes with the item's (ON DELETE CASCADE).
	return s.qw.DeleteFeedback(ctx, id)
}
