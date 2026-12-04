package autorevert

import (
	"strings"
	"testing"
	"time"

	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func judged(runs ...CheckRun) Judgement {
	j := Judgement{Checks: map[string]CheckRun{}}
	for _, r := range runs {
		j.Checks[r.Name] = r
	}
	return j
}

func judgedComplete(verdict Verdict, runs ...CheckRun) Judgement {
	j := judged(runs...)
	j.Verdict, j.Complete = verdict, true
	for _, r := range runs {
		switch r.Result {
		case Fail:
			j.Failing = append(j.Failing, r)
		case Running:
			j.Complete = false
		case Cancelled:
			j.NoResult = append(j.NoResult, r)
		}
	}
	return j
}

// judgedSetup is a finished judgement whose checks failed in setup.
func judgedSetup(runs ...CheckRun) Judgement {
	j := judgedComplete(VerdictNoResult, runs...)
	j.Setup = append(j.Setup, runs...)
	j.NoResult = append(j.NoResult, runs...)
	return j
}

func TestJudgeRetryBeforeAsking(t *testing.T) {
	for _, tt := range []struct {
		name  string
		now   Judgement
		since time.Duration
		want  retryVerdict
	}{
		{"runs still going: wait, GitHub re-runs only a finished run", judgedComplete(VerdictRed, CheckRun{Name: "build", Result: Fail, GitHubID: 1}, CheckRun{Name: "test", Result: Running, GitHubID: 2}), time.Minute, retryWait},
		{"finished and red: ask", judgedComplete(VerdictRed, CheckRun{Name: "build", Result: Fail, GitHubID: 1}, CheckRun{Name: "test", Result: Pass, GitHubID: 2}), time.Minute, retryAsk},
		{"green by itself (re-run by hand): a flake", judgedComplete(VerdictGreen, CheckRun{Name: "build", Result: Pass, GitHubID: 3}), time.Minute, retryPassed},
		{"never finishing", judgedComplete(VerdictRed, CheckRun{Name: "build", Result: Fail, GitHubID: 1}, CheckRun{Name: "test", Result: Running, GitHubID: 2}), CITimeout + time.Second, retryTimedOut},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got, _ := judgeRetry(false, nil, tt.now, tt.since, retryCounts{}); got != tt.want {
				t.Fatalf("judgeRetry = %v; want %v", got, tt.want)
			}
		})
	}
}

