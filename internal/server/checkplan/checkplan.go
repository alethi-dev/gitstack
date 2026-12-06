// Package checkplan is the check planner
// (docs/design/2026-12-05-policy-star-checks.md, decisions 5, 7 and 11,
// and Which commit, and when): after each evaluation of a stack's
// policy.star, it compares the checks the reviews want with the checks
// already requested, per target, and says what to send and what to
// cancel. It is a pure function of what the caller read; the server sends
// and cancels (httpapi's policy-eval job).
//
// Targets:
//
//   - A per-review check (per = "review") of a ready review runs on the
//     review's own range, base..tip. A push that kept the review's diff
//     (a rebase, by the rule LGTMs follow) keeps the request made on the
//     earlier tip, so the check is not asked for again.
//   - A batch check is the union of every ready review's batch checks,
//     asked for once on the tip of the ready line's top review. A rebase
//     moves that tip, so a batch check runs again once, never once a
//     review. Moving the line up asks on the new tip; the old tip's
//     request still counts for a land up to there, so it is kept. A land
//     below the line asks on its own top tip (Land).
//
// A ready review whose own policy.star asks for checks the base's does
// not (decision 17, Review.Advisory) gets them asked for besides, on its
// own tip (a batch one) or range (a per-review one). They never gate, and
// are asked once per review, tip and check like any other.
//
// Each builder gets one request per target, listing every check wanted
// from it there. A check's builder is its by=, or the repo's only builder
// when it names none; otherwise it is asked of no one (the judge shows
// why it can't be met). Draft reviews, above the line, want nothing.
//
// A request no target wants any check of is cancelled, unless it has
// finished. While a move down of the ready line can still be undone
// (store.ReadyUndoWindow), what the reviews it took out of ready wanted is
// kept, so an undo cancels nothing (Stack.Held).
package checkplan

