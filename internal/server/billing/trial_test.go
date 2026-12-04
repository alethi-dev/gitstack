package billing

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
)

// fakeTrials is a TrialSource whose starts are set per namespace; a
// namespace with none starts at the now it is first asked with.
type fakeTrials struct {
	starts map[string]time.Time
	err    error
}

func (f *fakeTrials) StartTrial(_ context.Context, ns string, now time.Time) (time.Time, error) {
	if f.err != nil {
		return time.Time{}, f.err
	}
	if t, ok := f.starts[ns]; ok {
		return t, nil
	}
	f.starts[ns] = now
	return now, nil
}

func (f *fakeTrials) TrialStart(_ context.Context, ns string) (time.Time, bool, error) {
	if f.err != nil {
		return time.Time{}, false, f.err
	}
	t, ok := f.starts[ns]
	return t, ok, nil
}

func TestPrivateRepoReadOnlyReason(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	ended := now.Add(-TrialLength - time.Hour)
	cases := []struct {
		name    string
		tier    plans.Tier
		start   *time.Time
		trialEr error
		tierErr error
		want    bool
	}{
		{name: "first check starts the clock", tier: plans.TierFree},
		{name: "inside the trial", tier: plans.TierFree, start: ptr(now.Add(-TrialLength + time.Minute))},
		{name: "trial ended on free", tier: plans.TierFree, start: &ended, want: true},
		{name: "exactly at the end", tier: plans.TierFree, start: ptr(now.Add(-TrialLength)), want: true},
		{name: "pro is never held", tier: plans.TierPro, start: &ended},
		{name: "enterprise is never held", tier: plans.TierMax, start: &ended},
		{name: "unreadable clock fails open", tier: plans.TierFree, start: &ended, trialEr: errors.New("db down")},
		{name: "unreadable plan fails open", tier: plans.TierFree, start: &ended, tierErr: errors.New("db down")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			trials := &fakeTrials{starts: map[string]time.Time{}, err: tc.trialEr}
			if tc.start != nil {
				trials.starts["acme"] = *tc.start
			}
			s := &fakeState{tiers: map[string]plans.Tier{"acme": tc.tier}, err: tc.tierErr}
			r := NewResolver(s, true).WithTrials(trials, trialOn)
			reason := r.PrivateRepoReadOnlyReason(context.Background(), "acme", fakeUsage{}, now)
			if got := reason != nil; got != tc.want {
				t.Fatalf("read-only = %v (%+v); want %v", got, reason, tc.want)
			}
			if tc.want && (!reason.Trial() || reason.Namespace != "acme" || !reason.TrialEnded.Equal(tc.start.Add(TrialLength))) {
				t.Errorf("reason = %+v; want the acme trial ending %v", reason, tc.start.Add(TrialLength))
			}
			if tc.start == nil && tc.trialEr == nil && !trials.starts["acme"].Equal(now) {
				t.Errorf("clock start = %v; want it started at %v", trials.starts["acme"], now)
			}
		})
	}
}

// A namespace over its storage pool reads as frozen, not as a trial: the
// namespace's reason comes first.
func TestPrivateRepoReadOnlyReasonStorageFirst(t *testing.T) {
	now := time.Now()
	trials := &fakeTrials{starts: map[string]time.Time{"acme": now.Add(-30 * 24 * time.Hour)}}
	r := NewResolver(&fakeState{}, true).WithTrials(trials, trialOn)
	usage := fakeUsage{storage: map[string]int64{"acme": plans.For(plans.TierFree).MaxStorageBytes + 1}}
	if reason := r.PrivateRepoReadOnlyReason(context.Background(), "acme", usage, now); reason == nil || reason.Limit != LimitStorage {
		t.Fatalf("reason = %+v; want the storage reason", reason)
	}
}

// A resolver with no trial clock (a self-host's) never holds a repo to it.
func TestPrivateRepoReadOnlyReasonNoTrials(t *testing.T) {
	r := NewResolver(&fakeState{}, true)
	if reason := r.PrivateRepoReadOnlyReason(context.Background(), "acme", fakeUsage{}, time.Now()); reason != nil {
		t.Fatalf("reason = %+v; want writable", reason)
	}
}

func TestTrialWording(t *testing.T) {
	r := &ReadOnlyReason{Limit: LimitTrial, Namespace: "acme", TrialEnded: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)}
	if got, want := r.TrialSentence(), "the 14-day trial of private repos in acme ended on November 25, 2026, so this repo is read-only"; got != want {
		t.Errorf("TrialSentence = %q; want %q", got, want)
	}
	if got, want := r.TrialRemedy("https://gitstack.sh/"), "buy a plan at https://gitstack.sh/buy?ns=acme&reason=private_trial, or make the repo public"; got != want {
		t.Errorf("TrialRemedy = %q; want %q", got, want)
	}
	// gs push's plan-readonly match must not catch the trial.
	if strings.Contains(r.TrialSentence(), "over its plan ") {
		t.Error("the trial sentence matches gs push's storage diagnosis")
	}
	var none *ReadOnlyReason
	if none.Trial() {
		t.Error("nil reason reads as a trial")
	}
}

