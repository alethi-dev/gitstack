package aggregate

import (
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// maxFindings is how many findings the aggregate lists; the rest are on
// the diff (docs/design/2026-12-05-policy-star-checks.md, UI: at most 5
// findings, blocking ones first).
const maxFindings = 5

// Findings are what the review's per-review checks found on its tip: the
// first maxFindings, blocking ones first, and how many there are in all.
type Findings struct {
	Top   []Finding `json:"top"`
	Total int       `json:"total"`
}

// Finding is one finding of a requested per-review check on the review's
// latest tip.
type Finding struct {
	// Check names the check that reported it; Builder is the builder that
	// ran it, for its detail.
	Check   string `json:"check"`
	Builder string `json:"builder,omitempty"`
	// Key is the builder's stable id for it, which Dismiss names.
	Key string `json:"key"`
	// Severity is high, medium or low.
	Severity string `json:"severity"`
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
	Detail   string `json:"detail,omitempty"`
	// Blocking: the review's policy.star blocks on it (a block() with its
	// message and path).
	Blocking bool `json:"blocking,omitempty"`
	// Advisory: an advisory check from the review's own policy.star
	// reported it (decision 17). The base's script never reads it, so it
	// never blocks.
	Advisory bool `json:"advisory,omitempty"`
	// Dismissed and who dismissed it, with the preset and the reason.
	Dismissed       bool   `json:"dismissed,omitempty"`
	DismissedBy     string `json:"dismissed_by,omitempty"`
	DismissedAs     string `json:"dismissed_as,omitempty"`
	DismissedReason string `json:"dismissed_reason,omitempty"`
}

// advisoryShown reports whether rev may show advisory checks from its own
// policy.star (decision 17): an open review by a writer (not a
// contributor's lane or a pull request's review) in a repo with a
// builder.
func advisoryShown(rec *registry.Repo, rev *store.Review) bool {
	return rec != nil && rec.CIIntegrations > 0 && rev.Status == store.StatusOpen &&
		!refs.IsLaneKey(rev.BranchName) && rev.Origin != "github-pr"
}

var severityRank = map[string]int{"high": 0, "medium": 1, "low": 2}

// listFindings is the review's findings from results, its per-review
// checks' results on its tip as its policy.star read them: blocking first
// (a block need of approval with the finding's message and path), then
// undismissed before dismissed, then by severity, check, path and line.
// Nil when there are none.
func listFindings(results map[string]policyscript.CheckResult, approval *Approval) *Findings {
	var all []Finding
	for check, res := range results {
		for _, f := range res.Findings {
			row := Finding{Check: check, Key: f.Key, Severity: f.Severity, Path: f.Path, Line: f.Line,
				Message: f.Message, Detail: f.Detail, Dismissed: f.Dismissed, DismissedAs: f.DismissedAs,
				DismissedReason: f.DismissedReason, Blocking: approval != nil && Blocks(approval.Needs, f)}
			if f.DismissedBy != nil {
				row.DismissedBy = f.DismissedBy.Handle
			}
			all = append(all, row)
		}
	}
	if len(all) == 0 {
		return nil
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		switch {
		case a.Blocking != b.Blocking:
			return a.Blocking
		case a.Dismissed != b.Dismissed:
			return !a.Dismissed
		case severityRank[a.Severity] != severityRank[b.Severity]:
			return severityRank[a.Severity] < severityRank[b.Severity]
		case a.Check != b.Check:
			return a.Check < b.Check
		case a.Path != b.Path:
			return a.Path < b.Path
		case a.Line != b.Line:
			return a.Line < b.Line
		}
		return a.Key < b.Key
	})
	out := &Findings{Total: len(all), Top: all}
	if len(all) > maxFindings {
		out.Top = all[:maxFindings]
	}
	return out
}

// Blocks reports whether needs, a review's approval needs, hold a block
// need for f: a block() with f's message, about f's path. A dismissed
// finding blocks nothing. The findings API fills each finding's blocking
// with it too.
func Blocks(needs []reviewpolicy.Need, f policyscript.Finding) bool {
	if f.Dismissed {
		return false
	}
	for _, n := range needs {
		if n.Block && n.Key == f.Path && strings.EqualFold(n.Name, f.Message) {
			return true
		}
	}
	return false
}
