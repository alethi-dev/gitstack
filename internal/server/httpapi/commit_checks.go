package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/findings"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/pushpolicy"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// GET /api/v1/repos/{ns}/{name}/commits/{sha}/checks reads a commit's CI:
// the verdict of the base branch's required checks on it, one row per
// required check, and the other checks reported on it, the way the review
// bar shows a review's tip. Anyone who can read the repo may call it, and
// so may any of the repo's integration tokens, whatever their scopes (a
// token can already fetch the code). gs checks reads it.
//
//	{"sha": "...", "state": "success|pending|failure|missing|disabled",
//	 "required": [{"name", "state", "url", "summary", "carried_from"}], "optional": [...],
//	 "requested": [{"name", "builder", "request", "target", "ref", "review",
//	   "state", "outcome", "summary", "url", "on_fail"}],
//	 "policy_broken": [{"ref", "sha", "error", "line", "source", "path",
//	   "policy_sha", "review", "current"}]}
//
// A required or optional row's state is passing, failing, running or
// missing. requested are the checks GitStack asked a builder to run on the
// commit (a review's, a batch's or a push(p)'s request): state is
// requested, running, done (outcome pass, fail or skipped), error or
// cancelled, and on_fail is a push(p) check's on_fail ("revert"). gs checks
// reads both lists.
//
// policy_broken lists each ref whose push(p) failed on this commit: nothing
// ran on it for that ref and nothing reverts it (policyBrokenOn).
//
// With a policy.star on the base, required checks are per review, so a
// commit's are those of the land it came in through (the landed review's
// LandedChecks, commitChecksPolicy), each met only by a requested result
// on the commit (decision 8). A commit no land brought in that is an open
// review's latest tip is judged as its review page judges it, by the
// checks a land through the review needs; any other has none, and its
// state is disabled. A run no request asked for is an optional row,
// information only. A squash or rebase land's commit was never checked
// itself: its required rows carry the land's results from the reviewed
// tip they ran on, each naming that commit as carried_from, while
// requested lists only what ran on the commit itself (a push(p)'s
// checks), so the two never mix.

func (s *Server) handleCommitChecks(w http.ResponseWriter, r *http.Request) {
	sha := chi.URLParam(r, "sha")
	if !store.ValidSHA(sha) {
		writeErr(w, 400, "bad_request", "sha must be a full, lowercase commit id")
		return
	}
	rec := ctxRepo(r)
	found, err := s.commitInRepo(r.Context(), rec, sha)
	if err != nil {
		writeInternalErr(r.Context(), w, "commit_checks", err)
		return
	}
	if !found {
		writeErr(w, 404, "unknown_commit", "this repository has no commit "+sha)
		return
	}
	policy, err := s.commitChecksPolicy(r.Context(), rec, sha)
	if err != nil {
		writeInternalErr(r.Context(), w, "commit_checks_policy", err)
		return
	}
	br, err := s.requestedFor(r.Context(), rec, []string{sha}, policy)
	if err != nil {
		writeInternalErr(r.Context(), w, "checks_state", err)
		return
	}
	result, reported, err := s.reviewTipChecks(r.Context(), rec, policy, sha, br)
	if err != nil {
		writeInternalErr(r.Context(), w, "commit_checks", err)
		return
	}
	sum := aggregate.SummarizeChecks(policy, result, reported)
	var evals []pushpolicy.Evaluation
	if s.pushPolicy != nil {
		if evals, err = s.pushPolicy.ForCommit(r.Context(), rec.ID, sha); err != nil {
			writeInternalErr(r.Context(), w, "commit_checks_push", err)
			return
		}
	}
	requested, err := s.requestedChecks(r.Context(), rec, sha, evals)
	if err != nil {
		writeInternalErr(r.Context(), w, "commit_checks_requested", err)
		return
	}
	broken, err := s.policyBrokenOn(r.Context(), rec, evals)
	if err != nil {
		writeInternalErr(r.Context(), w, "commit_checks_policy_broken", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sha": sha, "state": sum.State, "required": sum.Required, "optional": sum.Optional,
		"requested": requested, "policy_broken": broken})
}

// requestedCheck is one check of a request GitStack sent a builder for a
// commit.
type requestedCheck struct {
	Name string `json:"name"`
	// Builder is the builder's name ("" when it was removed since).
	Builder string `json:"builder"`
	Request string `json:"request"`
	// Target is connect.TargetReview, TargetBatch or TargetPush; Ref is
	// the target's ref and Review a review target's review.
	Target string `json:"target"`
	Ref    string `json:"ref,omitempty"`
	Review string `json:"review,omitempty"`
	// State is policyscript.CheckRequested, CheckRunning, CheckDone,
	// CheckError or CheckCancelled; Outcome is a done check's outcome.
	State   string `json:"state"`
	Outcome string `json:"outcome,omitempty"`
	Summary string `json:"summary,omitempty"`
	URL     string `json:"url,omitempty"`
	// OnFail is a push(p) check's on_fail ("revert").
	OnFail string `json:"on_fail,omitempty"`
}