func TestJudgeRetryAfterAsking(t *testing.T) {
	failing := []CheckRun{{Name: "build", Result: Fail, GitHubID: 10}, {Name: "lint", Result: Fail, GitHubID: 11}}
	for _, tt := range []struct {
		name  string
		now   Judgement
		since time.Duration
		want  retryVerdict
		more  string
	}{
		{"the original failures still stand", judgedComplete(VerdictRed, failing...), time.Minute, retryWait, ""},
		{"the re-run is still going", judgedComplete(VerdictPending, CheckRun{Name: "build", Result: Running, GitHubID: 20}, CheckRun{Name: "lint", Result: Running, GitHubID: 21}), time.Minute, retryWait, ""},
		{"one passed, one still going", judgedComplete(VerdictPending, CheckRun{Name: "build", Result: Pass, GitHubID: 20}, CheckRun{Name: "lint", Result: Running, GitHubID: 21}), time.Minute, retryWait, ""},
		{"every re-run passed and the top is green: a flake", judgedComplete(VerdictGreen, CheckRun{Name: "build", Result: Pass, GitHubID: 20}, CheckRun{Name: "lint", Result: Pass, GitHubID: 21}), time.Minute, retryPassed, ""},
		{"one re-run failed confirms it at once", judgedComplete(VerdictRed, CheckRun{Name: "build", Result: Fail, GitHubID: 20}, CheckRun{Name: "lint", Result: Running, GitHubID: 21}), time.Minute, retryFailed, ""},
		// Finding 3: a check that failed only in the original run (it had
		// not reported when the re-run was asked) is no flake.
		{"re-runs passed but another original failure stands", judgedComplete(VerdictRed,
			CheckRun{Name: "build", Result: Pass, GitHubID: 20}, CheckRun{Name: "lint", Result: Pass, GitHubID: 21},
			CheckRun{Name: "test", Result: Fail, GitHubID: 12}), time.Minute, retryMore, "test"},
		// A newer land cancelled the re-run: ask again.
		{"a cancelled re-run is asked again", judgedComplete(VerdictNoResult, CheckRun{Name: "build", Result: Cancelled, GitHubID: 20}, CheckRun{Name: "lint", Result: Pass, GitHubID: 21}), time.Minute, retryAgain, "build"},
		// The nightly run's skipped jobs are no result, and no cancellation.
		{"a skipped row over the re-run waits", judgedComplete(VerdictNoResult, CheckRun{Name: "build", Result: Unknown, GitHubID: 20}, CheckRun{Name: "lint", Result: Pass, GitHubID: 21}), time.Minute, retryWait, ""},
		{"a cancelled re-run past the timeout", judgedComplete(VerdictNoResult, CheckRun{Name: "build", Result: Cancelled, GitHubID: 20}, CheckRun{Name: "lint", Result: Pass, GitHubID: 21}), CITimeout + time.Second, retryTimedOut, ""},
		{"a late original failure past the timeout asks nothing more", judgedComplete(VerdictRed,
			CheckRun{Name: "build", Result: Pass, GitHubID: 20}, CheckRun{Name: "lint", Result: Pass, GitHubID: 21},
			CheckRun{Name: "test", Result: Fail, GitHubID: 12}), CITimeout + time.Second, retryTimedOut, ""},
		{"no re-run result within the timeout", judgedComplete(VerdictRed, failing...), CITimeout + time.Second, retryTimedOut, ""},
		{"a re-run failure that reported counts after the timeout", judgedComplete(VerdictRed, CheckRun{Name: "build", Result: Fail, GitHubID: 20}, CheckRun{Name: "lint", Result: Fail, GitHubID: 11}), CITimeout + time.Hour, retryFailed, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, more := judgeRetry(true, failing, tt.now, tt.since, retryCounts{RealFails: map[string]int{"build": 1, "lint": 1}})
			if got != tt.want {
				t.Fatalf("judgeRetry = %v; want %v", got, tt.want)
			}
			if strings.Join(names(more), ",") != tt.more {
				t.Fatalf("more = %v; want %q", names(more), tt.more)
			}
		})
	}
}

func TestJudgeRetryAsksAgainAtMostTwice(t *testing.T) {
	failing := []CheckRun{{Name: "build", Result: Fail, GitHubID: 10}}
	now := judgedComplete(VerdictNoResult, CheckRun{Name: "build", Result: Cancelled, GitHubID: 20})
	for reasks, want := range []retryVerdict{retryAgain, retryAgain, retryWait} {
		if got, _ := judgeRetry(true, failing, now, time.Minute, retryCounts{Reasks: reasks}); got != want {
			t.Fatalf("after %d re-asks: %v; want %v", reasks, got, want)
		}
	}
}

