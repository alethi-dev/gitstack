package autorevert

import (
	"time"

	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// CITimeout is how long the watcher waits on one CI question: for a red
// land's runs to finish and its re-run to report, or for a commit a search
// judges to get a confirmed answer. Past it the answer counts as never
// coming, and the watcher only notifies.
const CITimeout = 2 * time.Hour

// MaxSearch is how many lands a search walks back from the red land
// before it gives up and only notifies.
const MaxSearch = 10

// MaxReasks is how many times the watcher asks again when a re-run it asked
// for was itself cancelled (a newer push in the same concurrency group),
// within CITimeout.
const MaxReasks = 2

// MaxSetupReruns is how many more times the watcher re-runs a check whose
// re-run failed in setup again (FailedInSetup), before it gives up and only
// notifies (ReasonSetup). With the first re-run, that is four attempts.
const MaxSetupReruns = 2

// NotReadyWait is how long the watcher waits before asking again when
// GitHub says a workflow run is still going.
const NotReadyWait = 5 * time.Minute

// Reasons a red ends with a notification instead of a revert. They finish
// the sentence "Nothing was reverted: ...".
const (
	ReasonNotifyMode   = "this repo's landing policy says on_red = \"notify\"."
	ReasonNoRetry      = "the re-run of the failed checks reported nothing within two hours, so the failure could not be confirmed."
	ReasonNoResult     = "an earlier commit's CI gave no confirmed answer within two hours, so the land that broke the branch could not be found."
	ReasonNoProbe      = "an earlier commit has no CI result and no run to run again, so the land that broke the branch could not be found."
	ReasonTooFar       = "every land in the last ten is red, so the land that broke the branch could not be found."
	ReasonRevertRed    = "this land is itself a revert, and reverts are never reverted automatically."
	ReasonIsRevert     = "the land that broke the branch is itself a revert, and reverts are never reverted automatically."
	ReasonRebase       = "the land that broke the branch landed as a rebase, and its commits on the branch no longer match the review's, so the server can't tell what to revert."
	ReasonNotLand      = "the commit that broke the branch was not made by a land."
	ReasonConflict     = "reverting it conflicts with later changes; run gs revert in a checkout to resolve it."
	ReasonNothingLeft  = "its changes are already gone from the branch (reverted or undone by hand), so there is nothing to revert."
	ReasonNoRevert     = "the revert could not be built or landed within two hours; its open revert reviews were abandoned."
	ReasonPolicyGone   = "the landing policy no longer names required checks, so the failure is no longer the server's to act on."
	ReasonPolicyBroken = "the landing policy is invalid, so the server only reports."
	ReasonUnsafeRevert = "the revert branch holds changes the server did not make, so it was not landed."
	ReasonStuck        = "the server could not finish handling it within two hours; see the server log."
	ReasonRevertBroken = "the revert stack was cut short twice while it was being built; its open revert reviews were abandoned."
	// ReasonSetup ends a land whose CI kept failing in setup, and that
	// changes no file setup reads (cisetup.Reads); ReasonSetupUnconfirmed comes
	// first when one of its runs did fail after setup.
	ReasonSetup            = "CI failed while setting up (checking out, installing tools or starting services) on this land and on every re-run, so it was never built or tested. This land changes none of the files the server knows CI setup reads, so CI itself is the likely cause; if the land does change how CI sets up, check that change."
	ReasonSetupUnconfirmed = "a required check did fail once after setting up, but its re-runs failed before testing anything, so that failure was never confirmed. "
	// reasonCannotRerun prefixes why the CI could not re-run a
	// failed check (a RerunError's reason).
	reasonCannotRerun = "the failed checks could not be run again to rule out a flake: "
	// reasonCannotProbe prefixes why an earlier commit's CI could not be
	// run again.
	reasonCannotProbe = "CI could not be run again on an earlier commit to find the land that broke the branch: "
)

// retryVerdict is what a red's re-run says so far.
type retryVerdict int

const (
	retryWait retryVerdict = iota
	// retryAsk: the land's runs have finished; ask for the re-run now.
	retryAsk
	// retryMore: the re-run reported, and a check that failed only in the
	// original run (it had not reported when the re-run was asked) needs
	// its own re-run.
	retryMore
	// retryAgain: the re-run was itself cancelled; ask once more.
	retryAgain
	// retrySetup: a re-run failed in setup, so it tested nothing; or it
	// failed for real where the run before it had failed only in setup,
	// which makes it the first real failure, still to be confirmed. Ask
	// again (in more).
	retrySetup
	// retrySetupStuck: setup failed again after MaxSetupReruns setup
	// re-runs, and every re-run asked about has reported.
	retrySetupStuck
	retryPassed
	retryFailed
	retryTimedOut
)

// retryCounts are what a red's re-runs have asked and seen so far.
type retryCounts struct {
	// Reasks: re-asks because a re-run was cancelled. SetupReruns: because
	// it failed in setup again.
	Reasks, SetupReruns int
	// RealFails counts, per check, the runs that failed after setup (Fail),
	// the original included.
	RealFails map[string]int
}

// realFails is how many runs of the check f (as last asked) failed after
// setup.
func (c retryCounts) realFails(f CheckRun) int {
	return c.RealFails[f.Name]
}

// judgeRetry decides a red's re-run. Before it is asked (asked false) it
// waits until no required check of the top still runs, since GitHub
// re-runs a workflow run's failed jobs only once the run is complete.
// A top that failed only in setup is asked about like a red one.
// After, failing are the checks it re-ran, with the GitHub ids of the runs
// that failed; a result with the same id is still the original. A check
// whose runs failed after setup twice (its re-run's failure and an earlier
// one, counted in c.RealFails across setup failures in between) confirms
// the red. A first real failure is re-run once more (retrySetup), and so is
// a re-run that failed in setup, at most MaxSetupReruns times
// (c.SetupReruns so far); after that, retrySetupStuck, but only once every
// check asked about has reported: one still running may yet confirm the
// red. The red is a flake
// only when every re-run passed and the whole top is green now: a check
// that failed in the original run and was never re-run (retryMore, in
// more) keeps it open. A re-run that was cancelled is asked again
// (retryAgain, in more), at most MaxReasks times. Past CITimeout nothing
// more is asked.
func judgeRetry(asked bool, failing []CheckRun, now Judgement, since time.Duration, c retryCounts) (v retryVerdict, more []CheckRun) {
	if !asked {
		switch {
		case since > CITimeout:
			return retryTimedOut, nil
		case !now.Complete:
			return retryWait, nil
		case now.Verdict == VerdictGreen:
			// Someone re-ran it by hand, and it passed.
			return retryPassed, nil
		case now.Verdict == VerdictRed, len(now.Setup) > 0:
			return retryAsk, nil
		}
		return retryWait, nil
	}
	rerun := make(map[string]bool, len(failing))
	allNew, setupAgain, pending, confirm := true, false, false, false
	var again []CheckRun
	for _, f := range failing {
		rerun[f.Name] = true
		cur, ok := now.Checks[f.Name]
		switch {
		case !ok || cur.sameRun(f) || cur.Result == Running:
			allNew, pending = false, true
		case cur.Result == Fail && c.realFails(f) >= 1:
			return retryFailed, nil
		case cur.Result == Fail, cur.Result == SetupFail:
			again = append(again, cur)
			setupAgain = setupAgain || cur.Result == SetupFail
			confirm = confirm || cur.Result == Fail
			allNew = false
		case cur.Result != Pass:
			allNew = false
		}
	}
	if since > CITimeout {
		return retryTimedOut, nil
	}
	switch {
	case confirm:
		// A first real failure always gets its confirming re-run, even
		// with the setup re-runs spent.
		return retrySetup, again
	case setupAgain && c.SetupReruns >= MaxSetupReruns && pending:
		return retryWait, nil
	case setupAgain && c.SetupReruns >= MaxSetupReruns:
		return retrySetupStuck, nil
	case len(again) > 0:
		return retrySetup, again
	}
	if again := cancelledAgain(failing, now); len(again) > 0 && c.Reasks < MaxReasks {
		return retryAgain, again
	}
	if allNew && len(failing) > 0 && now.Complete {
		for _, f := range now.failed() {
			if !rerun[f.Name] {
				more = append(more, f)
			}
		}
		switch {
		case len(more) > 0:
			return retryMore, more
		case now.Verdict == VerdictGreen:
			return retryPassed, nil
		}
	}
	return retryWait, nil
}

// cancelledAgain are the checks in asked whose re-run (a new id) was
// cancelled before it finished, or failed in setup: either way it gave no
// answer, and asking again may.
func cancelledAgain(asked []CheckRun, now Judgement) []CheckRun {
	var out []CheckRun
	for _, f := range asked {
		if cur, ok := now.Checks[f.Name]; ok && !cur.sameRun(f) && (cur.Result == Cancelled || cur.Result == SetupFail) {
			out = append(out, cur)
		}
	}
	return out
}

// cursorStep is what a search does about the commit it judges.
type cursorStep int

const (
	cursorWait cursorStep = iota
	// cursorCulprit: the commit is green, so the land just above it broke
	// the branch.
	cursorCulprit
	// cursorInherited: the commit was already red and another red row
	// handled it.
	cursorInherited
	// cursorConfirm: the commit is red once; re-run its failed jobs before
	// believing it.
	cursorConfirm
	// cursorBack: the commit's red is confirmed; look one land further back.
	cursorBack
	// cursorProbe: the commit has no result; re-run its cancelled runs.
	cursorProbe
	// cursorReask: the re-run the watcher asked about the commit was itself
	// cancelled, or failed in setup; ask once more.
	cursorReask
	// cursorGiveUp: stop and notify, for the reason judgeCursor returns.
	cursorGiveUp
)

// cursorInput is what judgeCursor needs about the commit a search judges.
type cursorInput struct {
	Judgement Judgement
	// Owner is the red row whose land top is the commit, nil for none.
	Owner *Red
	// Probed: the watcher re-ran the commit's cancelled runs.
	Probed bool
	// Confirming: the watcher re-ran the commit's failed jobs, and
	// Confirmed: one of them failed again in that re-run.
	Confirming bool
	Confirmed  bool
	// Recancelled are the checks whose re-run, asked about this commit, was
	// itself cancelled or failed in setup; Reasks how often the watcher
	// asked again already.
	Recancelled []CheckRun
	Reasks      int
	// Since is how long the search has waited on this commit.
	Since time.Duration
	// Walked is how many lands the search has walked back so far.
	Walked int
}

// judgeCursor decides one search step. A red row on the commit speaks for
// it: while that row is still working the search waits for it, and any
// other finished row means its red was handled there, except one that
// found a flake, which counts only while the commit is still green, and
// one that only notified without ever confirming the commit was red (its
// CI failed in setup, gave no answer, or got stuck; Red.speaks): that row
// judged nothing, so the commit's own checks decide, as without a row.
// Without a row, the commit's own checks decide, and a red counts only
// once a re-run confirmed it: one failure is never enough to blame a land.
func judgeCursor(in cursorInput) (cursorStep, string) {
	v := in.Judgement.Verdict
	if o := in.Owner; o != nil && o.speaks() && !(o.State == StatePassed && v != VerdictGreen) {
		switch {
		case o.State.Open():
			return cursorWait, ""
		case o.State == StatePassed:
			return cursorCulprit, ""
		}
		return cursorInherited, ""
	}
	switch {
	case v == VerdictGreen:
		return cursorCulprit, ""
	case v == VerdictRed && in.Confirmed:
		if in.Walked >= MaxSearch {
			return cursorGiveUp, ReasonTooFar
		}
		return cursorBack, ""
	case in.Since > CITimeout:
		// Before asking anything: a run that never finishes must end the
		// search, not keep it asking.
		return cursorGiveUp, ReasonNoResult
	case len(in.Recancelled) > 0 && in.Reasks < MaxReasks:
		return cursorReask, ""
	case v == VerdictRed && !in.Confirming && in.Judgement.Complete:
		return cursorConfirm, ""
	case v == VerdictNoResult && !in.Probed && !in.Confirming:
		if len(in.Judgement.NoResult) == 0 {
			return cursorGiveUp, ReasonNoProbe
		}
		return cursorProbe, ""
	}
	return cursorWait, ""
}

// confirmedAgain reports whether a check that failed when the watcher asked
// for a re-run (asked, with the ids that failed) failed again in it.
func confirmedAgain(asked []CheckRun, now Judgement) bool {
	for _, f := range asked {
		if cur, ok := now.Checks[f.Name]; ok && !cur.sameRun(f) && cur.Result == Fail {
			return true
		}
	}
	return false
}

// culpritAction decides whether the watcher may revert the land that broke
// the branch, and why not when it may not.
func culpritAction(onRed reviewpolicy.OnRed, culprit Land) (revert bool, reason string) {
	switch {
	case onRed != reviewpolicy.OnRedRevert:
		return false, ReasonNotifyMode
	case culprit.ID == "" && len(culprit.Reviews) == 0:
		return false, ReasonNotLand
	case culprit.Revert:
		return false, ReasonIsRevert
	}
	return true, ""
}

// healedBy reports whether a commit newer than the red on its branch is
// green: someone fixed the branch forward, so reverting would only undo
// the fix's context.
func healedBy(newer []Judgement) bool {
	for _, j := range newer {
		if j.Verdict == VerdictGreen {
			return true
		}
	}
	return false
}
