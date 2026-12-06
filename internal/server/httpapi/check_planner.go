package httpapi

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checkplan"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/policyevals"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Evaluation on push and the check planner
// (docs/design/2026-12-05-policy-star-checks.md, decisions 3, 4, 5, 7 and
// 11, and Which commit, and when). A stack push, a move of its ready line,
// a new result of a per-review check and a finding's dismissal or restore
// queue the stack (policyevals); the policy-eval job runs policy.star on
// every open review of it through the script memo, so a later read finds
// the verdicts made, and hands what they want to the planner
// (checkplan.Compute), whose sends go out through RequestChecks and whose
// cancels through CancelChecks. LGTMs queue nothing: the script never
// reads them. A land asks for its own batch checks on its top tip when
// they are missing (requestLandChecks).

// WithPolicyEvals wires the queue of stacks to evaluate again.
func (s *Server) WithPolicyEvals(st *policyevals.Store) {
	s.policyEvals = st
	if s.policyEvalWake == nil {
		s.policyEvalWake = make(chan struct{}, 1)
	}
	st.OnEnqueue(s.wakePolicyEvals)
}

func (s *Server) wakePolicyEvals() {
	select {
	case s.policyEvalWake <- struct{}{}:
	default:
	}
}

// queuePolicyEval asks the policy-eval job to evaluate branch of rec
// again. Best effort: a failure is logged, and the next event or read
// catches up.
func (s *Server) queuePolicyEval(ctx context.Context, rec *registry.Repo, branch string) {
	if s.policyEvals == nil || rec == nil || branch == "" {
		return
	}
	if err := s.policyEvals.Enqueue(ctx, rec.ID, branch); err != nil {
		log.WarnContext(ctx, "policy: queue an evaluation", "repo", rec.QualifiedName(), "branch", branch, "err", err)
	}
}

// policyEvalBatch caps the stacks one pass of the job claims.
const policyEvalBatch = 16

// policyEvalWorkers is how many stacks the job evaluates at once: half the
// process's evaluation slots (policyscript.MaxConcurrent), so page reads
// that miss the memo still find one free.
const policyEvalWorkers = max(1, policyscript.MaxConcurrent/2)

// StartPolicyEvals runs the policy-eval job: every 3 seconds, and at once
// when this process queues a stack (the hook socket's pushes queue from
// its own node and wait for the interval). No-op without the queue.
func (s *Server) StartPolicyEvals(ctx context.Context) {
	if s.policyEvals == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name: "policy-eval", Scope: jobs.Cluster, Interval: 3 * time.Second, Wake: s.policyEvalWake,
		Run: s.runPolicyEvals,
	})
}

// runPolicyEvals evaluates every due stack it can claim, policyEvalWorkers
// at a time.
func (s *Server) runPolicyEvals(ctx context.Context) {
	for {
		batch, err := s.policyEvals.Claim(ctx, policyEvalBatch)
		if err != nil {
			log.WarnContext(ctx, "policy: claim evaluations", "err", err)
			return
		}
		sem := make(chan struct{}, policyEvalWorkers)
		var wg sync.WaitGroup
		for _, e := range batch {
			sem <- struct{}{}
			wg.Add(1)
			go func(e policyevals.Eval) {
				defer func() { <-sem; wg.Done() }()
				var next time.Time
				if rec, ok := s.repoByID(ctx, e.RepoID); ok {
					var err error
					if next, err = s.EvaluateStack(ctx, rec, e.Stack); err != nil {
						log.WarnContext(ctx, "policy: evaluate a stack", "repo", rec.QualifiedName(), "branch", e.Stack, "err", err)
					}
				}
				if err := s.policyEvals.Finish(ctx, e, next); err != nil {
					log.WarnContext(ctx, "policy: finish an evaluation", "branch", e.Stack, "err", err)
				}
			}(e)
		}
		wg.Wait()
		if len(batch) < policyEvalBatch {
			return
		}
	}
}

// lockPlan takes the planner's lock on branch of rec, on every server
// (cirequests.Store.LockStack): the policy-eval job, a land's request of
// its checks and the Run checks and gs review ci endpoints plan a stack
// one at a time, each from the stack as it stands once it holds the lock.
func (s *Server) lockPlan(ctx context.Context, rec *registry.Repo, branch string) (func(), error) {
	return s.ciRequests.LockStack(ctx, rec.ID, branch)
}

// maxStackRequests caps the check requests one plan reads of a stack.
const maxStackRequests = 500