import (
	"slices"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

// Review is one open review of a stack, as its last evaluation left it.
type Review struct {
	ID string
	// Base and Tip are the review's latest patchset's range.
	Base, Tip string
	// SameDiff are the tips of the review's earlier patchsets whose diff
	// every later patchset kept (only rebases since): a per-review
	// request made on one still counts.
	SameDiff []string
	// Checks are the review's check requirements, always(r)'s and
	// review(r)'s, as its evaluation returned them (CheckRequirements).
	Checks []policyscript.Requirement
	// Advisory are the check requirements the review's own policy.star
	// asks for that the base's does not (decision 17), set by the caller
	// only for a review whose author writes the repo. A batch one runs on
	// the review's own tip, since it reads the review's change rather
	// than the line's; a per-review one on its range, like any other.
	Advisory []policyscript.Requirement
	// Failed: the review's script failed or could not run. It asks for
	// nothing new, and nothing it may want is cancelled.
	Failed bool
}

// Builder is one of the repo's builders.
type Builder struct {
	ID   string
	Name string
}

// Request is a check request already made for the stack and not
// cancelled.
type Request struct {
	ID      string
	Builder string
	// Target is connect.TargetBatch or connect.TargetReview.
	Target string
	// Review is a per-review request's review.
	Review string
	SHA    string
	Checks []string
	// Finished: every check it lists has a final result, its deadline
	// passed, or it Failed. A finished request is never cancelled.
	Finished bool
	// Failed: its send failed for good, so the builder never took it. It
	// asks for nothing, and its checks are sent again.
	Failed bool
}

// Stack is what the planner reads of one stack.
type Stack struct {
	Name string
	// Reviews is the open stack, bottom first.
	Reviews []Review
	// Ready counts the ready reviews from the bottom: Reviews[:Ready].
	Ready int
	// Held is the ready count before a move down of the line that can
	// still be undone, else Ready or less: what Reviews[:Held] want is
	// not cancelled.
	Held     int
	Builders []Builder
	// Requested are the stack's requests that were not cancelled.
	Requested []Request
}

// Send is one request to make.
type Send struct {
	Builder string
	Target  connect.Target
	Checks  []connect.CheckSpec
}

// Plan is what to send and which requests to cancel.
type Plan struct {
	Sends   []Send
	Cancels []string
}

// CheckRequirements are the check() requirements of reqs, those nested in
// any_of and all_of included, in order.
func CheckRequirements(reqs []policyscript.Requirement) []policyscript.Requirement {
	var out []policyscript.Requirement
	for _, r := range reqs {
		if r.Kind == policyscript.KindCheck {
			out = append(out, r)
		}
		out = append(out, CheckRequirements(r.Children)...)
	}
	return out
}

// ResolveBuilder is the id of the builder a check's by= names among
// builders: the one with that name, or with by empty the only builder.
// False when there is no such builder, or by is empty and the repo has
// none or several.
func ResolveBuilder(by string, builders []Builder) (string, bool) {
	if by == "" {
		if len(builders) == 1 {
			return builders[0].ID, true
		}
		return "", false
	}
	for _, b := range builders {
		if b.Name == by {
			return b.ID, true
		}
	}
	return "", false
}

// wants is the checks wanted of each builder on one target, in the order
// first wanted.
type wants struct {
	order []string
	specs map[string][]connect.CheckSpec
}

func (w *wants) add(builder string, spec connect.CheckSpec) {
	if w.specs == nil {
		w.specs = map[string][]connect.CheckSpec{}
	}
	specs, seen := w.specs[builder]
	if !seen {
		w.order = append(w.order, builder)
	}
	for i, s := range specs {
		if s.Name == spec.Name {
			for _, l := range spec.Labels {
				if !slices.Contains(s.Labels, l) {
					specs[i].Labels = append(specs[i].Labels, l)
				}
			}
			return
		}
	}
	w.specs[builder] = append(specs, connect.CheckSpec{Name: spec.Name, Labels: slices.Clone(spec.Labels)})
}

// wantsAny reports whether any of names is wanted of builder.
func (w wants) wantsAny(builder string, names []string) bool {
	for _, s := range w.specs[builder] {
		if slices.Contains(names, s.Name) {
			return true
		}
	}
	return false
}

// checksOf adds rev's checks of scope per (PerReview, or the batch
// default) to w, each to its builder.
func checksOf(w *wants, rev Review, perReview bool, builders []Builder) {
	checksIn(w, rev.Checks, perReview, builders)
}

// checksIn adds the check requirements of reqs of scope per to w, each to
// its builder.
func checksIn(w *wants, reqs []policyscript.Requirement, perReview bool, builders []Builder) {
	for _, c := range CheckRequirements(reqs) {
		if (c.Per == policyscript.PerReview) != perReview {
			continue
		}
		if id, ok := ResolveBuilder(c.Builder, builders); ok {
			w.add(id, connect.CheckSpec{Name: c.Name, Labels: c.Labels})
		}
	}
}

// batchWants is the union of revs' batch checks.
func batchWants(revs []Review, builders []Builder) wants {
	var w wants
	for _, r := range revs {
		checksOf(&w, r, false, builders)
	}
	return w
}

// reviewWants is rev's per-review checks, its advisory ones included.
func reviewWants(rev Review, builders []Builder) wants {
	var w wants
	checksOf(&w, rev, true, builders)
	checksIn(&w, rev.Advisory, true, builders)
	return w
}

// advisoryWants is rev's advisory batch checks, asked on its own tip.
func advisoryWants(rev Review, builders []Builder) wants {
	var w wants
	checksIn(&w, rev.Advisory, false, builders)
	return w
}

// merge is sends with more added: a send to a builder and target sends
// already has takes the checks it lacks, so each builder still gets one
// request per target.
func merge(sends, more []Send) []Send {
	for _, m := range more {
		i := slices.IndexFunc(sends, func(s Send) bool { return s.Builder == m.Builder && s.Target == m.Target })
		if i < 0 {
			sends = append(sends, m)
			continue
		}
		for _, c := range m.Checks {
			if !slices.ContainsFunc(sends[i].Checks, func(x connect.CheckSpec) bool { return x.Name == c.Name }) {
				sends[i].Checks = append(sends[i].Checks, c)
			}
		}
	}
	return sends
}

// sendsFor are the requests that ask w of each builder on target, less
// what a request in asked already lists for that builder and target. A
// request whose send failed for good asked nothing, so its checks are
// sent again.
func sendsFor(w wants, target connect.Target, asked func(builder string) []Request) []Send {
	var out []Send
	for _, b := range w.order {
		var have []string
		for _, r := range asked(b) {
			if !r.Failed {
				have = append(have, r.Checks...)
			}
		}
		var missing []connect.CheckSpec
		for _, s := range w.specs[b] {
			if !slices.Contains(have, s.Name) {
				missing = append(missing, s)
			}
		}
		if len(missing) > 0 {
			out = append(out, Send{Builder: b, Target: target, Checks: missing})
		}
	}
	return out
}

// Land is what a land through landing (the reviews it merges, bottom
// first) asks for besides what the ready line asks: the batch checks of
// the landing reviews on the top one's tip, less what requested asks
// there already.
func Land(stack string, landing []Review, builders []Builder, requested []Request) []Send {
	if len(landing) == 0 {
		return nil
	}
	for _, r := range landing {
		if r.Failed {
			return nil
		}
	}
	top := landing[len(landing)-1]
	target := connect.Target{Kind: connect.TargetBatch, SHA: top.Tip, Stack: stack}
	return sendsFor(batchWants(landing, builders), target, func(b string) []Request {
		return matching(requested, func(r Request) bool {
			return r.Builder == b && r.Target == connect.TargetBatch && r.SHA == top.Tip
		})
	})
}

func matching(reqs []Request, keep func(Request) bool) []Request {
	var out []Request
	for _, r := range reqs {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

// Compute is the plan for st: the batch checks of the ready reviews on
// the line's tip, each ready review's per-review checks on its range and
// its advisory ones on its own tip or range, less what is asked already, and the cancel of every unfinished request
// no target wants.
func Compute(st Stack) Plan {
	ready := min(max(st.Ready, 0), len(st.Reviews))
	held := min(max(st.Held, ready), len(st.Reviews))
	var plan Plan
	plan.Sends = append(plan.Sends, Land(st.Name, st.Reviews[:ready], st.Builders, st.Requested)...)
	for _, rev := range st.Reviews[:ready] {
		if rev.Failed {
			continue
		}
		target := connect.Target{Kind: connect.TargetReview, Review: rev.ID, Base: rev.Base, SHA: rev.Tip, Stack: st.Name}
		plan.Sends = append(plan.Sends, sendsFor(reviewWants(rev, st.Builders), target, func(b string) []Request {
			return matching(st.Requested, func(r Request) bool {
				return r.Builder == b && r.Target == connect.TargetReview && r.Review == rev.ID && sameDiff(rev, r.SHA)
			})
		})...)
		own := connect.Target{Kind: connect.TargetBatch, SHA: rev.Tip, Stack: st.Name}
		plan.Sends = merge(plan.Sends, sendsFor(advisoryWants(rev, st.Builders), own, func(b string) []Request {
			return matching(st.Requested, func(r Request) bool {
				return r.Builder == b && r.Target == connect.TargetBatch && r.SHA == rev.Tip
			})
		}))
	}
	kept := st.Reviews[:held]
	for _, r := range st.Requested {
		if !r.Finished && !wanted(r, kept, st.Builders) {
			plan.Cancels = append(plan.Cancels, r.ID)
		}
	}
	return plan
}

// sameDiff reports whether a per-review request on sha is on rev's
// current diff: its tip, or an earlier tip only rebases followed.
func sameDiff(rev Review, sha string) bool {
	return sha == rev.Tip || slices.Contains(rev.SameDiff, sha)
}

// wanted reports whether a target of kept (the ready reviews, and those a
// move down can still give back) wants any check r lists of r's builder:
// for a batch request, the union of the batch checks up to the kept
// review whose tip it is on, or that review's advisory ones; for a per-review one, its review's
// per-review checks while the request is on the review's diff. A review
// whose script failed may want anything.
func wanted(r Request, kept []Review, builders []Builder) bool {
	switch r.Target {
	case connect.TargetBatch:
		for i, rev := range kept {
			if rev.Tip != r.SHA {
				continue
			}
			if !rev.Failed && advisoryWants(rev, builders).wantsAny(r.Builder, r.Checks) {
				return true
			}
			if slices.ContainsFunc(kept[:i+1], func(x Review) bool { return x.Failed }) {
				return true
			}
			if batchWants(kept[:i+1], builders).wantsAny(r.Builder, r.Checks) {
				return true
			}
		}
	case connect.TargetReview:
		for _, rev := range kept {
			if rev.ID != r.Review || !sameDiff(rev, r.SHA) {
				continue
			}
			return rev.Failed || reviewWants(rev, builders).wantsAny(r.Builder, r.Checks)
		}
	}
	return false
}
