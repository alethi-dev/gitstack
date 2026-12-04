package checkpolicy

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
)

// A check run from a fork (its workflow came from the fork, which a
// contributor writes) never answers for a required check: its pass does
// not pass it, its failure does not fail it, and the name reads missing
// until the repo's own CI reports.
func TestEvaluateIgnoresForkRuns(t *testing.T) {
	fork := func(name string, o checks.Outcome) checks.Check {
		c := row("github", "github", name, o)
		c.FromFork = true
		return c
	}
	base := func(name string, o checks.Outcome) checks.Check { return row("github", "github", name, o) }
	for _, tt := range []struct {
		name     string
		required []string
		reported []checks.Check
		want     State
	}{
		{"a fork's pass is missing", []string{"build"}, []checks.Check{fork("build", checks.OutcomePass)}, StateMissing},
		{"a fork's pass of a pinned name is missing", []string{"github:build"}, []checks.Check{fork("build", checks.OutcomePass)}, StateMissing},
		{"a fork's failure does not fail it", []string{"build"},
			[]checks.Check{fork("build", checks.OutcomeFail), base("build", checks.OutcomePass)}, StateSuccess},
		{"the repo's own pass passes", []string{"build"}, []checks.Check{base("build", checks.OutcomePass)}, StateSuccess},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Evaluate(Policy{Enabled: true, Required: tt.required}, tt.reported)
			if got.State != tt.want {
				t.Fatalf("state = %s; want %s (%+v)", got.State, tt.want, got)
			}
		})
	}
}
