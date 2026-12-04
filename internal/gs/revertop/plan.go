package revertop

import "github.com/alethi-dev/gitstack/internal/revertplan"

// Target is a landed review to revert. The command layer fills these from the
// server (GET /reviews/{id} or the branch listing) before handing them to the
// engine. The plan rules are shared with the server's revert
// (internal/revertplan).
type Target = revertplan.Target

func orderForRevert(targets []Target, rank map[string]int) []Target {
	return revertplan.Order(targets, rank)
}

func validateTargets(targets []Target) error { return revertplan.Validate(targets) }

func deriveBranchName(targets []Target) string { return revertplan.BranchName(targets) }
