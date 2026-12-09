package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// checksRunResponse mirrors POST /reviews/{id}/checks/run (server source:
// internal/server/httpapi/reviews_checks_run.go).
type checksRunResponse struct {
	ReviewID       string   `json:"review_id"`
	TipSHA         string   `json:"tip_sha"`
	Branch         string   `json:"branch"`
	Workflow       string   `json:"workflow"`
	Checks         []string `json:"checks"`
	AlreadyStarted bool     `json:"already_started"`
	// MirrorPending: GitHub has not received the tip yet; the checks start
	// when it does.
	MirrorPending bool `json:"mirror_pending"`
}

// runChecksRun asks the server to start the repo's [checks] dispatch
// workflow on the review's branch, testing its latest tip. Asking again for
// the same tip within a few minutes reports the run already started.
func runChecksRun(ctx context.Context, c *client, opts Options) error {
	var out checksRunResponse
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/checks/run", map[string]any{}, &out); err != nil {
		return err
	}
	r := render.New(opts.Stdout, opts.Render)
	verb, when := "started checks on", ""
	switch {
	case out.MirrorPending:
		verb, when = "checks will start on", " once GitHub receives it"
	case out.AlreadyStarted:
		verb = "checks already started on"
	}
	id := render.SafeLine(out.ReviewID)
	fmt.Fprintf(opts.Stdout, "%s %s (%s)%s\n", r.OK(verb), r.ID(id), render.SafeLine(shortSHA(out.TipSHA)), when)
	fmt.Fprintf(opts.Stdout, "next: gs submit %s   (waits for the checks, then lands)\n", id)
	if out.AlreadyStarted {
		fmt.Fprintf(opts.Stdout, "  or: gs checks rerun %s   (if they failed)\n", id)
	}
	return nil
}

// checksRerunResponse mirrors POST /reviews/{id}/checks/rerun (server
// source: internal/server/httpapi/reviews_checks_rerun.go).
type checksRerunResponse struct {
	ReviewID string `json:"review_id"`
	Reruns   []struct {
		Check   string `json:"check"`
		Builder string `json:"builder"`
	} `json:"reruns"`
}

// runChecksRerun asks the server to send the review's required checks
// that failed or errored on its tip to their builders again, on the same
// commit.
func runChecksRerun(ctx context.Context, c *client, opts Options) error {
	var out checksRerunResponse
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/checks/rerun?failing=1", map[string]any{}, &out); err != nil {
		return err
	}
	names := make([]string, len(out.Reruns))
	for i, rr := range out.Reruns {
		names[i] = render.SafeLine(rr.Check) + " (" + render.SafeLine(rr.Builder) + ")"
	}
	r := render.New(opts.Stdout, opts.Render)
	id := render.SafeLine(out.ReviewID)
	fmt.Fprintf(opts.Stdout, "%s %s: %s\n", r.OK("rerunning on"), r.ID(id), strings.Join(names, ", "))
	fmt.Fprintf(opts.Stdout, "next: gs submit %s   (waits for the checks, then lands)\n", id)
	return nil
}

// checksPollInterval is how often gs submit reads the checks while it waits
// for them.
var checksPollInterval = 15 * time.Second

// checksMissingRetry is how long gs submit waits for checks it started to
// report before it asks to land again, which starts them again: the server
// starts one tip at most once every 10 minutes, and a run that never
// reported (GitHub dropped it, say) would otherwise hold the wait forever.
const checksMissingRetry = 11 * time.Minute

// checksStartGrace is how long gs submit waits for checks to report on a
// tip GitHub just received (waitForMirrorPush) before it reports the land's
// checks_missing refusal: CI takes a few seconds to register its run.
var checksStartGrace = 60 * time.Second

// errStoppedWaiting is a wait the user stopped with Ctrl-C.
var errStoppedWaiting = errors.New("stopped waiting for checks")

// waitableChecks reports whether err is a land refusal gs submit waits out:
// checks the server started (checks_started) or checks still running
// (checks_pending). A server that predates checks_started still refuses
// with checks_pending, which waits the same way.
func waitableChecks(err error) (*apiResponseError, bool) {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) || (apiErr.code != "checks_started" && apiErr.code != "checks_pending") || apiErr.reviewID == "" {
		return nil, false
	}
	return apiErr, true
}

// unreportedChecks reports whether err is a checks_missing refusal for the
// branch head with nothing else to say: no check has reported on the tip
// yet. A lower boundary (ci_runnable) has its own remedies and is not
// waited on.
func unreportedChecks(err error) (*apiResponseError, bool) {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) || apiErr.code != "checks_missing" || apiErr.reviewID == "" ||
		apiErr.mirrorStale || apiErr.ciRunnable {
		return nil, false
	}
	return apiErr, true
}