// A re-run that fails in setup tested nothing: it is asked again, at most
// MaxSetupReruns times, and never confirms the red. A check's failures
// after setup are counted across rounds; two confirm the red.
func TestJudgeRetrySetup(t *testing.T) {
	setup := []CheckRun{{Name: "build", Result: SetupFail, GitHubID: 10}}
	real := []CheckRun{{Name: "build", Result: Fail, GitHubID: 10}}
	reSetup := judgedSetup(CheckRun{Name: "build", Result: SetupFail, GitHubID: 20})
	reFail := judgedComplete(VerdictRed, CheckRun{Name: "build", Result: Fail, GitHubID: 20})
	none := map[string]int{}
	once := map[string]int{"build": 1}
	for _, tt := range []struct {
		name    string
		failing []CheckRun
		now     Judgement
		counts  retryCounts
		want    retryVerdict
	}{
		{"setup failed again: ask again", setup, reSetup, retryCounts{RealFails: none}, retrySetup},
		{"setup failed again, the last time allowed", setup, reSetup, retryCounts{SetupReruns: MaxSetupReruns - 1, RealFails: none}, retrySetup},
		{"setup keeps failing: give up", setup, reSetup, retryCounts{SetupReruns: MaxSetupReruns, RealFails: none}, retrySetupStuck},
		{"the first real failure after setup failed is confirmed first", setup, reFail, retryCounts{RealFails: none}, retrySetup},
		{"first real failure, setup re-runs spent", setup, reFail, retryCounts{SetupReruns: MaxSetupReruns, RealFails: none}, retrySetup},
		{"a re-run of a real failure fails in setup: no confirmation", real, reSetup, retryCounts{RealFails: once}, retrySetup},
		{"a real failure after a real failure confirms", real, reFail, retryCounts{RealFails: once}, retryFailed},
		// real, setup, real: the two real failures confirm across the setup
		// failure between them.
		{"real, then setup, then real confirms", setup, reFail, retryCounts{SetupReruns: 1, RealFails: once}, retryFailed},
		{"setup passed this time and the top is green: a flake", setup, judgedComplete(VerdictGreen, CheckRun{Name: "build", Result: Pass, GitHubID: 20}), retryCounts{RealFails: none}, retryPassed},
		{"the original setup failure still stands", setup, judgedSetup(setup...), retryCounts{RealFails: none}, retryWait},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, more := judgeRetry(true, tt.failing, tt.now, time.Minute, tt.counts)
			if got != tt.want {
				t.Fatalf("judgeRetry = %v; want %v", got, tt.want)
			}
			if got == retrySetup && (len(more) != 1 || more[0].GitHubID != 20) {
				t.Fatalf("more = %+v; want the re-run", more)
			}
		})
	}
	// Mixed: one check failed again for real while another failed in setup.
	failing := []CheckRun{{Name: "build", Result: SetupFail, GitHubID: 10}, {Name: "lint", Result: Fail, GitHubID: 11}}
	now := judgedComplete(VerdictRed, CheckRun{Name: "build", Result: SetupFail, GitHubID: 20}, CheckRun{Name: "lint", Result: Fail, GitHubID: 21})
	if got, _ := judgeRetry(true, failing, now, time.Minute, retryCounts{SetupReruns: MaxSetupReruns, RealFails: map[string]int{"lint": 1}}); got != retryFailed {
		t.Fatalf("mixed: %v; want the real failure to confirm the red", got)
	}
	// S1: setup failed again with the re-runs spent, but another check's
	// re-run has not reported: it may yet confirm the red, so wait.
	failing = []CheckRun{{Name: "build", Result: SetupFail, GitHubID: 10}, {Name: "lint", Result: Fail, GitHubID: 11}}
	for name, lint := range map[string]CheckRun{
		"still running":  {Name: "lint", Result: Running, GitHubID: 21},
		"not re-run yet": {Name: "lint", Result: Fail, GitHubID: 11},
	} {
		now := judgedComplete(VerdictRed, CheckRun{Name: "build", Result: SetupFail, GitHubID: 20}, lint)
		if got, _ := judgeRetry(true, failing, now, time.Minute, retryCounts{SetupReruns: MaxSetupReruns, RealFails: map[string]int{"lint": 1}}); got != retryWait {
			t.Fatalf("setup spent, lint %s: %v; want a wait", name, got)
		}
	}
	// N1: setup spent on build, while lint's re-run gives its first real
	// failure: lint still gets its confirming re-run.
	failing = []CheckRun{{Name: "build", Result: SetupFail, GitHubID: 10}, {Name: "lint", Result: SetupFail, GitHubID: 11}}
	now = judgedComplete(VerdictRed, CheckRun{Name: "build", Result: SetupFail, GitHubID: 20}, CheckRun{Name: "lint", Result: Fail, GitHubID: 21})
	if got, more := judgeRetry(true, failing, now, time.Minute, retryCounts{SetupReruns: MaxSetupReruns, RealFails: map[string]int{}}); got != retrySetup || len(more) != 2 {
		t.Fatalf("setup spent, a first real failure: %v %+v; want both re-run", got, more)
	}
	// Before asking, a top that failed only in setup is asked about.
	if got, _ := judgeRetry(false, nil, judgedSetup(setup...), time.Minute, retryCounts{}); got != retryAsk {
		t.Fatalf("before asking: %v; want retryAsk", got)
	}
}

