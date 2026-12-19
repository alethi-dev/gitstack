package aggregate

import (
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// VerdictInput is what a review's verdict is read from: its approval and
// its required checks.
type VerdictInput struct {
	Approved      bool
	PolicyBlocked bool
	// LGTMs is how many LGTMs the policy counted on the review. An
	// approved review with none was approved by no one: its policy asks
	// for nothing.
	LGTMs int
	// Needs and Summary are what the approval lacks.
	Needs   []reviewpolicy.Need
	Summary string
	// Pending names the per-review checks policy.star read before they
	// finished, so the verdict is provisional.
	Pending []string
	Checks  checkpolicy.Result
}

// Verdict is a review's status in the web's words, the status bar's
// headline: "Approved", "No approval needed", "Waiting on triage", "Needs an LGTM", "Policy
// broken", "2 checks errored". gs push prints it in lowercase.
// Provisional: it waits on per-review checks the policy.star read before
// they finished, so it can still change by itself.
func Verdict(in VerdictInput) (word string, provisional bool) {
	if len(in.Pending) > 0 {
		return "Waiting on " + listNames(in.Pending), true
	}
	c := in.Checks
	switch {
	case len(c.Broken) > 0:
		return "Policy broken", false
	case in.PolicyBlocked:
		return "Blocked", false
	case len(c.Errored) > 0:
		return countChecks(len(c.Errored), "errored"), false
	case len(c.Failing) > 0:
		return countChecks(len(c.Failing), "failing"), false
	case !in.Approved:
		for _, n := range in.Needs {
			if n.Name != "" {
				return upperFirst(n.Name), false
			}
		}
		if in.Summary != "" {
			return upperFirst(in.Summary), false
		}
		return "Needs approval", false
	case c.State == checkpolicy.StatePending:
		return "Checks running", false
	case c.State == checkpolicy.StateMissing:
		return "Checks not reported", false
	case in.LGTMs == 0:
		return NoApprovalNeeded, false
	}
	return "Approved", false
}

// NoApprovalNeeded is the verdict of a review that meets its landing
// policy with no LGTM: the policy asks for none, so no one approved it.
const NoApprovalNeeded = "No approval needed"

func countChecks(n int, state string) string {
	if n == 1 {
		return "1 check " + state
	}
	return fmt.Sprintf("%d checks %s", n, state)
}

// listNames joins names as a sentence does: "triage", "triage and lint",
// "triage, lint and docs".
func listNames(names []string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
