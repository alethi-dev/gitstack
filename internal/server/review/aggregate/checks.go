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
	// Advisory are the checks a review's own new policy.star asks for and
	// the base's does not (decision 17 of
	// docs/design/2026-12-05-policy-star-checks.md): requested and shown
	// as "from this review's policy.star", and they never gate, so a
	// failing one is amber, not red.
	Advisory []CheckRow `json:"advisory,omitempty"`
	// Errored counts the required checks whose builder broke or did not
	// report in time ("2 checks errored"); each has Rerun.
	Errored int `json:"errored,omitempty"`
	// PolicyBroken: a required check names a builder the repo does not
	// have ("no builder named triage-bot", in its row's reason), so it can
	// never be met. The popover reads "Policy broken".
	PolicyBroken bool `json:"policy_broken,omitempty"`
	// CanAddBuilder: the policy is broken and the viewer owns the repo, so
	// the popover links to its builders settings ("Add builder").
	CanAddBuilder bool `json:"can_add_builder,omitempty"`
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
	// Under a policy.star (requested checks): Builder is the builder the
	// check is pinned to; Review the review a per-review check gates
	// (empty for a batch check, which gates on the land's top tip);
	// Always marks a check always(r) asked for; Advisory one from the
	// review's own policy.star; Reason why no builder can run it ("no
	// builder named triage-bot").
	Builder  string `json:"builder,omitempty"`
	Review   string `json:"review,omitempty"`
	Always   bool   `json:"always,omitempty"`
	Advisory bool   `json:"advisory,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// CarriedFrom is the reviewed commit a landed check's result ran on,
	// when the row is for a commit the land made from it (a squash or
	// rebase land's own commit): the result is the land's, not a run on
	// this commit. "" for a result on the commit itself.
	CarriedFrom string `json:"carried_from,omitempty"`
}

// Check row states.
const (
	CheckPassing = "passing"
	CheckFailing = "failing"
	CheckRunning = "running"
	CheckMissing = "missing"
	// CheckErrored: the builder broke, or the check did not report by its
	// request's deadline. It blocks as a failure does; Rerun sends the
	// request again.
	CheckErrored = "errored"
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
	if result.Requested {
		return summarizeRequested(out, result, reported)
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

// summarizeRequested fills out from a requested verdict (a policy.star's
// checks): one row per requested check, from its result alone, and the
// other checks reported on the tip one row a name. A report that is the
// run of a requested result (the same link) is not listed again; any
// other run of the name (a workflow's own trigger, a manual run, a fork)
// is information only.
func summarizeRequested(out *Checks, result checkpolicy.Result, reported []checks.Check) *Checks {
	ran := map[string]bool{}
	for _, r := range result.Rows {
		row := CheckRow{Name: r.Label, State: requestedState(r.State), URL: r.URL, Summary: r.Summary,
			Builder: r.BuilderName, Always: r.Always, Advisory: r.Advisory, Reason: r.Reason, CarriedFrom: r.CarriedFrom}
		if r.PerReview() {
			row.Review = r.Review
		}
		if r.URL != "" {
			ran[r.URL] = true
		}
		switch {
		case r.Advisory:
			out.Advisory = append(out.Advisory, row)
			continue
		case r.State == checkpolicy.RowErrored:
			out.Errored++
		case r.Reason != "":
			out.PolicyBroken = true
		}
		out.Required = append(out.Required, row)
	}
	var names []string
	var rest []checks.Check
	seen := map[string]bool{}
	for _, c := range reported {
		if c.URL != "" && ran[c.URL] {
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
	sortCheckRows(out.Advisory)
	return out
}

// requestedState is a requested check's row state: a check requested and
// not yet reported reads as running.
func requestedState(s string) string {
	switch s {
	case checkpolicy.RowPassing:
		return CheckPassing
	case checkpolicy.RowFailing:
		return CheckFailing
	case checkpolicy.RowErrored:
		return CheckErrored
	case checkpolicy.RowRunning, checkpolicy.RowRequested:
		return CheckRunning
	}
	return CheckMissing
}

var checkRank = map[string]int{CheckFailing: 0, CheckErrored: 0, CheckRunning: 1, CheckMissing: 2, CheckPassing: 3}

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
	if c.CanAddBuilder {
		b.WriteString("|add-builder")
	}
	for _, group := range [][]CheckRow{c.Required, c.Optional, c.Advisory} {
		b.WriteByte('|')
		for _, r := range group {
			b.WriteString(r.Name)
			b.WriteByte(0)
			b.WriteString(r.State)
			b.WriteByte(0)
			b.WriteString(r.URL)
			b.WriteByte(0)
			b.WriteString(r.Reason)
			b.WriteByte(';')
		}
	}
	return b.String()
}