// TrialEndedReason without start reads the clock and never starts one.
func TestTrialEndedReasonWithoutStart(t *testing.T) {
	now := time.Now()
	trials := &fakeTrials{starts: map[string]time.Time{}}
	r := NewResolver(&fakeState{}, true).WithTrials(trials, trialOn)
	if reason := r.TrialEndedReason(context.Background(), "acme", now, false); reason != nil {
		t.Fatalf("reason = %+v; want none with no clock", reason)
	}
	if _, ok := trials.starts["acme"]; ok {
		t.Fatal("a look started the clock")
	}
	trials.starts["acme"] = now.Add(-TrialLength - time.Minute)
	if reason := r.TrialEndedReason(context.Background(), "acme", now, false); !reason.Trial() {
		t.Fatalf("reason = %+v; want the ended trial", reason)
	}
}

func TestTrialEnding(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		left time.Duration
		tier plans.Tier
		want bool
	}{
		{name: "six days left", left: 6 * 24 * time.Hour, tier: plans.TierFree},
		{name: "five days left", left: TrialWarning, tier: plans.TierFree, want: true},
		{name: "an hour left", left: time.Hour, tier: plans.TierFree, want: true},
		{name: "ended", left: -time.Hour, tier: plans.TierFree},
		{name: "pro", left: time.Hour, tier: plans.TierPro},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			trials := &fakeTrials{starts: map[string]time.Time{"acme": now.Add(tc.left - TrialLength)}}
			r := NewResolver(&fakeState{tiers: map[string]plans.Tier{"acme": tc.tier}}, true).WithTrials(trials, trialOn)
			if _, ok := r.TrialEnding(context.Background(), "acme", now); ok != tc.want {
				t.Errorf("ending = %v; want %v", ok, tc.want)
			}
		})
	}
}

func TestTrialWarningSentence(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		ends time.Time
		want string
	}{
		{time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC), "The trial of private repos in acme ends on November 25, 2026, in 3 days."},
		{time.Date(2026, 11, 23, 23, 0, 0, 0, time.UTC), "The trial of private repos in acme ends on November 23, 2026, in 1 day."},
		{time.Date(2026, 11, 22, 18, 0, 0, 0, time.UTC), "The trial of private repos in acme ends today, November 22, 2026."},
	} {
		if got := TrialWarningSentence("acme", tc.ends, now); got != tc.want {
			t.Errorf("TrialWarningSentence(%v) = %q; want %q", tc.ends, got, tc.want)
		}
	}
	r := &ReadOnlyReason{Limit: LimitTrial, Namespace: "acme", TrialEnded: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)}
	if got, want := r.TrialCreateRefusal("https://gitstack.sh", "create the repo public"), "the 14-day trial of private repos in acme ended on November 25, 2026; buy a plan at https://gitstack.sh/buy?ns=acme&reason=private_trial, or create the repo public"; got != want {
		t.Errorf("TrialCreateRefusal = %q; want %q", got, want)
	}
}

func ptr[T any](v T) *T { return &v }

// trialOn is the trial switch turned on (settings.PrivateTrial).
func trialOn() bool { return true }

// The admin's switch (settings.PrivateTrial) decides at every check: off,
// no clock starts and nothing is held or warned; on, an ended trial holds
// the repo; off again, it is writable at once.
func TestTrialSwitch(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	on := false
	trials := &fakeTrials{starts: map[string]time.Time{}}
	r := NewResolver(&fakeState{tiers: map[string]plans.Tier{"acme": plans.TierFree, "new": plans.TierFree}}, true).
		WithTrials(trials, func() bool { return on })
	ctx := context.Background()

	// Off: nothing starts a clock, nothing is held, nothing warns.
	if reason := r.PrivateRepoReadOnlyReason(ctx, "new", fakeUsage{}, now); reason != nil {
		t.Fatalf("off: reason = %+v; want writable", reason)
	}
	if reason := r.TrialEndedReason(ctx, "new", now, true); reason != nil {
		t.Fatalf("off: TrialEndedReason = %+v; want none", reason)
	}
	if _, ok := r.TrialEnding(ctx, "new", now); ok {
		t.Fatal("off: TrialEnding warns")
	}
	if _, started := trials.starts["new"]; started {
		t.Fatal("off: a check started the clock")
	}

	// On: the first check starts the clock; an ended one holds the repo.
	on = true
	if reason := r.PrivateRepoReadOnlyReason(ctx, "new", fakeUsage{}, now); reason != nil {
		t.Fatalf("on: a new namespace is held: %+v", reason)
	}
	if got := trials.starts["new"]; !got.Equal(now) {
		t.Fatalf("on: clock start = %v; want %v", got, now)
	}
	trials.starts["acme"] = now.Add(-TrialLength - time.Hour)
	if reason := r.PrivateRepoReadOnlyReason(ctx, "acme", fakeUsage{}, now); !reason.Trial() {
		t.Fatalf("on: ended trial reason = %+v; want the trial", reason)
	}

	// Off again: the ended trial no longer holds anything.
	on = false
	if reason := r.PrivateRepoReadOnlyReason(ctx, "acme", fakeUsage{}, now); reason != nil {
		t.Fatalf("off again: reason = %+v; want writable", reason)
	}
}
