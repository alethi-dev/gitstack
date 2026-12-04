// Package tallytest makes a request-level test fail on a repeated query:
// the same query with the same arguments run twice in one request
// (tally.Query).
package tallytest

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/tally"
)

// Strict returns ctx carrying a new strict Totals, which keeps where each
// query ran, and that Totals.
func Strict(ctx context.Context) (context.Context, *tally.Totals) {
	ctx, totals := tally.With(ctx)
	totals.Strict()
	return ctx, totals
}

// Known is a repeat a test accepts for now: the query's name and a
// function on the second call's stack. Each one names the design fix that
// takes it out, so the list only shrinks.
type Known struct {
	Name string
	Site string
	Why  string
}

func (k Known) matches(r tally.Repeat) bool {
	return r.Name == k.Name && strings.Contains(r.Again, k.Site)
}

// NoRepeats fails t once for each repeat a strict totals saw, naming the
// query and both call sites, unless it is one of known, and once for each
// of known that did not happen: a list of accepted repeats only shrinks.
// what names the request.
func NoRepeats(t testing.TB, what string, totals *tally.Totals, known ...Known) {
	t.Helper()
	seen := make([]bool, len(known))
next:
	for _, r := range totals.RepeatedQueries() {
		for i, k := range known {
			if k.matches(r) {
				seen[i] = true
				continue next
			}
		}
		t.Errorf("%s: %s", what, r)
	}
	for i, k := range known {
		if !seen[i] {
			t.Errorf("%s: the known repeat of %s at %s (%s) did not happen; drop it", what, k.Name, k.Site, k.Why)
		}
	}
}
