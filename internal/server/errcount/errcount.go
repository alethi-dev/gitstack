// Package errcount counts the server's errors by the hour, for the usage
// ping's errors of the last 24 hours (internal/server/usageping): 5xx
// answers, recovered panics, failed email sends, failed GitHub mirror
// pushes and the error lines background jobs log.
//
// Counting is in memory and costs a lock and a map increment, on errors
// only. Flush adds the counts to the app database's error_counts table,
// one row per hour, kind and job, and the server runs it about once a
// minute (FlushEvery), so the table holds every server's counts across
// restarts. Counts not yet flushed are lost when a process dies: at most a
// minute's.
package errcount

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Kind is what an error was.
type Kind string

const (
	// HTTP5xx is an answer with a 5xx status.
	HTTP5xx Kind = "http_5xx"
	// Panic is a panic the server recovered from: in a request, a
	// background job, or a goroutine a request or a write started.
	Panic Kind = "panic"
	// EmailFailed is an email send the provider refused or that failed,
	// a retry included.
	EmailFailed Kind = "email_failed"
	// MirrorPushFailed is a push to a GitHub mirror that failed.
	MirrorPushFailed Kind = "mirror_push_failed"
	// JobError is an error line a background job logged, counted under
	// the job's name.
	JobError Kind = "job_error"
)

// FlushEvery is how often the server adds its counts to the database.
const FlushEvery = time.Minute

// Keep is how long the database keeps an hour's counts.
const Keep = 7 * 24 * time.Hour

// maxPending bounds the counts held in memory while the database cannot
// take them; past it, new keys are dropped.
const maxPending = 4096

type key struct {
	hour time.Time
	kind Kind
	name string
}

var (
	mu      sync.Mutex
	pending = map[key]int64{}
	// now is the clock counts are bucketed by; tests replace it.
	now = time.Now
	// pruned is when Flush last deleted old hours.
	pruned time.Time
)

// Add counts one error of kind.
func Add(kind Kind) { add(kind, "") }

// AddJob counts one error line the background job named job logged.
func AddJob(job string) { add(JobError, job) }

func add(kind Kind, name string) {
	k := key{hour: now().UTC().Truncate(time.Hour), kind: kind, name: name}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := pending[k]; ok || len(pending) < maxPending {
		pending[k]++
	}
}

// Flush adds the counts held in memory to sqlDB's error_counts and, at
// most once an hour, deletes the hours older than Keep. Counts it could
// not write are kept for the next Flush.
func Flush(ctx context.Context, sqlDB *sql.DB) error {
	mu.Lock()
	take := pending
	pending = map[key]int64{}
	prune := now().Sub(pruned) >= time.Hour
	mu.Unlock()
	q := db.New(sqlDB)
	var first error
	for k, n := range take {
		err := q.AddErrorCount(ctx, db.AddErrorCountParams{Hour: k.hour, Kind: string(k.kind), Name: k.name, N: n})
		if err == nil {
			delete(take, k)
			continue
		}
		if first == nil {
			first = err
		}
	}
	if len(take) > 0 {
		mu.Lock()
		for k, n := range take {
			if _, ok := pending[k]; ok || len(pending) < maxPending {
				pending[k] += n
			}
		}
		mu.Unlock()
	}
	if first != nil {
		return first
	}
	if prune {
		if _, err := q.DeleteErrorCountsBefore(ctx, now().UTC().Add(-Keep)); err != nil {
			return err
		}
		mu.Lock()
		pruned = now()
		mu.Unlock()
	}
	return nil
}

// Window is the start of the hours the usage ping reads as the last 24
// hours: the current hour and the 24 before it, so between 24 and 25
// hours.
func Window(t time.Time) time.Time {
	return t.UTC().Truncate(time.Hour).Add(-24 * time.Hour)
}

// SetClock replaces the clock counts are bucketed by, for a test, and
// returns a func that restores it. It also clears the counts in memory.
func SetClock(clock func() time.Time) (restore func()) {
	mu.Lock()
	old := now
	now, pending, pruned = clock, map[key]int64{}, time.Time{}
	mu.Unlock()
	return func() {
		mu.Lock()
		now, pending, pruned = old, map[key]int64{}, time.Time{}
		mu.Unlock()
	}
}