// requestedChecks are the checks of every request sent for commit sha in
// rec, newest request first, with each one's newest result; evals are
// sha's push(p) evaluations, for each push check's on_fail.
func (s *Server) requestedChecks(ctx context.Context, rec *registry.Repo, sha string, evals []pushpolicy.Evaluation) ([]requestedCheck, error) {
	out := []requestedCheck{}
	if s.ciRequests == nil {
		return out, nil
	}
	reqs, err := s.ciRequests.CheckRequestsForRepoCommit(ctx, rec.ID, sha)
	if err != nil || len(reqs) == 0 {
		return out, err
	}
	ids := make([]string, len(reqs))
	for i, r := range reqs {
		ids[i] = r.ID
	}
	results, err := s.checkResults().ResultsForRequests(ctx, ids)
	if err != nil {
		return nil, err
	}
	builders := map[string]string{}
	if s.integrations != nil {
		ins, err := s.integrations.Builders(ctx, rec.ID)
		if err != nil {
			return nil, err
		}
		for _, in := range ins {
			builders[in.ID] = in.Name
		}
	}
	onFail := map[[2]string]string{}
	for _, e := range evals {
		for _, c := range e.Checks {
			if c.Request != "" && c.OnFail != "" {
				onFail[[2]string{c.Request, c.Name}] = c.OnFail
			}
		}
	}
	for _, r := range reqs {
		newest := map[string]checks.Result{}
		for _, res := range results[r.ID] {
			if old, ok := newest[res.CheckName]; !ok || res.UpdatedAt > old.UpdatedAt {
				newest[res.CheckName] = res
			}
		}
		for _, c := range r.Checks {
			res, found := newest[c.Name]
			got := findings.ScriptResult(r, c.Name, res, found, nil, nil, nil)
			out = append(out, requestedCheck{Name: c.Name, Builder: builders[r.IntegrationID], Request: r.ID, Target: r.Target,
				Ref: r.Ref, Review: r.ReviewID, State: got.State, Outcome: got.Outcome, Summary: got.Summary, URL: got.URL,
				OnFail: onFail[[2]string{r.ID, c.Name}]})
		}
	}
	return out, nil
}

// policyBrokenJSON is one ref whose push(p) failed on a commit: no check
// ran on the commit for it and no failure reverts it. Line is the failing
// line's number in Path (0 when the error names none) and Source its text;
// PolicySHA is the commit whose policy.star failed, and Review the review
// that landed that script, when one did. Current: it is still the ref's
// newest evaluation, so the ref shows "policy broken" now.
type policyBrokenJSON struct {
	Ref       string `json:"ref"`
	SHA       string `json:"sha"`
	Error     string `json:"error"`
	Line      int    `json:"line,omitempty"`
	Source    string `json:"source,omitempty"`
	Path      string `json:"path"`
	PolicySHA string `json:"policy_sha"`
	Review    string `json:"review,omitempty"`
	Current   bool   `json:"current"`
}

// policyBrokenOn lists the refs whose push(p) failed on a commit, one per
// ref, from evals, the commit's evaluations newest first.
func (s *Server) policyBrokenOn(ctx context.Context, rec *registry.Repo, evals []pushpolicy.Evaluation) ([]policyBrokenJSON, error) {
	out := []policyBrokenJSON{}
	seen := map[string]bool{}
	for _, e := range evals {
		if seen[e.Ref] || (e.State != pushpolicy.StateBroken && e.State != pushpolicy.StateDone) {
			continue
		}
		seen[e.Ref] = true
		if e.State != pushpolicy.StateBroken {
			continue
		}
		latest, ok, err := s.pushPolicy.Latest(ctx, rec.ID, e.Ref)
		if err != nil {
			return nil, err
		}
		out = append(out, policyBrokenView(e, ok && latest.ID == e.ID))
	}
	return out, nil
}

func policyBrokenView(e pushpolicy.Evaluation, current bool) policyBrokenJSON {
	return policyBrokenJSON{Ref: e.Ref, SHA: e.Commit, Error: e.Broken.Error, Line: e.Broken.LineNumber(), Source: e.Broken.Line,
		Path: policyscript.Path, PolicySHA: e.PolicySHA, Review: e.ReviewID, Current: current}
}

