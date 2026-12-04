// Command proddeploy deploys one main commit to GitStack's Railway
// production service and waits for it to come up. The deploy workflow
// (.github/workflows/deploy.yml) runs it when a person starts a deploy,
// with `mage deploy` or the Run workflow button.
//
// The rules are in Decide, a pure function over Facts, so they are tested
// without git, GitHub or Railway.
package main

import "fmt"

// Facts are what a deploy decision reads, gathered just before it.
type Facts struct {
	// Target is the commit asked for, a full SHA.
	Target string
	// MainTip is origin/main right after a fetch.
	MainTip string
	// TargetInMain: Target is MainTip or one of its ancestors.
	TargetInMain bool
	// CIPassed: a ci run on main for Target succeeded, in any attempt.
	CIPassed bool
	// Prod is the commit production runs, or "" when Railway has no
	// running deployment to report.
	Prod string
	// ProdInRepo: Prod is a commit this clone has, so its ancestry is known.
	ProdInRepo bool
	// ProdBehind: Prod is an ancestor of Target, or Target itself.
	ProdBehind bool
	// Rollback: the person asked to deploy Target even though it is not
	// newer than Prod.
	Rollback bool
	// Passed are the tips Gather moved on from: main's tip when asked for,
	// whose CI did not pass while main moved past it (a land cancels the
	// previous tip's run). Oldest first.
	Passed []string
}

// Decision says whether to deploy, and the one line that explains it.
type Decision struct {
	Deploy bool
	Reason string
}

// Decide applies the deploy rules. A deploy takes a commit in main's
// history whose CI passed on main, and only one newer than production's;
// an older one, or production's own commit again, needs Rollback. Rollback
// never lifts the first two rules.
func Decide(f Facts) Decision {
	t, prod, tip := short(f.Target), short(f.Prod), short(f.MainTip)
	if !f.TargetInMain {
		return Decision{false, fmt.Sprintf("%s is not in main's history (main is at %s); only main commits deploy", t, tip)}
	}
	if !f.CIPassed {
		return Decision{false, fmt.Sprintf("%s has no successful ci run on main; only a commit that passed CI deploys, rollback included", t)}
	}
	if f.Rollback {
		if f.Prod == "" {
			return Decision{true, fmt.Sprintf("rollback requested: deploying %s (Railway reports no running deployment)", t)}
		}
		return Decision{true, fmt.Sprintf("rollback requested: deploying %s over production's %s", t, prod)}
	}
	if f.Prod == "" {
		return Decision{false, "Railway reports no running production deployment to compare with; run with rollback to deploy anyway"}
	}
	if f.Prod == f.Target {
		return Decision{false, fmt.Sprintf("production already runs %s; run with rollback to redeploy it", t)}
	}
	if !f.ProdInRepo || !f.ProdBehind {
		return Decision{false, fmt.Sprintf("%s is not newer than production's %s; run with rollback to deploy it anyway", t, prod)}
	}
	return Decision{true, fmt.Sprintf("deploying %s over production's %s", t, prod)}
}

// short is a SHA cut to the 12 characters people read in logs.
func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
