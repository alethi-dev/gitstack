package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// The hosted trial of private repos (docs/design/2026-10-31-open-source.md,
// "Pricing"). A namespace may push to its private repos for TrialLength from
// the first time one of them is checked; after that, on the free plan, they
// are read-only until the namespace pays or makes them public. Public repos
// are never part of it. The clock is ours: Stripe's trialing status is a
// paid subscription's, and a trial here needs no card.

// TrialLength is how long a namespace's private repos stay writable on the
// free plan.
const TrialLength = 14 * 24 * time.Hour

// TrialWarning is how long before the end the repo page warns.
const TrialWarning = 5 * 24 * time.Hour

// TrialSource keeps each namespace's trial start. Implemented by *Store.
type TrialSource interface {
	// StartTrial is ns's trial start, recording now as it when ns has none.
	StartTrial(ctx context.Context, ns string, now time.Time) (time.Time, error)
	// TrialStart is ns's trial start; ok is false when it has none.
	TrialStart(ctx context.Context, ns string) (start time.Time, ok bool, err error)
}

// StartTrial implements TrialSource over the private_trials table.
func (s *Store) StartTrial(ctx context.Context, ns string, now time.Time) (time.Time, error) {
	raw, err := s.q.StartPrivateTrial(ctx, db.StartPrivateTrialParams{Namespace: ns, StartedAt: formatTime(now)})
	if err != nil {
		return time.Time{}, fmt.Errorf("start trial for %s: %w", ns, err)
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("trial start for %s: %w", ns, err)
	}
	return t, nil
}

// TrialStart implements TrialSource over the private_trials table.
func (s *Store) TrialStart(ctx context.Context, ns string) (time.Time, bool, error) {
	raw, err := s.q.GetPrivateTrial(ctx, ns)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read trial for %s: %w", ns, err)
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("trial start for %s: %w", ns, err)
	}
	return t, true, nil
}

// WithTrials returns a copy of r that checks private repos against the
// trial clock in t while on reports true. on is the admin's switch
// (settings.PrivateTrial, off until an admin turns it on), read on every
// check, so turning it on or off takes effect at once: while it is off no
// clock starts and nothing is refused, warned or read-only, and turning it
// on starts each namespace's clock at its next check.
func (r *Resolver) WithTrials(t TrialSource, on func() bool) *Resolver {
	c := *r
	c.trials, c.trialOn = t, on
	return &c
}

// PrivateRepoReadOnlyReason is why a private repo in ns is read-only at
// now: the namespace's own reason (ReadOnlyReason) first, then an ended
// trial on the free plan (TrialEndedReason, starting the clock). Nil means
// writable. Callers ask it only for a private repo on the hosted service;
// a public repo, or a self-host, asks ReadOnlyReason alone.
func (r *Resolver) PrivateRepoReadOnlyReason(ctx context.Context, ns string, u UsageSource, now time.Time) *ReadOnlyReason {
	if reason := r.ReadOnlyReason(ctx, ns, u); reason != nil {
		return reason
	}
	return r.TrialEndedReason(ctx, ns, now, true)
}

// TrialEndedReason is the reason ns's private repos are held at now: its
// trial ended and it is on the free plan. Nil otherwise. With start, a
// namespace with no clock starts one at now, whatever the plan, so a paid
// namespace that lapses after the trial would have ended is held to it at
// once rather than handed a fresh one; without it (a listing that only
// looks), no clock means no trial yet.
//
// Every failure fails open, as ReadOnlyReason does: an unreadable plan or
// clock never stops a write.
func (r *Resolver) TrialEndedReason(ctx context.Context, ns string, now time.Time, start bool) *ReadOnlyReason {
	ends, ok := r.trialEnds(ctx, ns, now, start)
	if !ok || now.Before(ends) || !r.onFree(ctx, ns) {
		return nil
	}
	return &ReadOnlyReason{Limit: LimitTrial, Namespace: ns, TrialEnded: ends}
}

// TrialEnding is when ns's trial ends, when that is less than TrialWarning
// after now and ns is on the free plan: the window the repo page warns in.
// ok is false outside it, after the end, and on any failure. It starts the
// clock, as the repo page of a private repo is one of its checks.
func (r *Resolver) TrialEnding(ctx context.Context, ns string, now time.Time) (time.Time, bool) {
	ends, ok := r.trialEnds(ctx, ns, now, true)
	if !ok || !now.Before(ends) || ends.Sub(now) > TrialWarning {
		return time.Time{}, false
	}
	if !r.onFree(ctx, ns) {
		return time.Time{}, false
	}
	return ends, true
}