func TestJudgeCursor(t *testing.T) {
	open := &Red{State: StateSearching}
	passed := &Red{State: StatePassed}
	reverted := &Red{State: StateReverted}
	notifiedConfirmed := &Red{State: StateNotified, Data: Data{Confirmed: true, Reason: ReasonNotifyMode}}
	setupEnded := &Red{State: StateNotified, Data: Data{Reason: ReasonSetup}}
	noRetry := &Red{State: StateNotified, Data: Data{Reason: ReasonNoRetry}}
	setupFailed := judgedSetup(CheckRun{Name: "build", Result: SetupFail, GitHubID: 1})
	green := judgedComplete(VerdictGreen, CheckRun{Name: "build", Result: Pass, GitHubID: 1})
	red := judgedComplete(VerdictRed, CheckRun{Name: "build", Result: Fail, GitHubID: 1})
	redRunning := judgedComplete(VerdictRed, CheckRun{Name: "build", Result: Fail, GitHubID: 1}, CheckRun{Name: "test", Result: Running, GitHubID: 2})
	running := judgedComplete(VerdictPending, CheckRun{Name: "build", Result: Running, GitHubID: 1})
	cancelled := judgedComplete(VerdictNoResult, CheckRun{Name: "build", Result: Cancelled, GitHubID: 1})
	skipped := judgedComplete(VerdictNoResult, CheckRun{Name: "build", Result: Unknown, GitHubID: 1})
	missing := judgedComplete(VerdictNoResult)
	for _, tt := range []struct {
		name string
		in   cursorInput
		want cursorStep
		why  string
	}{
		{"green base: the land above broke it", cursorInput{Judgement: green}, cursorCulprit, ""},
		// Finding 5: one failure is never enough to blame a land.
		{"red base, unconfirmed: re-run it", cursorInput{Judgement: red, Walked: 1}, cursorConfirm, ""},
		{"red base whose runs still go: wait", cursorInput{Judgement: redRunning, Walked: 1}, cursorWait, ""},
		{"red base being confirmed: wait", cursorInput{Judgement: red, Confirming: true, Since: time.Minute}, cursorWait, ""},
		{"red base confirmed: look further back", cursorInput{Judgement: red, Confirming: true, Confirmed: true, Walked: 1}, cursorBack, ""},
		{"confirm re-run passed: green", cursorInput{Judgement: green, Confirming: true}, cursorCulprit, ""},
		{"confirmed red ten lands back: give up", cursorInput{Judgement: red, Confirming: true, Confirmed: true, Walked: MaxSearch}, cursorGiveUp, ReasonTooFar},
		{"confirm never answered", cursorInput{Judgement: red, Confirming: true, Since: CITimeout + time.Second}, cursorGiveUp, ReasonNoResult},
		{"base still running: wait", cursorInput{Judgement: running, Since: time.Minute}, cursorWait, ""},
		{"base running past the timeout: give up", cursorInput{Judgement: running, Since: CITimeout + time.Second}, cursorGiveUp, ReasonNoResult},
		{"cancelled base: re-run it", cursorInput{Judgement: cancelled}, cursorProbe, ""},
		{"no runs at all: nothing to re-run", cursorInput{Judgement: missing}, cursorGiveUp, ReasonNoProbe},
		{"only a skipped run: nothing to re-run", cursorInput{Judgement: skipped}, cursorGiveUp, ReasonNoProbe},
		// Item 3: the timeout comes before any ask, so a run that never
		// finishes (re-runs always "not ready") ends the search.
		{"red, unconfirmed, past the timeout: give up, don't ask", cursorInput{Judgement: red, Since: CITimeout + time.Second}, cursorGiveUp, ReasonNoResult},
		{"cancelled, past the timeout: give up, don't probe", cursorInput{Judgement: cancelled, Since: CITimeout + time.Second}, cursorGiveUp, ReasonNoResult},
		{"the confirm re-run was cancelled: ask again", cursorInput{Judgement: cancelled, Confirming: true, Recancelled: []CheckRun{{Name: "build"}}}, cursorReask, ""},
		{"cancelled twice already: wait", cursorInput{Judgement: cancelled, Confirming: true, Recancelled: []CheckRun{{Name: "build"}}, Reasks: MaxReasks, Since: time.Minute}, cursorWait, ""},
		{"probed, waiting", cursorInput{Judgement: cancelled, Probed: true, Since: time.Minute}, cursorWait, ""},
		{"probed, never answered", cursorInput{Judgement: cancelled, Probed: true, Since: CITimeout + time.Second}, cursorGiveUp, ReasonNoResult},
		{"probe came back red: confirm it", cursorInput{Judgement: red, Probed: true}, cursorConfirm, ""},
		{"base's own red still being decided: wait", cursorInput{Judgement: red, Owner: open}, cursorWait, ""},
		{"base's red was a flake and it is green: culprit above", cursorInput{Judgement: green, Owner: passed}, cursorCulprit, ""},
		// Finding 3: a flake's row does not make a commit that is red now
		// green.
		{"base's red was a flake but it is red now: judge it", cursorInput{Judgement: red, Owner: passed}, cursorConfirm, ""},
		{"base's red handled elsewhere: inherited", cursorInput{Judgement: red, Owner: reverted}, cursorInherited, ""},
		{"base's confirmed red only notified: inherited", cursorInput{Judgement: red, Owner: notifiedConfirmed}, cursorInherited, ""},
		// A row that ended without ever confirming its commit was red judged
		// nothing: the commit's own checks decide.
		{"base's red ended in setup: probe the base", cursorInput{Judgement: setupFailed, Owner: setupEnded}, cursorProbe, ""},
		{"base's red ended in setup, red now: confirm it", cursorInput{Judgement: red, Owner: setupEnded}, cursorConfirm, ""},
		{"base's re-run never answered: judge it", cursorInput{Judgement: red, Owner: noRetry}, cursorConfirm, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, why := judgeCursor(tt.in)
			if got != tt.want || why != tt.why {
				t.Fatalf("judgeCursor = %v %q; want %v %q", got, why, tt.want, tt.why)
			}
		})
	}
}

