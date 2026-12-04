package usageping

import (
	"context"
	"database/sql"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// CheckEvery is how often the job looks whether a ping is due.
const CheckEvery = 10 * time.Minute

// Enabled reports whether v, the usage ping setting's value, turns the
// ping on.
func Enabled(v string) bool {
	v = strings.TrimSpace(v)
	return strings.EqualFold(v, "on") || strings.EqualFold(v, "true")
}

// Options configures New.
type Options struct {
	// URL is the collector; "" is DefaultURL.
	URL string
	// On reports whether the admin has the ping on, as the database
	// holds it now (settings.Store.Current), so a change on any server
	// reaches the one that sends.
	On func(context.Context) (bool, error)
	// Source is where the payload's values come from.
	Source Source
	// Client sends the ping; nil is http.DefaultClient.
	Client *http.Client
}

// Pinger sends the usage ping once a day, at a random time of day, while
// the admin has it on.
//
// The schedule is the usage_ping row's next_at. A pass that finds it due
// claims it by moving it to a random time in the next day (UTC), and only
// the pass whose claim moved it sends. So however many servers run the
// job, and however often they restart, one ping goes out a day, and a ping
// that failed is not tried again before the next day's. The first ping
// after the admin turns it on comes at a random time in the next 24 hours.
type Pinger struct {
	db     *sql.DB
	opts   Options
	now    func() time.Time
	jitter func() time.Duration
}

// New is a pinger over the app database sqlDB.
func New(sqlDB *sql.DB, opts Options) *Pinger {
	if opts.URL == "" {
		opts.URL = DefaultURL
	}
	return &Pinger{db: sqlDB, opts: opts, now: time.Now, jitter: randomTimeOfDay}
}

// randomTimeOfDay is a random offset in [0, 24h).
func randomTimeOfDay() time.Duration {
	return rand.N(24 * time.Hour)
}

// URL is where the ping goes.
func (p *Pinger) URL() string { return p.opts.URL }

// Start runs the pinger as a cluster job until ctx is done: every
// CheckEvery, and at start.
func (p *Pinger) Start(ctx context.Context, runner jobs.Runner) {
	runner.Start(ctx, jobs.Job{
		Name:      "usage-ping",
		Scope:     jobs.Cluster,
		Interval:  CheckEvery,
		Immediate: true,
		Run:       func(ctx context.Context) { p.Pass(ctx) },
	})
}

// Pass sends the ping if the admin has it on and it is due, and reports
// whether the collector took it. Safe to run on two servers at once: only
// the pass that claims the due ping sends it.
func (p *Pinger) Pass(ctx context.Context) bool {
	on, err := p.opts.On(ctx)
	if err != nil {
		log.WarnContext(ctx, "usage ping: read the setting", "err", err)
		return false
	}
	if !on {
		return false
	}
	q := db.New(p.db)
	now := p.now().UTC()
	if err := q.SeedUsagePing(ctx, now.Add(p.jitter())); err != nil {
		log.WarnContext(ctx, "usage ping: schedule the first ping", "err", err)
		return false
	}
	tomorrow := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	claimed, err := q.ClaimUsagePing(ctx, db.ClaimUsagePingParams{Now: now, Next: tomorrow.Add(p.jitter())})
	if err != nil {
		log.WarnContext(ctx, "usage ping: claim the due ping", "err", err)
		return false
	}
	if claimed == 0 {
		return false
	}
	payload, err := Build(ctx, p.opts.Source)
	if err != nil {
		log.WarnContext(ctx, "usage ping: not sent, the next is tomorrow's", "err", err)
		return false
	}
	if err := Send(ctx, p.opts.Client, p.opts.URL, payload); err != nil {
		log.WarnContext(ctx, "usage ping: not sent, the next is tomorrow's", "url", p.opts.URL, "err", err)
		return false
	}
	log.InfoContext(ctx, "usage ping sent", "url", p.opts.URL, "users", payload.Users, "repos", payload.Repos)
	return true
}

// SetClock replaces the pinger's clock and its random time of day, for
// tests that move time.
func (p *Pinger) SetClock(now func() time.Time, jitter func() time.Duration) {
	p.now, p.jitter = now, jitter
}
