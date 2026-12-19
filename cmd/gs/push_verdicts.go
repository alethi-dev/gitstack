package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// pushVerdictWait caps gs push --wait: a check that has not reported by
// then is the builder's to chase (gs checks), not the push's.
const pushVerdictWait = 10 * time.Minute

// pushVerdictPoll is how often gs push --wait reads the verdicts again.
var pushVerdictPoll = 2 * time.Second

// fetchVerdicts reads the stack's reviews with their verdicts.
type fetchVerdicts func(ctx context.Context) ([]reviewclient.ReviewSummary, error)

// verdictWord is a review's verdict as gs push prints it: the web's words
// in lowercase ("approved", "waiting on triage", "needs an LGTM"), and
// "draft" for a review above the ready line. "" when the server sent
// none.
func verdictWord(rv reviewclient.ReviewSummary) string {
	if rv.Ready != nil && !*rv.Ready {
		return "draft"
	}
	if rv.Verdict == "" {
		return ""
	}
	return strings.ToLower(rv.Verdict[:1]) + rv.Verdict[1:]
}

// waitsOn reports whether --wait waits on rv: an open ready review whose
// verdict is provisional.
func waitsOn(rv reviewclient.ReviewSummary) bool {
	return rv.Status == "open" && rv.Provisional && verdictWord(rv) != "draft"
}

// printVerdicts prints each open review's verdict, one line each,
// "R12  approved", bottom first; skip leaves out the reviews whose word it
// already printed (the settled lines of --wait).
func printVerdicts(r *render.Renderer, w io.Writer, reviews []reviewclient.ReviewSummary, skip map[string]string) {
	for _, rv := range reviews {
		word := verdictWord(rv)
		if rv.Status != "open" || word == "" || skip[rv.ReviewID] == word {
			continue
		}
		paint := r.Dim
		switch {
		case word == "approved", word == "no approval needed":
			paint = r.OK
		case rv.Provisional:
			paint = r.Warn
		}
		fmt.Fprintf(w, "%s  %s\n", r.ID(render.SafeLine(rv.ReviewID)), paint(render.SafeLine(word)))
	}
}

// reportVerdicts prints every open review's verdict after a push and, with
// wait, reads them again until none is provisional, printing each that
// settles, for at most pushVerdictWait. A read that fails prints nothing:
// the push itself went through.
func reportVerdicts(ctx context.Context, r *render.Renderer, w io.Writer, fetch fetchVerdicts, wait bool) error {
	reviews, err := fetch(ctx)
	if err != nil {
		if wait {
			return fmt.Errorf("read the reviews' verdicts: %w", err)
		}
		return nil
	}
	printVerdicts(r, w, reviews, nil)
	if !wait {
		return nil
	}
	shown := map[string]string{}
	for _, rv := range reviews {
		shown[rv.ReviewID] = verdictWord(rv)
	}
	deadline := time.Now().Add(pushVerdictWait)
	for {
		pending := 0
		for _, rv := range reviews {
			if waitsOn(rv) {
				pending++
			}
		}
		if pending == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d %s still provisional after %s; gs stack shows them", pending, plural(pending, "verdict", "verdicts"), pushVerdictWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pushVerdictPoll):
		}
		next, err := fetch(ctx)
		if err != nil {
			return fmt.Errorf("read the reviews' verdicts: %w", err)
		}
		reviews = next
		printVerdicts(r, w, reviews, shown)
		for _, rv := range reviews {
			shown[rv.ReviewID] = verdictWord(rv)
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