// EvaluateStack runs policy.star on every open review of branch of rec,
// through the script memo, and plans the stack's checks
// (checkplan.Compute): it sends what is missing and cancels what no
// target wants. It answers when to evaluate the stack again: the end of a
// move down's undo window when the plan held cancels for it, zero
// otherwise. An outside contribution's code (a contributor's lane, a pull
// request from a fork) runs on the repo's builders only as far as a
// maintainer approved it (approvedReady), and gets no advisory checks. An
// archived repo plans nothing, nor does a policy that can't be read or is
// broken (a review whose script fails starts no checks, and its runs are
// left alone).
func (s *Server) EvaluateStack(ctx context.Context, rec *registry.Repo, branch string) (time.Time, error) {
	_, next, err := s.planStack(ctx, rec, branch)
	return next, err
}

// planStack is EvaluateStack, answering also the requests it made.
func (s *Server) planStack(ctx context.Context, rec *registry.Repo, branch string) ([]cirequests.CheckRequest, time.Time, error) {
	if !s.plansChecks(rec) {
		return nil, time.Time{}, nil
	}
	// The stack is read, its scripts run and the plan sent under one lock,
	// so a plan never cancels what a plan of a newer read asked for.
	unlock, err := s.lockPlan(ctx, rec, branch)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer unlock()
	return s.planLocked(ctx, rec, branch)
}

// plansChecks reports whether this server plans rec's checks: it keeps check
// requests and builders, and rec is not archived.
func (s *Server) plansChecks(rec *registry.Repo) bool {
	return rec != nil && !rec.Archived() && s.reviewWrites != nil && s.ciRequests != nil && s.integrations != nil
}

// planLocked is planStack for a caller that holds branch's planner lock
// (lockPlan), so what it wrote before the plan, a lane's CI approval, is
// what the plan reads.
func (s *Server) planLocked(ctx context.Context, rec *registry.Repo, branch string) ([]cirequests.CheckRequest, time.Time, error) {
	if !s.plansChecks(rec) {
		return nil, time.Time{}, nil
	}
	f, err := s.loadPolicyFile(ctx, rec)
	if err != nil || f.Invalid != nil || f.Unavailable != nil {
		return nil, time.Time{}, err
	}
	rs, err := s.reviewWrites.ReadyReviews(ctx, repoID(rec), branch)
	if err != nil {
		return nil, time.Time{}, err
	}
	revs := make([]*store.Review, len(rs.Reviews))
	for i := range rs.Reviews {
		revs[i] = &rs.Reviews[i]
	}
	plan := checkplan.Stack{Name: branch, Ready: rs.Ready, Held: rs.Held(s.planClock())}
	ready, gated, err := s.approvedReady(ctx, rec, branch, revs, plan.Ready)
	if err != nil {
		return nil, time.Time{}, err
	}
	if gated || ready != plan.Ready {
		plan.Ready, plan.Held = ready, ready
	}
	var scripts reviewScripts
	if f.HasScript() {
		prAuthors := reviewpolicy.NewPRAuthors(s.users).WithReviews(s.reviewLoader(repoID(rec)))
		scripts = s.reviewsScripts(ctx, rec, f, prAuthors, revs)
		scripts.prime(ctx, f, revs)
	}
	for i, rev := range revs {
		// Without a script on the base nothing is wanted, but a ready
		// review that adds the first policy.star asks for its checks as
		// advisory (decision 17).
		res, err := policyscript.Result{}, error(nil)
		if f.HasScript() {
			res, err = scripts.result(rev)
		}
		pr := planReview(rev, res, err)
		if i < max(plan.Ready, plan.Held) && !pr.Failed && !gated {
			pr.Advisory = advisoryRequirements(s.AdvisoryChecks(ctx, rec, rev))
		}
		plan.Reviews = append(plan.Reviews, pr)
	}
	for i, rev := range revs {
		if pr := &plan.Reviews[i]; pr.Base == "" && pr.Tip != "" {
			pr.Base = s.reviewDiffBase(ctx, rec, rev, pr.Tip)
		}
	}
	if plan.Builders, err = s.planBuilders(ctx, rec); err != nil {
		return nil, time.Time{}, err
	}
	if plan.Requested, err = s.planRequested(ctx, rec, branch); err != nil {
		return nil, time.Time{}, err
	}
	out := checkplan.Compute(plan)
	sent := s.sendPlan(ctx, rec, out.Sends)
	for _, id := range out.Cancels {
		if _, err := s.CancelChecks(ctx, id); err != nil {
			log.WarnContext(ctx, "policy: cancel a check request", "repo", rec.QualifiedName(), "request", id, "err", err)
		}
	}
	if plan.Held > plan.Ready {
		return sent, rs.LoweredAt.Add(store.ReadyUndoWindow + time.Second), nil
	}
	return sent, time.Time{}, nil
}