func TestConfirmedAgainAndHealed(t *testing.T) {
	asked := []CheckRun{{Name: "build", Result: Fail, GitHubID: 1}}
	if confirmedAgain(asked, judged(CheckRun{Name: "build", Result: Fail, GitHubID: 1})) {
		t.Fatal("the original failure confirmed itself")
	}
	if !confirmedAgain(asked, judged(CheckRun{Name: "build", Result: Fail, GitHubID: 2})) {
		t.Fatal("a re-run failure did not confirm")
	}
	if healedBy([]Judgement{{Verdict: VerdictRed}, {Verdict: VerdictNoResult}}) || !healedBy([]Judgement{{Verdict: VerdictRed}, {Verdict: VerdictGreen}}) {
		t.Fatal("healedBy")
	}
}

func TestCulpritAction(t *testing.T) {
	land := Land{ID: "L1", Reviews: []store.Review{{ReviewID: "R1"}}}
	for _, tt := range []struct {
		name   string
		onRed  reviewpolicy.OnRed
		land   Land
		revert bool
		why    string
	}{
		{"revert mode reverts", reviewpolicy.OnRedRevert, land, true, ""},
		{"notify mode only notifies", reviewpolicy.OnRedNotify, land, false, ReasonNotifyMode},
		{"a rebase land reverts too", reviewpolicy.OnRedRevert,
			Land{ID: "L1", Reviews: []store.Review{{ReviewID: "R1", LandedMergeKind: store.MergeKindRebase}}}, true, ""},
		{"a revert is never reverted", reviewpolicy.OnRedRevert, Land{ID: "L1", Reviews: land.Reviews, Revert: true}, false, ReasonIsRevert},
		{"a commit no land made can't be", reviewpolicy.OnRedRevert, Land{Top: "abc"}, false, ReasonNotLand},
	} {
		t.Run(tt.name, func(t *testing.T) {
			revert, why := culpritAction(tt.onRed, tt.land)
			if revert != tt.revert || why != tt.why {
				t.Fatalf("culpritAction = %v %q; want %v %q", revert, why, tt.revert, tt.why)
			}
		})
	}
}
