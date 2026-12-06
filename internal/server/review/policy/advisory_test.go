package policy

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The checks a review's own policy.star asks for and the base's does not
// are advisory; the ones both ask for are not repeated.
func TestAdvisorySpecs(t *testing.T) {
	rev := &store.Review{ReviewID: "R3", Patchsets: []store.Patchset{{Num: 1, TipSHA: "tip"}}}
	check := func(name, by string, per string) policyscript.Requirement {
		return policyscript.Requirement{Kind: policyscript.KindCheck, Name: name, Builder: by, Per: per, Labels: []string{"x"}}
	}
	base := policyscript.Result{Requirements: []policyscript.Requirement{check("lint", "", "")}}
	own := policyscript.Result{Requirements: []policyscript.Requirement{
		check("lint", "", ""), check("triage", "triage-bot", policyscript.PerReview), check("lint", "other", ""),
	}}
	got := AdvisorySpecs(base, own, rev)
	if len(got) != 2 || got[0].Name != "triage" || !got[0].Advisory || got[0].Tip != "tip" || len(got[0].Labels) != 1 ||
		got[1].Name != "lint" || got[1].Builder != "other" || !got[1].Advisory || got[1].Tip != "" {
		t.Fatalf("advisory = %+v", got)
	}
	if got := AdvisorySpecs(own, base, rev); len(got) != 0 {
		t.Fatalf("a script asking for less has advisory checks: %+v", got)
	}
}
