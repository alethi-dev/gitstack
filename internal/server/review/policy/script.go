package policy

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/policyscript"
)

// .gitstack/policy.star (docs/design/2026-12-03-policy-star.md) beside
// policy.toml: the policy.toml keys it retired, and its compile check.
// Running it is in script_run.go, judging its result in script_judge.go.

// retiredKey is a policy.toml key whose rule moved into policy.star, and
// what to write there instead.
type retiredKey struct{ key, instead string }

// retiredKeys refuses the keys policy.star replaced
// (docs/design/2026-12-05-policy-star-checks.md, decisions 2 and 15):
// every [approvals] key, cla, every [checks] key (checks run only because
// policy.star asks for them) and every [ci] key (push(p) names a push's
// checks). Keeping one would leave a rule no one judges, so it makes the
// policy invalid, naming each key and what to write in policy.star
// instead.
func retiredKeys(cfg policyConfig) error {
	var keys []retiredKey
	if a := cfg.Approvals; a != nil {
		n := len(keys)
		if a.MinLGTMs != nil {
			keys = append(keys, retiredKey{"approvals.min_lgtms", "lgtms(n)"})
		}
		if len(a.Rules) > 0 {
			keys = append(keys, retiredKey{"approvals.rules", "if r.touches(...)"})
			for _, rule := range a.Rules {
				if _, ok := rule["owner_lgtm"]; ok {
					keys = append(keys, retiredKey{"approvals.rules.owner_lgtm", "lgtms(1, by = OWNERS)"})
					break
				}
			}
		}
		if a.RequireRequestedReviewers != nil {
			keys = append(keys, retiredKey{"approvals.require_requested_reviewers", "reviewers()"})
		}
		if a.OwnersBypass != nil {
			keys = append(keys, retiredKey{"approvals.owners_bypass", "OWNERS_BYPASS = False"})
		}
		if len(keys) == n {
			keys = append(keys, retiredKey{"[approvals]", "lgtms(n)"})
		}
	}
	if cfg.CLA != nil {
		keys = append(keys, retiredKey{"cla", "signed(path)"})
	}
	if c := cfg.Checks; c != nil {
		n := len(keys)
		if c.Required != nil {
			keys = append(keys, retiredKey{"checks.required", "check(name)"})
		}
		if c.Enabled != nil {
			keys = append(keys, retiredKey{"checks.enabled", "check(name)"})
		}
		if c.Dispatch != nil {
			keys = append(keys, retiredKey{"checks.dispatch", `check(name, by = "builder")`})
		}
		if len(keys) == n {
			keys = append(keys, retiredKey{"[checks]", "check(name)"})
		}
	}
	if c := cfg.CI; c != nil {
		n := len(keys)
		if c.Branches != nil {
			keys = append(keys, retiredKey{"ci.branches", `push(p) for p.kind == "branch"`})
		}
		if c.Tags != nil {
			keys = append(keys, retiredKey{"ci.tags", `push(p) for p.kind == "tag"`})
		}
		if len(keys) == n {
			keys = append(keys, retiredKey{"[ci]", "push(p)"})
		}
	}
	if cfg.Landing != nil {
		keys = append(keys, retiredKey{"[landing]", `check(name, on_fail = "revert") in push(p)`})
	}
	switch len(keys) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("%s: %s is retired; write %s in %s", PolicyPath, keys[0].key, keys[0].instead, policyscript.Path)
	}
	list := make([]string, len(keys))
	for i, k := range keys {
		list[i] = k.key + " as " + k.instead
	}
	return fmt.Errorf("%s: these keys are retired; write them in %s: %s", PolicyPath, policyscript.Path, strings.Join(list, ", "))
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