// approvedReady is how many of branch's open reviews revs, from the
// bottom, may have checks requested, given ready, the count the ready
// line makes ready; gated reports an outside contribution's stack. A
// contributor's lane, or a pull request from a fork, runs code nobody in
// the repo wrote with the repo's builders and secrets, so only what a
// maintainer approved counts as ready (lane CI approval, laneci): the
// reviews up to the highest one whose approval stands on its current tip.
// The ones below it are its ancestors, code the maintainer saw. A push
// moves the tip past the approval and needs a new one. A pull request
// from the repo itself is always ready (store.ReadyFlags). Any other
// stack follows its ready line.
func (s *Server) approvedReady(ctx context.Context, rec *registry.Repo, branch string, revs []*store.Review, ready int) (int, bool, error) {
	pr := slices.ContainsFunc(revs, func(r *store.Review) bool { return r.Origin == githubinbound.OriginGitHubPR })
	if !refs.IsLaneKey(branch) && !pr {
		return ready, false, nil
	}
	if pr && !refs.IsLaneKey(branch) {
		fork, err := s.prFromFork(ctx, rec, revs[0].ReviewID)
		if err != nil {
			return 0, true, err
		}
		if !fork {
			return len(revs), false, nil
		}
	}
	if s.laneCI == nil {
		return 0, true, nil
	}
	n := 0
	for i, rev := range revs {
		if len(rev.Patchsets) == 0 {
			continue
		}
		a, ok, err := s.laneCI.Get(ctx, rec.ID, rev.ReviewID, rev.Patchsets[len(rev.Patchsets)-1].TipSHA)
		if err != nil {
			return 0, true, err
		}
		if ok && a.Live() {
			n = i + 1
		}
	}
	return n, true, nil
}

// planReview is rev as the planner reads it, with its evaluation's result
// res, or err when its script failed or could not run.
func planReview(rev *store.Review, res policyscript.Result, err error) checkplan.Review {
	out := checkplan.Review{ID: rev.ReviewID, Failed: err != nil}
	if n := len(rev.Patchsets); n > 0 {
		ps := rev.Patchsets[n-1]
		out.Base, out.Tip = ps.BaseSHA, ps.TipSHA
		out.SameDiff = store.SameDiffTips(rev, ps.TipSHA)
	} else {
		out.Failed = true
	}
	if err == nil {
		out.Checks = checkplan.CheckRequirements(res.Requirements)
	}
	return out
}

// reviewDiffBase is the base of a bottom review's diff at tip, whose
// patchset records none: the merge-base of tip and the stack's base
// branch, as the review's diff resolves it (gitserver.DiffRange). A
// per-review request names it as its range's start. "" when it can't be
// read.
func (s *Server) reviewDiffBase(ctx context.Context, rec *registry.Repo, rev *store.Review, tip string) string {
	if s.history == nil || s.diffs == nil {
		return ""
	}
	branch := cmp.Or(rev.BaseBranch, rec.BaseBranch())
	head, err := s.history.ResolveCommit(ctx, rec.RepoID(), "refs/heads/"+branch)
	if err != nil {
		log.WarnContext(ctx, "policy: resolve a stack's base branch", "repo", rec.QualifiedName(), "branch", branch, "err", err)
		return ""
	}
	base, found, err := s.diffs.MergeBase(ctx, rec.RepoID(), tip, head)
	if err != nil || !found {
		log.WarnContext(ctx, "policy: a bottom review's diff base", "repo", rec.QualifiedName(), "review", rev.ReviewID, "found", found, "err", err)
		return ""
	}
	return base
}

// advisoryRequirements are specs, a review's advisory checks
// (AdvisoryChecks), as the check() requirements the planner asks for.
func advisoryRequirements(specs []checkpolicy.Spec) []policyscript.Requirement {
	var out []policyscript.Requirement
	for _, sp := range specs {
		r := policyscript.Requirement{Kind: policyscript.KindCheck, Name: sp.Name, Builder: sp.Builder, Labels: sp.Labels}
		if sp.PerReview() {
			r.Per = policyscript.PerReview
		}
		out = append(out, r)
	}
	return out
}

