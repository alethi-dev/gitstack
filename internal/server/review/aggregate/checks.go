package aggregate

import (
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// Checks is the review's CI as the review bar shows it, for the tip Land is
// gated on (the latest patchset): the required-check verdict with one row
// per required check, and the other checks reported on that tip. The bar
// counts only Required; Optional is listed for information. The HTTP layer
// fills it with the live check state (see the httpapi decoration), so the
// bar's count and the Land gate read one result.
type Checks struct {
	// State is the required-check verdict: success, pending, failure,
	// missing, or disabled (no required checks).
	State    string     `json:"state"`
	Required []CheckRow `json:"required"`
	Optional []CheckRow `json:"optional"`
	// StartedAt and StartedTip say GitStack started CI on the tip (a
	// dispatch, or a CI request's push) in the last few minutes, when
	// (RFC 3339, UTC) and on which commit. Until GitHub reports, State
	// reads missing; a client shows the run as starting instead of
	// offering to start it again. The HTTP layer sets them; absent
	// otherwise.
	StartedAt  string `json:"started_at,omitempty"`
	StartedTip string `json:"started_tip,omitempty"`
}

// CheckRow is one check by name: passing, failing, running, or missing (a
// check that has not reported on the tip, or whose newest run was
// cancelled or went stale).
type CheckRow struct {
	Name  string `json:"name"`
	State string `json:"state"`
	URL   string `json:"url,omitempty"`
	// Summary is the deciding report's one-line summary from its builder
	// (the checks API's summary), "" for none. Clients show it as text.
	Summary string `json:"summary,omitempty"`
}

// Check row states.
const (
	CheckPassing = "passing"
	CheckFailing = "failing"
	CheckRunning = "running"
	CheckMissing = "missing"
)

// SummarizeChecks builds the bar's Checks from the required-check verdict
// and the checks reported on the tip. Each required name is one row, read
// from every integration that reported it the way the gate reads it
// (checkpolicy.RequiredOutcome); the other checks are one row a name, read
// the same way. Rows sort by severity (failing, running, missing,
// passing), then name.
func SummarizeChecks(policy checkpolicy.Policy, result checkpolicy.Result, reported []checks.Check) *Checks {
	out := &Checks{State: string(result.State), Required: []CheckRow{}, Optional: []CheckRow{}}
	if out.State == "" {
		out.State = string(checkpolicy.StateDisabled)
	}
	var required []string
	if policy.Enabled {
		required = policy.Required
	}
	claimed := make([]bool, len(reported))
	for _, name := range required {
		out.Required = append(out.Required, checkRow(name, reported, true))
		for i, c := range reported {
			if checkpolicy.Matches(name, c) {
				claimed[i] = true
			}
		}
	}
	// The other checks: the reports no required name claimed, one row a
	// name. A fork's runs are among them, shown as they reported though
	// they answer for no required check.
	var names []string
	var rest []checks.Check
	seen := map[string]bool{}
	for i, c := range reported {
		if claimed[i] {
			continue
		}
		rest = append(rest, c)
		if !seen[c.CheckName] {
			seen[c.CheckName] = true
			names = append(names, c.CheckName)
		}
	}
	for _, name := range names {
		out.Optional = append(out.Optional, checkRow(name, rest, false))
	}
	sortCheckRows(out.Required)
	sortCheckRows(out.Optional)
	return out
}

// checkRow is the row of the check name from the reports of every
// integration that sent one, with the link of the report that decided
// it. A required check reads only the reports that answer for it
// (checkpolicy.Matches, never a fork's run); another check reads every
// report of the name (checkpolicy.Reports). A check no integration
// reported, or whose runs all stopped without a verdict (cancelled,
// stale), is missing: no result, which a new run replaces.
func checkRow(name string, reported []checks.Check, required bool) CheckRow {
	row := CheckRow{Name: name, State: CheckMissing}
	outcome, match := checkpolicy.ReportedOutcome, checkpolicy.Reports
	if required {
		outcome, match = checkpolicy.RequiredOutcome, checkpolicy.Matches
	}
	o, ok := outcome(name, reported)
	if !ok {
		return row
	}
	switch {
	case o == checks.OutcomeFail:
		row.State = CheckFailing
	case o == checks.OutcomeRunning:
		row.State = CheckRunning
	case o.NoResult():
		row.State = CheckMissing
	default:
		row.State = CheckPassing
	}
	for _, c := range reported {
		if !match(name, c) {
			continue
		}
		decided := c.Outcome == o || (o == checks.OutcomePass && c.Outcome == checks.OutcomeSkipped)
		if row.URL == "" || decided {
			row.URL = c.URL
		}
		if decided {
			row.Summary = c.Summary
		}
		if decided {
			break
		}
	}
	return row
}

var checkRank = map[string]int{CheckFailing: 0, CheckRunning: 1, CheckMissing: 2, CheckPassing: 3}

func sortCheckRows(rows []CheckRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := checkRank[rows[i].State], checkRank[rows[j].State]; a != b {
			return a < b
		}
		return rows[i].Name < rows[j].Name
	})
}

// Key is a stable string of everything the bar shows from c, for response
// ETags: the verdict covers only failing and pending names, while the bar
// also lists passing and optional checks and their links.
func (c *Checks) Key() string {
	if c == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(c.State)
	b.WriteByte('|')
	b.WriteString(c.StartedAt)
	b.WriteByte(0)
	b.WriteString(c.StartedTip)
	for _, group := range [][]CheckRow{c.Required, c.Optional} {
		b.WriteByte('|')
		for _, r := range group {
			b.WriteString(r.Name)
			b.WriteByte(0)
			b.WriteString(r.State)
			b.WriteByte(0)
			b.WriteString(r.URL)
			b.WriteByte(';')
		}
	}
	return b.String()
}
