// Package activity keeps the daily rollup behind the profile contribution
// chart (docs/design/2026-10-12-contribution-chart.md): per user, local day
// and repo, how many pushes, lands and approvals the user made there.
//
// Every write is one upsert, made on the app side after the push,
// land or approval it counts has succeeded. The Record methods log and
// swallow their errors: the chart must never be why a push, land or
// approval fails.
package activity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	// The users' zones come from their browsers and must load even on a
	// host image without the system zoneinfo database.
	_ "time/tzdata"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// DeepStackReviews is how many of one author's reviews a single land must
// carry to count as a deep stack.
const DeepStackReviews = 6

// zoneTTL bounds how long a cached zone is trusted. This process drops an
// entry when it changes the zone; the expiry catches a change another
// instance made.
const zoneTTL = 10 * time.Minute

// ErrUnknownUser reports a user with no users row. Activity is recorded
// only for real users, so the Record methods skip such an actor.
var ErrUnknownUser = errors.New("activity: unknown user")

// Counts are one row's (or one event's) counters.
type Counts struct {
	Pushes     int
	Lands      int
	Approvals  int
	Stacks     int
	DeepStacks int
}

func (c Counts) zero() bool {
	return c == Counts{}
}

// Recorder writes and reads the rollup and caches each user's time zone.
// A nil *Recorder records nothing. Safe for concurrent use. One instance is
// shared by the hook and HTTP nodes, so a zone change invalidates the cache
// every writer reads.
type Recorder struct {
	q       *db.Queries // reads (read pool)
	qw      *db.Queries // writes (write pool)
	writeDB *sql.DB     // the write pool, for transactions
	now     func() time.Time
	// zones caches the users table's chart settings for this process.
	// It stays in memory on every server: a miss reads the table, and a
	// change on another server shows here once the entry expires
	// (zoneTTL), so sharing it would only add a round trip to a cache.
	zones *ttlstore.Memory[zoneEntry]
	// later counts the writes Later is running.
	later sync.WaitGroup
}

// laterTimeout bounds a write Later runs.
const laterTimeout = 30 * time.Second

