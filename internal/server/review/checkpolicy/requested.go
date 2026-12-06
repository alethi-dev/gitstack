package checkpolicy

import (
	"slices"
	"sort"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

// Only requested results gate (docs/design/2026-12-05-policy-star-checks.md,
// decisions 6 and 8). Under a policy.star, a check() requirement is met
// only by a result that answers a request GitStack sent: from the builder
// the script names (by =, or the repo's only builder), on the commit the
// check gates and of the same check name, from the run that request
// started. A batch check gates on the land's top tip, a per-review check
// on its review's own tip. A run started any other way (a workflow's own
// trigger, a manual run, the GitHub mirror, a fork) is in the checks table
// alone and never meets a requirement: EvaluateRequested reads no checks
// row at all.

// Spec is one check() a policy.star result asks for, as the gate reads it.
type Spec struct {
	Name string
	// Builder is check()'s by=, "" for the repo's only builder.
	Builder string
	// Review is the review whose result asked for the check; Tip is the
	// commit a per-review check gates on, that review's own tip. A batch
	// check has no Tip: it gates on the land's top tip.
	Review string
	Tip    string
	// SameDiff are the review's earlier tips whose diff every later push
	// kept (store.SameDiffTips): a per-review request on one still counts
	// at Tip, as the planner and the script's r.checks read it.
	SameDiff []string
	// Always: always(r) asked for it, so no check result can reach it.
	Always bool
	// Advisory: a review's own new policy.star asks for it and the base's
	// does not (decision 17). It is requested and shown, and never gates.
	Advisory bool
	// Labels are check()'s labels=, the labels a request lets it report.
	Labels []string
	// Landed: a check a land was held to, which the land recorded by name
	// alone (store.Review.LandedChecks). It is met only by a result that
	// answers a batch or per-review request GitStack sent on the commit,
	// from the builder that request went to: the builder the script named
	// when it was sent.
	Landed bool
	// Carried are the reviewed commits a Landed spec's land was checked
	// on, when the commit it is judged on is one the land made (a squash
	// or rebase land's own commit, or a lower review's in a batch): the
	// land's top tip, then Review's own tip and the earlier tips with its
	// diff. When no request on the commit itself answers the spec, a
	// batch request on one of them does, or a per-review request of
	// Review, and the row names the commit it ran on (Row.CarriedFrom).
	// A push(p) request never answers it.
	Carried []string
	// CarriedReviews are the reviews whose reviewed tips Carried lists,
	// in the same order: the land's top review for its top tip, Review
	// for its own tips.
	CarriedReviews []string
}

// PerReview reports whether s gates on its review's own tip.
func (s Spec) PerReview() bool { return s.Tip != "" }

// Row states of a requested check.
const (
	RowPassing   = "passing"
	RowFailing   = "failing"
	RowRunning   = "running"
	RowRequested = "requested"
	RowMissing   = "missing"
	RowErrored   = "errored"
)

// Row is one requested check's standing: the spec, how lists name it, its
// state, the deciding result's link and summary, and for a check no
// builder can run, why.
type Row struct {
	Spec
	// Label is how lists name the check: its name, or "triage (R2)" for a
	// per-review check the policy asks of more than one review.
	Label string
	State string
	URL   string
	// Summary is the result's one line from its builder.
	Summary string
	// BuilderID and BuilderName are the builder the check is pinned to,
	// "" when none is.
	BuilderID, BuilderName string
	// Reason says why no builder can meet it: "no builder named
	// triage-bot". Such a check can never pass.
	Reason string
	// NoResult: the check's run stopped without a verdict (cancelled,
	// stale), which a new run replaces.
	NoResult bool
	// RequestID is the request the row reads, "" when none lists it: a
	// rerun sends that request's check again.
	RequestID string
	// CarriedFrom is the reviewed commit a Landed spec's result ran on
	// when it is not the commit the row judges (Spec.Carried), "" when the
	// result is the commit's own. CarriedReview is the review whose
	// reviewed tip it is (Spec.CarriedReviews), "" when unknown.
	CarriedFrom, CarriedReview string
}

// Rerunnable reports whether a rerun of r may send its request again: it
// has one, and it finished with no pass (errored, failed, or stopped
// without a verdict).
func (r Row) Rerunnable() bool {
	return r.RequestID != "" && (r.State == RowErrored || r.State == RowFailing || r.NoResult)
}

// Requested reports whether p gates on requested results (a policy.star's
// check() requirements, Specs) rather than on reported names.
func (p Policy) Requested() bool { return len(p.Specs) > 0 }

// specLabels names each spec for lists: its name, qualified by its review
// when two specs of the policy share the name.
func specLabels(specs []Spec) []string {
	count := map[string]int{}
	for _, s := range specs {
		count[s.Name]++
	}
	out := make([]string, len(specs))
	for i, s := range specs {
		out[i] = s.Name
		if count[s.Name] > 1 && s.Review != "" && s.PerReview() {
			out[i] = s.Name + " (" + s.Review + ")"
		}
	}
	return out
}

// builderOf is the builder spec s is pinned to, or why it has none: by=
// naming no builder of the repo, a repo with no builder at all, or no by=
// in a repo with several.
func builderOf(s Spec, br checks.BuilderRequests) (checks.Builder, string) {
	if s.Builder != "" {
		if b, ok := br.Builder(s.Builder); ok {
			return b, ""
		}
		return checks.Builder{}, "no builder named " + s.Builder
	}
	switch len(br.Builders) {
	case 1:
		return br.Builders[0], ""
	case 0:
		return checks.Builder{}, "no builder"
	}
	return checks.Builder{}, s.Name + " names no builder, and the repo has several"
}

// RowOf is spec s's row: the newest request of its builder that lists
// it, and that request's result. A batch check reads its requests on top,
// a per-review check its review's requests on s.Tip or one of the earlier
// tips with the same diff (s.SameDiff), so a rebase keeps the result.
func RowOf(s Spec, br checks.BuilderRequests, top string) Row {
	row := Row{Spec: s, Label: s.Name, State: RowMissing}
	if s.Landed {
		return landedRow(row, br, top)
	}
	b, reason := builderOf(s, br)
	if reason != "" {
		row.Reason = reason
		return row
	}
	row.BuilderID, row.BuilderName = b.ID, b.Name
	if !b.Active {
		// A broken builder's results count for nothing, as a broken
		// integration's checks do: the check reads as never reported.
		return row
	}
	var req checks.Requested
	var ok bool
	if s.PerReview() {
		req, ok = br.NewestForReview(b.ID, s.Review, append([]string{s.Tip}, s.SameDiff...), s.Name)
	} else if top != "" {
		req, ok = br.Newest(b.ID, top, connect.TargetBatch, s.Name)
	}
	if !ok {
		return row
	}
	return answered(row, req)
}

// landedRow is a Landed spec's row: the request on top that lists it, of
// the first builder with one (builders come in id order, each one's
// newest request first), and that request's result. A builder that broke
// since counts for nothing. With none on top, it is the result the land
// carried from the reviewed commits it was checked on (Spec.Carried): a
// batch request on one, or a per-review request of the spec's review, in
// the order Carried lists them.
func landedRow(row Row, br checks.BuilderRequests, top string) Row {
	if top != "" {
		if got, ok := landedAnswer(row, br, func(r checks.Requested) bool {
			return r.SHA == top && (r.Target == connect.TargetBatch || r.Target == connect.TargetReview)
		}); ok {
			return got
		}
	}
	for i, sha := range row.Carried {
		if sha == "" || sha == top {
			continue
		}
		got, ok := landedAnswer(row, br, func(r checks.Requested) bool {
			return r.SHA == sha && (r.Target == connect.TargetBatch || (r.Target == connect.TargetReview && r.Review == row.Review))
		})
		if ok {
			got.CarriedFrom = sha
			if i < len(row.CarriedReviews) {
				got.CarriedReview = row.CarriedReviews[i]
			}
			return got
		}
	}
	return row
}

// landedAnswer is row read from the first request match takes that lists
// it and was not cancelled, from a builder of the repo; false when there
// is none.
func landedAnswer(row Row, br checks.BuilderRequests, match func(checks.Requested) bool) (Row, bool) {
	for _, r := range br.Requests {
		if r.Cancelled || !r.Lists(row.Name) || !match(r) {
			continue
		}
		for _, b := range br.Builders {
			if b.ID == r.IntegrationID {
				row.BuilderID, row.BuilderName = b.ID, b.Name
				if !b.Active {
					return row, true
				}
				return answered(row, r), true
			}
		}
	}
	return row, false
}

// answered is row read from req, the request that lists its check, and
// the result that answers it.
func answered(row Row, req checks.Requested) Row {
	row.RequestID = req.ID
	res, ok := req.Results[row.Name]
	switch {
	case !ok && req.Failed:
		// The builder never took the request: errored now, not pending
		// until its deadline, and a rerun sends it again.
		row.State = RowErrored
		return row
	case !ok:
		row.State = RowRequested
		return row
	}
	row.URL, row.Summary = res.URL, res.Summary
	switch o := res.Outcome; {
	case o == checks.OutcomeFail:
		row.State = RowFailing
	case o == checks.OutcomeError:
		row.State = RowErrored
	case o == checks.OutcomeRunning || o == "":
		row.State = RowRunning
	case o.NoResult():
		row.State, row.NoResult = RowMissing, true
	default:
		row.State = RowPassing
	}
	return row
}

// EvaluateRequested is the verdict on p's Specs from br, the repo's
// builders and their requests on the commits the specs gate on: each
// batch check on top, the land's top tip, each per-review check on its
// review's tip. Advisory specs are listed in Rows and judge nothing; a
// policy that is not Enabled (advisory specs alone) is disabled, its rows
// listed.
// Precedence: a check that can't be met or has not reported makes it
// missing (Broken lists the ones no builder can run); then any failure or
// error (Errored lists the errors, which Failing leaves out); then any
// check still running or requested and not yet reported (pending); then
// any whose run stopped without a verdict (missing, listed in NoResult
// too).
func EvaluateRequested(p Policy, br checks.BuilderRequests, top string) Result {
	res := Result{State: StateSuccess, Requested: true}
	var unreported []string
	labels := specLabels(p.Specs)
	seen := map[string]bool{}
	for i, s := range p.Specs {
		key := s.Name + "\x00" + s.Builder + "\x00" + s.Tip + "\x00" + boolKey(s.Advisory)
		if seen[key] {
			continue
		}
		seen[key] = true
		row := RowOf(s, br, top)
		row.Label = labels[i]
		res.Rows = append(res.Rows, row)
		if s.Advisory {
			continue
		}
		switch row.State {
		case RowFailing:
			res.Failing = append(res.Failing, row.Label)
		case RowErrored:
			res.Errored = append(res.Errored, row.Label)
		case RowRunning, RowRequested:
			res.Pending = append(res.Pending, row.Label)
		case RowMissing:
			if row.Reason != "" {
				res.Broken = append(res.Broken, row.Label)
			}
			if row.NoResult {
				res.NoResult = append(res.NoResult, row.Label)
			} else {
				unreported = append(unreported, row.Label)
			}
		}
	}
	switch {
	case !p.Enabled:
		// Advisory checks alone: listed, and nothing gates.
		return Result{State: StateDisabled, Rows: res.Rows, Requested: true}
	case len(unreported) > 0:
		res.State = StateMissing
		res.Missing = append(unreported, res.NoResult...)
	case len(res.Failing) > 0 || len(res.Errored) > 0:
		res.State = StateFailure
	case len(res.Pending) > 0:
		res.State = StatePending
	case len(res.NoResult) > 0:
		res.State = StateMissing
		res.Missing = append([]string(nil), res.NoResult...)
	}
	for _, l := range []*[]string{&res.Failing, &res.Pending, &res.Missing, &res.NoResult, &res.Errored, &res.Broken} {
		sort.Strings(*l)
		*l = slices.Compact(*l)
	}
	return res
}

func boolKey(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// RequestedTips are the commits p's Specs gate on besides top: each
// per-review check's review tip and its earlier tips with the same diff,
// and the reviewed commits a landed check carries, for the read of their
// requests.
func RequestedTips(p Policy, top string) []string {
	out := []string{}
	if top != "" {
		out = append(out, top)
	}
	for _, s := range p.Specs {
		for _, sha := range append(append([]string{s.Tip}, s.SameDiff...), s.Carried...) {
			if sha != "" && !slices.Contains(out, sha) {
				out = append(out, sha)
			}
		}
	}
	return out
}

// EvaluateFor is the verdict on one land or review under p: on requested
// results (EvaluateRequested, from br on top and the per-review tips) when
// p has Specs, a policy.star's checks, which reported runs never meet,
// else on the reports of top (Evaluate, reported).
func EvaluateFor(p Policy, reported []checks.Check, br checks.BuilderRequests, top string) Result {
	if p.Requested() {
		return EvaluateRequested(p, br, top)
	}
	return Evaluate(p, reported)
}