// trialEnds is when ns's trial ends; ok is false with no clock wired, the
// trial switched off, no clock yet (without start) or one that could not
// be read. Every trial check goes through it, so the switch is read here
// alone.
func (r *Resolver) trialEnds(ctx context.Context, ns string, now time.Time, start bool) (time.Time, bool) {
	if r.trials == nil || r.trialOn == nil || !r.trialOn() {
		return time.Time{}, false
	}
	var (
		started time.Time
		ok      = true
		err     error
	)
	if start {
		started, err = r.trials.StartTrial(ctx, ns, now)
	} else {
		started, ok, err = r.trials.TrialStart(ctx, ns)
	}
	if err != nil {
		log.WarnContext(ctx, "billing: trial clock unreadable; trial check fails open", "ns", ns, "err", err)
		return time.Time{}, false
	}
	return started.Add(TrialLength), ok
}

// onFree reports whether ns's plan is known to be free; an unreadable plan
// is not.
func (r *Resolver) onFree(ctx context.Context, ns string) bool {
	eff := r.Effective(ctx, ns)
	return !eff.TierUnknown && eff.Tier == plans.TierFree
}

// Trial reports whether r is an ended trial rather than a frozen
// namespace. Nil-receiver safe.
func (r *ReadOnlyReason) Trial() bool { return r != nil && r.Limit == LimitTrial }

// TrialSentence states an ended trial, without a trailing period, for
// every surface that refuses a write to the repo: the transport 403, the
// pre-receive rejection, the land and commit refusals and the console
// banner. One wording, so the CLI and the console cannot drift.
func (r *ReadOnlyReason) TrialSentence() string {
	return fmt.Sprintf("the %d-day trial of private repos in %s ended on %s, so this repo is read-only",
		int(TrialLength/(24*time.Hour)), r.Namespace, r.TrialEnded.UTC().Format("January 2, 2006"))
}

// TrialCreateRefusal is the refusal for a new private repo, or a public
// one turned private, in a namespace whose trial ended: the trial's end,
// then what lifts it, with the /buy link absolute under base. keep is the
// alternative the caller offers: "create the repo public" or "keep the
// repo public".
func (r *ReadOnlyReason) TrialCreateRefusal(base, keep string) string {
	return fmt.Sprintf("the %d-day trial of private repos in %s ended on %s; buy a plan at %s%s, or %s",
		int(TrialLength/(24*time.Hour)), r.Namespace, r.TrialEnded.UTC().Format("January 2, 2006"),
		strings.TrimSuffix(base, "/"), r.TrialUpgradePath(), keep)
}

// TrialWarningSentence is the repo page's warning that ns's trial ends at
// ends, counted in calendar days (UTC) from now: "in 3 days", "in 1 day",
// or "today" on the last day.
func TrialWarningSentence(ns string, ends, now time.Time) string {
	date := ends.UTC().Format("January 2, 2006")
	e, n := ends.UTC(), now.UTC()
	days := int(time.Date(e.Year(), e.Month(), e.Day(), 0, 0, 0, 0, time.UTC).Sub(time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)) / (24 * time.Hour))
	switch {
	case days <= 0:
		return fmt.Sprintf("The trial of private repos in %s ends today, %s.", ns, date)
	case days == 1:
		return fmt.Sprintf("The trial of private repos in %s ends on %s, in 1 day.", ns, date)
	default:
		return fmt.Sprintf("The trial of private repos in %s ends on %s, in %d days.", ns, date, days)
	}
}

// TrialUpgradePath is where an ended trial is lifted: the /buy page for
// the namespace, relative to the server.
func (r *ReadOnlyReason) TrialUpgradePath() string {
	return plans.UpgradeURL(r.Namespace, plans.FeaturePrivateTrial)
}

// TrialRemedy is the remedy clause that follows TrialSentence, with the
// /buy link made absolute under base (the server's public URL).
func (r *ReadOnlyReason) TrialRemedy(base string) string {
	return "buy a plan at " + strings.TrimSuffix(base, "/") + r.TrialUpgradePath() + ", or make the repo public"
}