// planBuilders are rec's builders as the planner names them.
func (s *Server) planBuilders(ctx context.Context, rec *registry.Repo) ([]checkplan.Builder, error) {
	ins, err := s.integrations.Builders(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	out := make([]checkplan.Builder, 0, len(ins))
	for _, in := range ins {
		out = append(out, checkplan.Builder{ID: in.ID, Name: in.Name})
	}
	return out, nil
}

// planRequested are branch's check requests that were not cancelled, each
// marked finished when its deadline passed, its send failed for good (and
// then failed too: it asked nothing), or every check it lists has a final
// result.
func (s *Server) planRequested(ctx context.Context, rec *registry.Repo, branch string) ([]checkplan.Request, error) {
	reqs, err := s.ciRequests.CheckRequestsForStack(ctx, rec.ID, branch, maxStackRequests)
	if err != nil {
		return nil, err
	}
	var open []string
	for _, r := range reqs {
		if r.ExpiredAt.IsZero() && r.State != cirequests.StateFailed {
			open = append(open, r.ID)
		}
	}
	var results map[string][]checks.Result
	if st := s.checkResults(); st != nil && len(open) > 0 {
		if results, err = st.ResultsForRequests(ctx, open); err != nil {
			return nil, err
		}
	}
	out := make([]checkplan.Request, 0, len(reqs))
	for _, r := range reqs {
		pr := checkplan.Request{ID: r.ID, Builder: r.IntegrationID, Target: r.Target, Review: r.ReviewID, SHA: r.SHA,
			Finished: !slices.Contains(open, r.ID), Failed: r.State == cirequests.StateFailed}
		done := 0
		for _, c := range r.Checks {
			pr.Checks = append(pr.Checks, c.Name)
			if slices.ContainsFunc(results[r.ID], func(x checks.Result) bool { return x.CheckName == c.Name && x.Finished() }) {
				done++
			}
		}
		if len(r.Checks) > 0 && done == len(r.Checks) {
			pr.Finished = true
		}
		out = append(out, pr)
	}
	return out, nil
}

// sendPlan makes each request of sends. A builder that refuses (broken,
// removed, of a kind this server can't run) is logged; the checks it was
// asked for show as unmet until it is fixed and the stack is evaluated
// again.
func (s *Server) sendPlan(ctx context.Context, rec *registry.Repo, sends []checkplan.Send) []cirequests.CheckRequest {
	var out []cirequests.CheckRequest
	for _, send := range sends {
		r, err := s.RequestChecks(ctx, rec, send.Builder, send.Target, send.Checks)
		if err != nil {
			log.WarnContext(ctx, "policy: request checks", "repo", rec.QualifiedName(), "builder", send.Builder,
				"target", send.Target.Kind, "sha", send.Target.SHA, "err", err)
			continue
		}
		out = append(out, r)
	}
	return out
}

// requestLandChecks is the land's half of the planner: when a land with a
// policy.star in force is refused checks_missing, it asks for the landing
// reviews' batch checks on the land's top tip, which a land below the
// ready line is the first to want (checkplan.Land), and turns the refusal
// into checks_started when those checks are now asked for, so gs submit
// waits for them. scripts are the landing reviews' memoized script funcs.
// A contributor's lane or a pull request's review asks for nothing here:
// their code runs on the repo's builders only through an owner's
// approval.
func (s *Server) requestLandChecks(ctx context.Context, rec *registry.Repo, f reviewpolicy.File, lp *landing.Plan,
	scripts map[string]func() (policyscript.Result, error), lerr *landing.LandErr) {
	if lerr == nil || lerr.Code != "checks_missing" || !f.HasScript() || lp == nil || len(lp.Landing) == 0 ||
		s.ciRequests == nil || s.integrations == nil || refs.IsLaneKey(lp.Branch) {
		return
	}
	var landing []checkplan.Review
	for _, rev := range lp.Landing {
		if rev.Origin == "github-pr" {
			return
		}
		res, err := policyscript.Result{}, error(nil)
		if fn := scripts[rev.ReviewID]; fn != nil {
			res, err = fn()
		}
		landing = append(landing, planReview(rev, res, err))
	}
	top := landing[len(landing)-1]
	unlock, err := s.lockPlan(ctx, rec, lp.Branch)
	if err != nil {
		log.WarnContext(ctx, "land: lock the stack's plan", "repo", rec.QualifiedName(), "err", err)
		return
	}
	defer unlock()
	builders, err := s.planBuilders(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "land: read builders", "repo", rec.QualifiedName(), "err", err)
		return
	}
	requested, err := s.planRequested(ctx, rec, lp.Branch)
	if err != nil {
		log.WarnContext(ctx, "land: read check requests", "repo", rec.QualifiedName(), "err", err)
		return
	}
	sent := s.sendPlan(ctx, rec, checkplan.Land(lp.Branch, landing, builders, requested))
	missing := stringsDetail(lerr.Details["checks"])
	asked := slices.ContainsFunc(sent, func(r cirequests.CheckRequest) bool {
		return slices.ContainsFunc(r.Checks, func(c connect.CheckSpec) bool { return slices.Contains(missing, c.Name) })
	}) || slices.ContainsFunc(requested, func(r checkplan.Request) bool {
		return !r.Finished && r.Target == connect.TargetBatch && r.SHA == top.Tip &&
			slices.ContainsFunc(r.Checks, func(c string) bool { return slices.Contains(missing, c) })
	})
	if !asked {
		return
	}
	lerr.Code, lerr.Msg = "checks_started", "required checks had not run on this commit; requested them"
	lerr.Details["tip_sha"] = top.Tip
	lerr.Details["required_action"] = "wait for the checks to pass, then land again"
}

