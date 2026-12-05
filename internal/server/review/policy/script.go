package policy

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// .gitstack/policy.star (docs/design/2026-12-03-policy-star.md) beside
// policy.toml: the rules it replaces, and its compile check. Running it is
// in script_run.go, judging its result in script_judge.go.

// scriptConflicts refuses the policy.toml rules a policy.star replaces
// (decision 7): with the script, [approvals] keeps only owners_bypass, and
// min_lgtms, [[approvals.rules]], require_requested_reviewers, cla,
// [checks] required and checks.toml move into the script. Keeping one
// would leave a rule no one judges, so it makes the policy invalid instead.
func scriptConflicts(cfg policyConfig, checksToml bool) error {
	var keys []string
	if a := cfg.Approvals; a != nil {
		if a.MinLGTMs != nil {
			keys = append(keys, "approvals.min_lgtms")
		}
		if len(a.Rules) > 0 {
			keys = append(keys, "approvals.rules")
		}
		if a.RequireRequestedReviewers != nil {
			keys = append(keys, "approvals.require_requested_reviewers")
		}
	}
	if cfg.CLA != nil {
		keys = append(keys, "cla")
	}
	if cfg.Checks != nil && cfg.Checks.Required != nil {
		keys = append(keys, "checks.required")
	}
	if len(keys) > 0 {
		n := len(keys)
		return fmt.Errorf("%s: %s %s set beside %s, which replaces %s; move %s into policy.star",
			PolicyPath, strings.Join(keys, ", "), plural(n, "is", "are"), policyscript.Path, plural(n, "it", "them"), plural(n, "it", "them"))
	}
	if checksToml {
		return fmt.Errorf("%s: exists beside %s, which replaces it; move its required checks into policy.star as check(...) and delete it",
			checkpolicy.ConfigPath, policyscript.Path)
	}
	return nil
}

// compileScript reports whether src compiles, as a *policyscript.Error
// naming the place in the file (policyscript.Check: memoized, and in a
// capped child process on a server, since compiling runs the script's
// top-level code). An error wrapping policyscript.ErrUnavailable is the
// evaluator's own failure, not the script's, and so is a wait for an
// evaluation slot that outlasts compileWait.
func compileScript(src []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), compileWait)
	defer cancel()
	err := policyscript.Check(ctx, src)
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: %v", policyscript.ErrUnavailable, err)
	}
	return err
}

// compileWait bounds compileScript, waiting for a slot included: a few
// evaluations' budgets (policyscript.DefaultBudget).
const compileWait = 30 * time.Second
