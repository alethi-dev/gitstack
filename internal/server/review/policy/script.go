package policy

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"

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

// compileMemoMax bounds compileMemo; it is cleared wholesale when full,
// which only costs a compile on the next load.
const compileMemoMax = 256

// compileMemo holds each script's compile error (nil for a good one) by
// the hash of its source: the policy is loaded on every request, and
// compiling runs the script's top-level code.
var compileMemo = struct {
	mu sync.Mutex
	m  map[[32]byte]error
}{m: map[[32]byte]error{}}

// compileScript reports whether src compiles, as a *policyscript.Error
// naming the place in the file.
func compileScript(src []byte) error {
	key := sha256.Sum256(src)
	compileMemo.mu.Lock()
	err, ok := compileMemo.m[key]
	compileMemo.mu.Unlock()
	if ok {
		return err
	}
	if _, cerr := policyscript.Compile(src); cerr != nil {
		err = cerr
	}
	compileMemo.mu.Lock()
	if len(compileMemo.m) >= compileMemoMax {
		compileMemo.m = map[[32]byte]error{}
	}
	compileMemo.m[key] = err
	compileMemo.mu.Unlock()
	return err
}