// planAfterResult queues the stack of check request id's review when the
// request is per-review: review(r) reads its result, so the review's
// verdict, and what it asks for, may follow. A batch result is read by no
// script, and a cancelled request's last word (a person's cancel) asks for
// nothing again.
func (s *Server) planAfterResult(ctx context.Context, rec *registry.Repo, id string) {
	if s.policyEvals == nil || s.ciRequests == nil {
		return
	}
	r, ok, err := s.ciRequests.GetCheckRequest(ctx, id)
	if err != nil || !ok || r.Target != connect.TargetReview || r.Cancelled() {
		return
	}
	s.queuePolicyEval(ctx, rec, r.Stack)
}

// reviewRequests are the unfinished check requests of rec's stack branch
// that test reviewID's code, the ones a cancel of its checks stops:
// reviewID's own per-review requests, and the stack's batch requests on
// any tip but one in below, the tips of the reviews under reviewID (a
// batch there tests only those). Every builder's, whatever its kind.
func (s *Server) reviewRequests(ctx context.Context, rec *registry.Repo, branch, reviewID string, below []string) ([]cirequests.CheckRequest, error) {
	if s.ciRequests == nil || s.integrations == nil || branch == "" {
		return nil, nil
	}
	requested, err := s.planRequested(ctx, rec, branch)
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, r := range requested {
		if r.Finished {
			continue
		}
		if (r.Target == connect.TargetBatch && !slices.Contains(below, r.SHA)) || (r.Target == connect.TargetReview && r.Review == reviewID) {
			live[r.ID] = true
		}
	}
	if len(live) == 0 {
		return nil, nil
	}
	reqs, err := s.ciRequests.CheckRequestsForStack(ctx, rec.ID, branch, maxStackRequests)
	if err != nil {
		return nil, err
	}
	out := reqs[:0]
	for _, r := range reqs {
		if live[r.ID] {
			out = append(out, r)
		}
	}
	return out, nil
}

// tipsBelow are the tips of the reviews under reviewID in m, a stack's
// manifest, bottom first.
func tipsBelow(m *manifest.Manifest, reviewID string) []string {
	var out []string
	if m == nil {
		return nil
	}
	for _, row := range m.Reviews {
		if row.ReviewID == reviewID {
			break
		}
		out = append(out, row.TipSHA)
	}
	return out
}

// cancelReviewRequests cancels the check requests testing reviewID
// (reviewRequests) through CancelChecks, and answers each as a cancelled
// run. A cancel queues no evaluation: the checks are asked for again by
// Run checks, or by the stack's next push or move of its ready line.
func (s *Server) cancelReviewRequests(ctx context.Context, rec *registry.Repo, branch, reviewID string, below []string) ([]cancelledRun, error) {
	reqs, err := s.reviewRequests(ctx, rec, branch, reviewID, below)
	if err != nil || len(reqs) == 0 {
		return nil, err
	}
	builders, err := s.integrations.Builders(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	var out []cancelledRun
	for _, r := range reqs {
		if _, err := s.CancelChecks(ctx, r.ID); err != nil {
			return out, err
		}
		entry := cancelledRun{Event: r.Target, Branch: branch, Integration: r.IntegrationID, ExternalID: r.ExternalID, URL: r.URL, Status: "running"}
		if r.State == cirequests.StatePending {
			entry.Status = "queued"
		}
		for _, b := range builders {
			if b.ID == r.IntegrationID {
				entry.Kind, entry.Name = b.Kind, b.Name
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// planClock is the planner's now.
func (s *Server) planClock() time.Time {
	if s.planNow != nil {
		return s.planNow()
	}
	return time.Now()
}