// landWaitingForChecks runs land, and while the server refuses it because
// the boundary's required checks have not passed yet, waits for them and
// lands again once they do. A failing check ends the wait with an error
// naming it; Ctrl-C ends it with the ways to carry on. opts.NoWait returns
// the first refusal as it is.
//
// A mirror_pending refusal means the push of the branch tip to GitHub is
// queued or running: the land waits for it (waitForMirrorPush) and tries
// again. Once the mirror_pending wait ends, a checks_missing refusal right
// after is CI not having registered its run yet, and is waited out too, for
// up to checksStartGrace.
func landWaitingForChecks(ctx context.Context, c *client, opts Options, land func(ctx context.Context) error) error {
	mirrorAnnounced := map[string]bool{}
	mirrorCaught := false
	for {
		err := land(ctx)
		justCaught := mirrorCaught
		mirrorCaught = false
		if pending := mirrorPending(err); pending != nil {
			if opts.NoWait {
				return fmt.Errorf("%w\nnext: gs submit again once GitHub has the commit\n  or: gs stack automerge on   (lands the stack when the checks pass)", err)
			}
			if werr := waitForMirrorPush(ctx, c, opts, pending, !mirrorAnnounced[pending.forgeSHA]); werr != nil {
				return werr
			}
			mirrorAnnounced[pending.forgeSHA] = true
			mirrorCaught = true
			continue
		}
		apiErr, ok := waitableChecks(err)
		if !ok && justCaught {
			apiErr, ok = unreportedChecks(err)
		}
		if !ok {
			return err
		}
		if opts.NoWait {
			return fmt.Errorf("%w\nnext: gs submit again once the checks pass\n  or: gs stack automerge on   (lands the stack when they pass)", err)
		}
		if werr := waitForChecks(ctx, c, opts, apiErr); werr != nil {
			return werr
		}
	}
}

// waitForChecks polls the boundary review's checks until they pass (nil, so
// the caller lands again), fail, or the review gets a new tip (nil too: the
// server decides again for the new tip).
func waitForChecks(ctx context.Context, c *client, opts Options, refusal *apiResponseError) error {
	parent := ctx
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	rid := refusal.reviewID
	tip := refusal.tipSHA
	if tip == "" {
		agg, err := fetchAggregate(ctx, c, Options{RepoName: opts.RepoName, ReviewID: rid})
		if err != nil {
			return err
		}
		tip = latestTip(agg)
	}
	verb := "checks running on"
	switch refusal.code {
	case "checks_started":
		verb = "checks started on"
	case "checks_missing":
		verb = "checks not reported yet on"
	}
	names := "the required checks"
	if len(refusal.checks) > 0 {
		safe := make([]string, len(refusal.checks))
		for i, n := range refusal.checks {
			safe[i] = render.SafeLine(n)
		}
		names = strings.Join(safe, ", ")
	}
	r := render.New(opts.Stdout, opts.Render)
	fmt.Fprintf(opts.Stdout, "%s %s (%s); waiting for %s %s\n", verb, r.ID(render.SafeLine(rid)), shortSHA(tip), names, r.Dim("(Ctrl-C to stop)"))
	missingSince := time.Now()
	for {
		select {
		case <-ctx.Done():
			if parent.Err() != nil {
				return parent.Err()
			}
			return fmt.Errorf("%w; %s has not landed\nnext: gs submit again\n  or: gs stack automerge on   (lands the stack when the checks pass)", errStoppedWaiting, rid)
		case <-time.After(checksPollInterval):
		}
		agg, err := fetchAggregate(ctx, c, Options{RepoName: opts.RepoName, ReviewID: rid})
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			return err
		}
		if now := latestTip(agg); now != tip {
			return nil
		}
		if agg.Checks == nil {
			// A server without the review's check summary can't be
			// waited on; report the refusal as it was.
			return refusal
		}
		switch agg.Checks.State {
		case "success", "disabled":
			return nil
		case "failure":
			var failing []string
			for _, row := range agg.Checks.Required {
				if row.State == "failing" {
					failing = append(failing, row.Name)
				}
			}
			return fmt.Errorf("required checks failed on %s (%s): %s\nnext: fix them and push, then gs submit again", rid, shortSHA(tip), strings.Join(failing, ", "))
		case "missing":
			if refusal.code == "checks_missing" && time.Since(missingSince) > checksStartGrace {
				return refusal
			}
			if time.Since(missingSince) > checksMissingRetry {
				return nil
			}
		default:
			missingSince = time.Now()
		}
	}
}

// latestTip is the tip of an aggregate's latest patchset, "" for none.
func latestTip(agg *aggregateView) string {
	if agg == nil || len(agg.Patchsets) == 0 {
		return ""
	}
	return agg.Patchsets[len(agg.Patchsets)-1].TipSHA
}