// Later runs record (a RecordPush or RecordLand) after its caller answers:
// on its own goroutine, under a context of its own, so the request that
// counted the push or land neither waits for the write nor counts its
// queries. A crash before it runs loses that count, which the chart
// accepts: it is a display rollup, and the backfill rebuilds it. Nothing
// on a nil Recorder.
func (r *Recorder) Later(record func(ctx context.Context)) {
	if r == nil {
		return
	}
	r.later.Add(1)
	go func() {
		defer r.later.Done()
		ctx, cancel := context.WithTimeout(context.Background(), laterTimeout)
		defer cancel()
		// A panic here must not take the process down: it is logged, as
		// a background job's is.
		defer func() {
			if p := recover(); p != nil {
				errcount.Add(errcount.Panic)
				log.ErrorContext(ctx, "activity: a later write panicked", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			}
		}()
		record(ctx)
	}()
}

// Wait waits for the writes Later started, for a test that reads them
// back.
func (r *Recorder) Wait() {
	if r != nil {
		r.later.Wait()
	}
}

// zoneEntry is a user's cached chart settings: their zone and the mode
// their chart opens on.
type zoneEntry struct {
	name string
	loc  *time.Location
	mode string
}

// zoneCacheMax bounds the zone cache; past it the oldest entry goes.
const zoneCacheMax = 10000

// New returns a Recorder reading through readDB and writing through
// writeDB (the same handle for both is fine).
func New(readDB, writeDB *sql.DB) *Recorder {
	return newRecorder(readDB, writeDB, time.Now)
}

func newRecorder(readDB, writeDB *sql.DB, now func() time.Time) *Recorder {
	return &Recorder{
		q: db.New(readDB), qw: db.New(writeDB), writeDB: writeDB, now: now,
		zones: ttlstore.NewMemory(now, ttlstore.Options[zoneEntry]{MaxKeys: zoneCacheMax, EvictOldest: true}),
	}
}

// Add adds c to user's row for the local day of at in repoID. A user with
// no users row is ErrUnknownUser and writes nothing.
func (r *Recorder) Add(ctx context.Context, userULID, repoID string, at time.Time, c Counts) error {
	if r == nil || userULID == "" || repoID == "" || c.zero() {
		return nil
	}
	_, loc, err := r.Zone(ctx, userULID)
	if err != nil {
		return err
	}
	return r.qw.AddUserActivity(ctx, db.AddUserActivityParams{
		UserULID:   userULID,
		Day:        DateOf(at.In(loc)).String(),
		RepoID:     repoID,
		Pushes:     int64(c.Pushes),
		Lands:      int64(c.Lands),
		Approvals:  int64(c.Approvals),
		Stacks:     int64(c.Stacks),
		DeepStacks: int64(c.DeepStacks),
	})
}

// RecordPush counts one accepted push by pusher to repoID.
func (r *Recorder) RecordPush(ctx context.Context, pusherULID, repoID string, at time.Time) {
	r.record(ctx, "push", pusherULID, repoID, at, Counts{Pushes: 1})
}

// RecordApprovals counts n LGTMs approver gave in repoID.
func (r *Recorder) RecordApprovals(ctx context.Context, approverULID, repoID string, at time.Time, n int) {
	r.record(ctx, "approval", approverULID, repoID, at, Counts{Approvals: n})
}

// RecordLand counts one land operation in repoID. authors holds the author
// of each landed review, one entry per review. Each author is credited
// with their reviews, one stack, and a deep stack when they landed
// DeepStackReviews or more.
func (r *Recorder) RecordLand(ctx context.Context, repoID string, at time.Time, authors []string) {
	if r == nil {
		return
	}
	for author, n := range LandCounts(authors) {
		r.record(ctx, "land", author, repoID, at, n)
	}
}

// LandCounts groups one land's review authors (one entry per landed
// review) into each author's counts.
func LandCounts(authors []string) map[string]Counts {
	per := map[string]int{}
	for _, a := range authors {
		if a != "" {
			per[a]++
		}
	}
	out := make(map[string]Counts, len(per))
	for a, n := range per {
		c := Counts{Lands: n, Stacks: 1}
		if n >= DeepStackReviews {
			c.DeepStacks = 1
		}
		out[a] = c
	}
	return out
}

func (r *Recorder) record(ctx context.Context, kind, userULID, repoID string, at time.Time, c Counts) {
	if r == nil {
		return
	}
	err := r.Add(ctx, userULID, repoID, at, c)
	if err == nil || errors.Is(err, ErrUnknownUser) {
		return
	}
	log.WarnContext(ctx, "record activity", "kind", kind, "user", userULID, "repo", repoID, "err", err)
}

// Zone returns user's stored IANA zone ("" when unknown) and its location
// (UTC when unknown), from the cache when fresh.
func (r *Recorder) Zone(ctx context.Context, userULID string) (string, *time.Location, error) {
	e, err := r.prefs(ctx, userULID)
	return e.name, e.loc, err
}

// ChartMode is the mode user's chart opens on for every viewer: ModeActivity
// unless they chose ModeCommits. From the cache when fresh.
func (r *Recorder) ChartMode(ctx context.Context, userULID string) (string, error) {
	e, err := r.prefs(ctx, userULID)
	return e.mode, err
}

// prefs returns user's cached chart settings, reading them when stale.
func (r *Recorder) prefs(ctx context.Context, userULID string) (zoneEntry, error) {
	// A Memory store never fails, so its errors are not checked here.
	if e, ok, _ := r.zones.Get(ctx, userULID); ok {
		return e, nil
	}
	row, err := r.q.GetUserChartPrefs(ctx, userULID)
	if errors.Is(err, sql.ErrNoRows) {
		return zoneEntry{}, ErrUnknownUser
	}
	if err != nil {
		return zoneEntry{}, err
	}
	e := zoneEntry{name: row.TimeZone, mode: ModeActivity}
	if row.ChartMode == ModeCommits {
		e.mode = ModeCommits
	}
	e.loc, err = LoadZone(e.name)
	if err != nil {
		// Only valid names are ever stored; read a bad one as unknown.
		e.name, e.loc = "", time.UTC
	}
	// EvictOldest never refuses a write.
	_ = r.zones.Put(ctx, userULID, e, r.now().Add(zoneTTL))
	return e, nil
}

// The modes a chart opens on: Activity (pushes, lands, approvals) or
// Commits.
const (
	ModeActivity = "activity"
	ModeCommits  = "commits"
)

// ErrInvalidMode refuses a chart mode that is neither.
var ErrInvalidMode = errors.New("activity: not a chart mode")

// SetChartMode stores the mode user's chart opens on and refreshes the
// cache.
func (r *Recorder) SetChartMode(ctx context.Context, userULID, mode string) error {
	if r == nil {
		return nil
	}
	if mode != ModeActivity && mode != ModeCommits {
		return ErrInvalidMode
	}
	n, err := r.qw.SetUserChartMode(ctx, db.SetUserChartModeParams{ChartMode: mode, ULID: userULID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrUnknownUser
	}
	_, _, _ = r.zones.Take(ctx, userULID)
	return nil
}

// TimeZoneURL is the endpoint (httpapi's handleMeTimeZone) the chart posts
// its owner's browser time zone to when it differs from the stored one.
const TimeZoneURL = "/api/v1/me/time-zone"

// ErrInvalidZone refuses a time zone that is not an IANA name.
var ErrInvalidZone = errors.New("activity: not an IANA time zone")

// SetTimeZone stores user's IANA time zone and refreshes the cache, so the
// next event this process records lands on the new zone's day. Rows
// already written keep their days. "" and "Local" are refused, as is any
// name time.LoadLocation does not know.
func (r *Recorder) SetTimeZone(ctx context.Context, userULID, name string) error {
	if r == nil {
		return nil
	}
	if name == "" || name == "Local" || len(name) > 64 {
		return ErrInvalidZone
	}
	if _, err := time.LoadLocation(name); err != nil {
		return ErrInvalidZone
	}
	n, err := r.qw.SetUserTimeZone(ctx, db.SetUserTimeZoneParams{TimeZone: name, ULID: userULID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrUnknownUser
	}
	// The next read refreshes the whole entry.
	_, _, _ = r.zones.Take(ctx, userULID)
	return nil
}

// LoadZone resolves a stored zone name: "" is UTC.
func LoadZone(name string) (*time.Location, error) {
	if name == "" {
		return time.UTC, nil
	}
	return time.LoadLocation(name)
}

// Row is one (day, repo) row of a user's rollup.
type Row = db.ListUserActivitySinceRow

// Days returns user's rows for days on or after since, in day order: one
// primary-key range read.
func (r *Recorder) Days(ctx context.Context, userULID string, since Date) ([]Row, error) {
	if r == nil {
		return nil, nil
	}
	return r.q.ListUserActivitySince(ctx, db.ListUserActivitySinceParams{UserULID: userULID, Day: since.String()})
}
