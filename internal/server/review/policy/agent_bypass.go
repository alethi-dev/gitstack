package policy

import (
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// AgentsBypass reports whether a policy.star whose run gave res lets an
// owner's or site admin's agent token land past it, and skip required
// checks, as its account may: its AGENTS_BYPASS, on when the script sets
// none (docs/design/2026-12-08-agent-authored-reviews.md). It is a
// top-level constant, so every review's run gives the same.
func AgentsBypass(res policyscript.Result) bool {
	return res.AgentsBypass == nil || *res.AgentsBypass
}

// AgentsMaySkipChecks reports whether f lets an agent's token use an
// owner's skip-checks override: always without a policy.star, else its
// AGENTS_BYPASS as script (any review's run under f) reports it. A
// script that fails here also fails the land's approvals, except on an
// owner's fix to it, where the defaults apply, as for OWNERS_BYPASS. A
// nil script under a policy.star, which nothing judged, is no.
func AgentsMaySkipChecks(f File, script func() (policyscript.Result, error)) bool {
	if !f.HasScript() {
		return true
	}
	if script == nil {
		return false
	}
	res, err := script()
	return err != nil || AgentsBypass(res)
}

// AgentApproverOf is ApproverOf(u) for a caller who used an agent's token
// when agent is set; nil for nil.
func AgentApproverOf(u *users.User, agent bool) *Approver {
	a := ApproverOf(u)
	if a != nil {
		a.Agent = agent
	}
	return a
}