// commitChecksPolicy is the required-checks policy commit sha is judged
// by: the defaults, or with a policy.star the checks the land that
// brought sha onto its base branch was held to, pinned to requested
// results (File.LandedChecks). A commit no land brought in that is an
// open review's latest tip has the checks a land through that review
// needs, as its review page shows them (reviewChecksPolicy); any other
// has none. When sha is the landed review's own commit but not the commit
// the land was checked on (a squash or rebase land made it, or it is a
// lower review's in a batch), each check carries the land's result from
// the reviewed commits (carryLand); a fast-forward land's top commit is
// the checked tip itself and carries nothing.
func (s *Server) commitChecksPolicy(ctx context.Context, rec *registry.Repo, sha string) (checkpolicy.Policy, error) {
	f, err := s.loadPolicyFile(ctx, rec)
	if err != nil || !f.HasScript() {
		return f.Checks, err
	}
	cr, err := s.reviews.ReviewForCommit(ctx, repoID(rec), sha)
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		open, err := s.openReviewAtTip(ctx, rec, sha)
		if err != nil || open == nil {
			return f.ScriptChecks(nil), err
		}
		return s.reviewChecksPolicy(ctx, rec, open)
	case err != nil:
		return checkpolicy.Policy{}, err
	}
	rev := cr.Record.Review
	p := f.LandedChecks(rev.LandedChecks)
	if !cr.Exact {
		return p, nil
	}
	return s.carryLand(ctx, rec, rev, sha, p)
}

// carryLand is p, the checks rev's land was held to (File.LandedChecks),
// judged on commit judged: each check carries the land's result from the
// reviewed commits the land was checked on other than judged
// (landCarried), marked with the commit and the review it ran on. That is
// a squash or rebase land's own commit, or a lower review's reviewed tip
// in a batch, whose batch checks ran on the land's top tip alone. p is
// returned as it is when judged is the only commit the land was checked
// on, or p asks for no requested result.
func (s *Server) carryLand(ctx context.Context, rec *registry.Repo, rev store.Review, judged string, p checkpolicy.Policy) (checkpolicy.Policy, error) {
	if !p.Requested() {
		return p, nil
	}
	tips, reviews, err := s.landCarried(ctx, rec, rev)
	if err != nil {
		return checkpolicy.Policy{}, err
	}
	var carried, from []string
	for i, sha := range tips {
		if sha != judged {
			carried, from = append(carried, sha), append(from, reviews[i])
		}
	}
	if len(carried) == 0 {
		return p, nil
	}
	p.Specs = slices.Clone(p.Specs)
	for i := range p.Specs {
		p.Specs[i].Review, p.Specs[i].Carried, p.Specs[i].CarriedReviews = rev.ReviewID, carried, from
	}
	return p, nil
}

// landCarried are the reviewed commits rev's land was checked on, in the
// order a landed check reads them (checkpolicy.Spec.Carried), and the
// review each is a tip of: the land's top tip, where its batch checks ran
// (the reviewed tip of the highest review it landed), then rev's own
// reviewed tip and the earlier tips whose diff it kept, where its
// per-review checks ran.
func (s *Server) landCarried(ctx context.Context, rec *registry.Repo, rev store.Review) (tips, reviews []string, err error) {
	top := rev
	if rev.LandID != "" {
		recs, err := s.reviews.ListReviews(ctx, repoID(rec), store.Filter{Repo: rec.QualifiedName(), Branch: rev.BranchName, Status: store.StatusLanded})
		if err != nil {
			return nil, nil, err
		}
		for _, r := range recs {
			if r.Review.LandID == rev.LandID && r.Review.PositionInStack > top.PositionInStack {
				top = r.Review
			}
		}
	}
	add := func(review string, shas ...string) {
		for _, sha := range shas {
			if sha != "" && !slices.Contains(tips, sha) {
				tips, reviews = append(tips, sha), append(reviews, review)
			}
		}
	}
	add(top.ReviewID, reviewedTip(top))
	if own := reviewedTip(rev); own != "" {
		add(rev.ReviewID, own)
		add(rev.ReviewID, store.SameDiffTips(&rev, own)...)
	}
	return tips, reviews, nil
}

// openReviewAtTip is the open review whose latest patchset tip is sha, nil
// when there is none: an earlier patchset's tip is no longer what a land
// through the review would land.
func (s *Server) openReviewAtTip(ctx context.Context, rec *registry.Repo, sha string) (*store.Review, error) {
	open, err := s.reviews.ListReviews(ctx, repoID(rec), store.Filter{Repo: rec.QualifiedName(), Status: store.StatusOpen})
	if err != nil {
		return nil, fmt.Errorf("list open reviews: %w", err)
	}
	for i := range open {
		if reviewedTip(open[i].Review) == sha {
			return &open[i].Review, nil
		}
	}
	return nil, nil
}

// reviewedTip is rev's latest patchset tip, the commit it was reviewed
// and checked at; "" for a review with none.
func reviewedTip(rev store.Review) string {
	if n := len(rev.Patchsets); n > 0 {
		return rev.Patchsets[n-1].TipSHA
	}
	return ""
}
