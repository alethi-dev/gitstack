// Package notices sends GitStack's account emails: the security notices
// and billing warnings (docs/design/2026-11-21-transactional-email.md).
//
// Every notice goes through the email_outbox table. The code that saw the
// event enqueues the rendered message under a unique key (a second enqueue
// of the key is a no-op), and one cluster job drains the table, claiming
// each row so that two servers never send the same one. Resend gets the
// row's key as its idempotency key, so a row sent again after a crash is
// still one email.
package notices

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

const (
	// drainInterval is how often the drainer looks for due rows when no
	// enqueue on its own server wakes it.
	drainInterval = 30 * time.Second
	// maxAttempts is how many times a row is tried before it is failed.
	maxAttempts = 5
	// stuckAfter is how long a claimed row may stay mid-send before it is
	// taken to be lost with its server and tried again. One Send takes
	// well under a minute (three attempts of at most 15 seconds).
	stuckAfter = 10 * time.Minute
	// scrubAfter is how long a finished row keeps its address and bodies.
	scrubAfter = 30 * 24 * time.Hour
	// maxPerPass bounds one pass, so a backlog cannot hold the job.
	maxPerPass = 100
	// maxErrorText bounds the last_error kept on a row.
	maxErrorText = 500
)

// retryDelays is the wait before attempt n+1 after attempt n failed for a
// reason worth retrying: retryDelays[n-1].
var retryDelays = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour}

// Sender sends one email. *email.Client is one.
type Sender interface {
	Send(ctx context.Context, msg email.Message) error
}

// Outbox queues notices in the app database and sends them.
type Outbox struct {
	sqlDB *sql.DB
	send  Sender
	now   func() time.Time
	wake  chan struct{}
}

// NewOutbox is an outbox over the app database sqlDB, sending with send.
func NewOutbox(sqlDB *sql.DB, send Sender) *Outbox {
	return &Outbox{sqlDB: sqlDB, send: send, now: time.Now, wake: make(chan struct{}, 1)}
}

// Enqueue queues msg under key, of kind (for logs: "security", "grace").
// It reports whether it queued anything: false means a notice with key was
// queued before, and nothing changes.
func (o *Outbox) Enqueue(ctx context.Context, kind, key string, msg email.Message) (bool, error) {
	if key == "" || msg.To == "" {
		return false, errors.New("notices: enqueue needs a key and a recipient")
	}
	n, err := db.New(o.sqlDB).InsertEmailOutbox(ctx, db.InsertEmailOutboxParams{
		Key: key, Kind: kind, ToAddr: msg.To, Subject: msg.Subject,
		Html: msg.HTML, BodyText: msg.Text, Now: o.now().UTC(),
	})
	if err != nil {
		return false, fmt.Errorf("notices: enqueue: %w", err)
	}
	if n > 0 {
		select {
		case o.wake <- struct{}{}:
		default:
		}
	}
	return n > 0, nil
}

// Has reports whether a notice with key was ever queued.
func (o *Outbox) Has(ctx context.Context, key string) (bool, error) {
	return db.New(o.sqlDB).EmailOutboxHasKey(ctx, key)
}

// Start runs the drainer as a cluster job until ctx is done: every
// drainInterval, at start, and after each enqueue on this server.
func (o *Outbox) Start(ctx context.Context, runner jobs.Runner) {
	runner.Start(ctx, jobs.Job{
		Name:      "email-outbox",
		Scope:     jobs.Cluster,
		Interval:  drainInterval,
		Immediate: true,
		Wake:      o.wake,
		Run:       func(ctx context.Context) { o.Drain(ctx) },
	})
}

// Drain does one pass: rows left mid-send go back to pending (or fail),
// due rows are sent one at a time, and old finished rows are scrubbed. It
// returns how many rows it sent. Safe to run on two servers at once: a
// row is claimed before it is sent, and a claim takes a row no one else
// holds.
func (o *Outbox) Drain(ctx context.Context) int {
	q := db.New(o.sqlDB)
	now := o.now().UTC()
	cutoff := now.Add(-stuckAfter)
	if n, err := q.FailStuckEmailOutbox(ctx, db.FailStuckEmailOutboxParams{Cutoff: cutoff, MaxAttempts: maxAttempts}); err != nil {
		log.WarnContext(ctx, "email outbox: fail stuck rows", "err", err)
	} else if n > 0 {
		log.WarnContext(ctx, "email outbox: rows lost mid-send used every attempt", "count", n)
	}
	if n, err := q.RequeueStuckEmailOutbox(ctx, db.RequeueStuckEmailOutboxParams{Now: now, Cutoff: cutoff, MaxAttempts: maxAttempts}); err != nil {
		log.WarnContext(ctx, "email outbox: requeue stuck rows", "err", err)
	} else if n > 0 {
		log.InfoContext(ctx, "email outbox: rows lost mid-send queued again", "count", n)
	}
	sent := 0
	for range maxPerPass {
		if ctx.Err() != nil {
			break
		}
		row, err := q.ClaimEmailOutbox(ctx, o.now().UTC())
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			log.WarnContext(ctx, "email outbox: claim", "err", err)
			break
		}
		if o.deliver(ctx, q, row) {
			sent++
		}
	}
	if _, err := q.ScrubEmailOutbox(ctx, now.Add(-scrubAfter)); err != nil {
		log.WarnContext(ctx, "email outbox: scrub", "err", err)
	}
	return sent
}

// deliver sends one claimed row and records how it went.
func (o *Outbox) deliver(ctx context.Context, q *db.Queries, row db.ClaimEmailOutboxRow) bool {
	err := o.send.Send(ctx, email.Message{
		To: row.ToAddr, Subject: row.Subject, HTML: row.Html, Text: row.BodyText,
		IdempotencyKey: row.Key,
	})
	// The record is written even when ctx ended mid-send: a row left in
	// sending waits stuckAfter for nothing.
	wctx := context.WithoutCancel(ctx)
	if err == nil {
		if merr := q.MarkEmailOutboxSent(wctx, db.MarkEmailOutboxSentParams{Now: o.now().UTC(), ID: row.ID}); merr != nil {
			log.ErrorContext(ctx, "email outbox: mark sent", "id", row.ID, "err", merr)
		}
		log.InfoContext(ctx, "email outbox: sent", "id", row.ID, "kind", row.Kind)
		return true
	}
	text := err.Error()
	if len(text) > maxErrorText {
		text = text[:maxErrorText]
	}
	if email.IsPermanent(err) || int(row.Attempts) >= maxAttempts {
		log.ErrorContext(ctx, "email outbox: send failed for good", "id", row.ID, "kind", row.Kind, "attempts", row.Attempts, "err", err)
		if ferr := q.FailEmailOutbox(wctx, db.FailEmailOutboxParams{LastError: text, ID: row.ID}); ferr != nil {
			log.ErrorContext(ctx, "email outbox: mark failed", "id", row.ID, "err", ferr)
		}
		return false
	}
	next := o.now().UTC().Add(retryDelays[min(int(row.Attempts), len(retryDelays))-1])
	log.WarnContext(ctx, "email outbox: send failed, will retry", "id", row.ID, "kind", row.Kind, "attempts", row.Attempts, "next", next, "err", err)
	if rerr := q.RetryEmailOutbox(wctx, db.RetryEmailOutboxParams{NextAt: next, LastError: text, ID: row.ID}); rerr != nil {
		log.ErrorContext(ctx, "email outbox: requeue", "id", row.ID, "err", rerr)
	}
	return false
}

// SetClock replaces the outbox's clock, for tests that move time.
func (o *Outbox) SetClock(now func() time.Time) { o.now = now }
