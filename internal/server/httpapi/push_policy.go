package httpapi

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/autorevert"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/pushpolicy"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// push(p) on ref updates (docs/design/2026-12-05-policy-star-checks.md,
// decisions 2, 14 and 16, and the push(p) section). A ref move queues a
// pushpolicy row (RefsMoved, from the git side's BranchesMoved); the
// push-policy job runs the base branch's push(p) on it through the same
// evaluator and memo as review(r), requests the checks it returns with a
// push target, cancels what an older update of the same ref still runs,
// and records the outcome. push(p) never refuses anything: a script that
// fails runs nothing, and the ref shows "policy broken" until a later
// update evaluates cleanly.

var _ gitcallbacks.PushPolicy = (*Server)(nil)

// WithPushPolicy wires the store of push(p) evaluations. Nil leaves
// push(p) off: no ref update runs it.
func (s *Server) WithPushPolicy(st *pushpolicy.Store) {
	s.pushPolicy = st
	if s.pushWake == nil {
		s.pushWake = make(chan struct{}, 1)
	}
}

// PushPolicyStore is the store of push(p) evaluations, nil when off.
func (s *Server) PushPolicyStore() *pushpolicy.Store { return s.pushPolicy }

// RefsMoved implements gitcallbacks.PushPolicy: it queues e's updates and
// wakes the job.
func (s *Server) RefsMoved(ctx context.Context, rec registry.Repo, e gitserver.BranchesMoved) {
	if s.pushPolicy == nil {
		return
	}
	q := pushpolicy.Queue{Store: s.pushPolicy, Wake: s.wakePushPolicy}
	q.RefsMoved(ctx, rec, e)
}

// wakePushPolicy runs the push-policy job now, on this server when it
// holds the job.
func (s *Server) wakePushPolicy() {
	if s.pushWake == nil {
		return
	}
	select {
	case s.pushWake <- struct{}{}:
	default:
	}
}

// pushPolicyBatch caps the evaluations one pass claims.
const pushPolicyBatch = 20

// StartPushPolicy runs the job that evaluates queued ref updates, every
// 10 seconds and whenever one is queued in this process (the hook
// socket's pushes queue theirs from its own node, and wait for the
// interval). No-op without the store.
func (s *Server) StartPushPolicy(ctx context.Context) {
	if s.pushPolicy == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name: "push-policy", Scope: jobs.Cluster, Interval: 10 * time.Second, Wake: s.pushWake,
		Run: func(ctx context.Context) { s.evaluatePushes(ctx) },
	})
}

// evaluatePushes evaluates every due update it can claim.
func (s *Server) evaluatePushes(ctx context.Context) {
	for {
		batch, err := s.pushPolicy.Claim(ctx, pushPolicyBatch)
		if err != nil {
			log.WarnContext(ctx, "push policy: claim updates", "err", err)
			return
		}
		for _, e := range batch {
			s.evaluatePush(ctx, e)
		}
		if len(batch) < pushPolicyBatch {
			return
		}
	}
}

// pushEvalTimeout bounds one evaluation: its git reads, the script and
// its requests.
const pushEvalTimeout = time.Minute

// evaluatePush runs push(p) on one claimed update and records it. A
// failure that may clear (git, the evaluator or the database unavailable)
// puts it back for later.
func (s *Server) evaluatePush(ctx context.Context, e pushpolicy.Evaluation) {
	ctx, cancel := context.WithTimeout(ctx, pushEvalTimeout)
	defer cancel()
	out, err := s.runPushPolicy(ctx, e)
	if err != nil {
		log.WarnContext(ctx, "push policy: evaluate an update", "repo", e.RepoID, "update", e.String(), "attempt", e.Attempt, "err", err)
		if rerr := s.pushPolicy.Retry(ctx, e, err); rerr != nil {
			log.WarnContext(ctx, "push policy: put an update back", "update", e.String(), "err", rerr)
		}
		return
	}
	if err := s.pushPolicy.Finish(ctx, out); err != nil {
		log.WarnContext(ctx, "push policy: record an update", "update", e.String(), "err", err)
		return
	}
	if out.State == pushpolicy.StateBroken {
		log.InfoContext(ctx, "push policy: push(p) failed; the ref is policy broken", "repo", e.RepoID, "update", e.String(), "err", out.Broken.Error)
	}
	if out.Kind == policyscript.PushBase && out.Commit != "" {
		// A check that reported before the evaluation finished found no
		// revert checks to judge; the watcher looks again now.
		if rec, ok := s.repoByID(ctx, e.RepoID); ok {
			s.autorevertOnChecks(rec.Namespace, rec.Name, out.Commit)
		}
	}
}

// runPushPolicy is e's outcome, or the error that kept it from running.
func (s *Server) runPushPolicy(ctx context.Context, e pushpolicy.Evaluation) (pushpolicy.Evaluation, error) {
	rec, ok := s.repoByID(ctx, e.RepoID)
	if !ok || rec.Archived() {
		e.State = pushpolicy.StateSkipped
		return e, nil
	}
	if newer, err := s.pushPolicy.NewerEvaluated(ctx, e); err != nil {
		return e, err
	} else if newer {
		e.State = pushpolicy.StateSuperseded
		return e, nil
	}
	return s.pushOutcome(ctx, rec, e, false)
}

// pushOutcome runs push(p) on e, an update of rec, and requests the checks
// it returns. onDemand is an evaluation of a superseded update the
// auto-revert search asked for (autorevertPush.Probe): it cancels nothing
// a newer update of the ref runs.
func (s *Server) pushOutcome(ctx context.Context, rec *registry.Repo, e pushpolicy.Evaluation, onDemand bool) (pushpolicy.Evaluation, error) {
	cancelOlder := func(keep []string) {
		if !onDemand {
			s.cancelOlderPushes(ctx, rec, e, keep)
		}
	}
	repo := rec.RepoID()
	commit, err := s.history.ResolveCommit(ctx, repo, e.SHA)
	if errors.Is(err, gitserver.ErrUnknownRev) {
		e.State = pushpolicy.StateSkipped
		return e, nil
	}
	if err != nil {
		return e, err
	}
	e.Commit = commit
	src, policySHA, err := s.pushScript(ctx, rec, e)
	if err != nil {
		return e, err
	}
	e.PolicySHA = policySHA
	if src == nil {
		// No policy.star: nothing runs, and the ref is not broken.
		e.State, e.Checks = pushpolicy.StateDone, nil
		cancelOlder(nil)
		return e, nil
	}
	in, err := s.pushInput(ctx, rec, e)
	if err != nil {
		return e, err
	}
	if in.Reviews, err = s.landedReviews(ctx, rec, e, in.Commits); err != nil {
		return e, err
	}
	res, err := policyscript.RunPush(ctx, src, in)
	var perr *policyscript.Error
	switch {
	case errors.As(err, &perr) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded):
		e.State = pushpolicy.StateBroken
		e.Broken = pushpolicy.Broken{Error: perr.Error(), Pos: perr.Pos, Line: perr.Line}
		e.ReviewID = s.scriptReview(ctx, rec, policySHA)
		cancelOlder(nil)
		return e, nil
	case err != nil:
		return e, err
	}
	e.State = pushpolicy.StateDone
	e.Checks = s.requestPushChecks(ctx, rec, e, res.Requirements)
	var ids []string
	for _, c := range e.Checks {
		if c.Request != "" {
			ids = append(ids, c.Request)
		}
	}
	cancelOlder(ids)
	return e, nil
}

// pushScript is the policy.star e runs and the commit it was read at:
// the base branch's script at the new commit for a base update (at the
// old one when the update deletes the file), else the base branch's tip.
// nil when there is none.
func (s *Server) pushScript(ctx context.Context, rec *registry.Repo, e pushpolicy.Evaluation) ([]byte, string, error) {
	at := e.Commit
	if e.Kind != policyscript.PushBase {
		tip, err := s.history.ResolveCommit(ctx, rec.RepoID(), "refs/heads/"+rec.BaseBranch())
		if errors.Is(err, gitserver.ErrUnknownRev) {
			return nil, "", nil
		}
		if err != nil {
			return nil, "", err
		}
		at = tip
	}
	read := func(rev string) ([]byte, error) {
		files, err := s.settings.ReadConfig(ctx, rec.RepoID(), rev, []string{policyscript.Path})
		if err != nil {
			return nil, err
		}
		return files[policyscript.Path], nil
	}
	src, err := read(at)
	if err != nil {
		return nil, "", err
	}
	if src == nil && e.Kind == policyscript.PushBase && e.Before != "" {
		if src, err = read(e.Before); err != nil {
			return nil, "", err
		}
		at = e.Before
	}
	if src == nil {
		return nil, "", nil
	}
	return src, at, nil
}

// pushInput is what push(p) reads of e: the ref, its old and new commit,
// who moved it, and the commits and files from the old commit (or, for a
// created ref, from where it leaves the base branch) to the new one.
func (s *Server) pushInput(ctx context.Context, rec *registry.Repo, e pushpolicy.Evaluation) (policyscript.PushInput, error) {
	in := policyscript.PushInput{Ref: e.Ref, Kind: e.Kind, Before: e.Before, SHA: e.Commit,
		Pusher: policyscript.Author{Handle: s.pusherHandle(ctx, e.Actor), Agent: e.Agent}}
	base := e.Before
	if base == "" {
		tip, err := s.history.ResolveCommit(ctx, rec.RepoID(), "refs/heads/"+rec.BaseBranch())
		if err == nil {
			if mb, found, err := s.diffs.MergeBase(ctx, rec.RepoID(), tip, e.Commit); err == nil && found {
				base = mb
			}
		}
	}
	facts, ok := s.git.(gitserver.PushFacts)
	if base == "" || base == e.Commit || !ok {
		return in, nil
	}
	change, err := facts.PushChange(ctx, rec.RepoID(), base, e.Commit)
	if err != nil {
		return in, err
	}
	change.Key = "push\x00" + rec.ID + "\x00" + base + "\x00" + e.Commit
	in.Change = change
	return in, nil
}

// landedReviews is p.reviews for e: for a land, the reviews its commits
// (commits, oldest first, else e's commit alone) came in through, lowest
// first, each with its author as r.author reads it; nil for a direct
// push. It reads at most maxLandLookups commits.
func (s *Server) landedReviews(ctx context.Context, rec *registry.Repo, e pushpolicy.Evaluation, commits []policyscript.Commit) ([]policyscript.PushReview, error) {
	if e.Cause != pushpolicy.CauseLand || s.reviews == nil {
		return nil, nil
	}
	shas := make([]string, 0, len(commits))
	for _, c := range commits {
		shas = append(shas, c.SHA)
	}
	if len(shas) == 0 {
		shas = []string{e.Commit}
	}
	shas = shas[:min(len(shas), maxLandLookups)]
	resolve := func(ulid string) (string, string, bool) {
		if s.users == nil {
			return "", "", false
		}
		u, ok := s.users.ByULID(ctx, ulid)
		if !ok || u == nil {
			return "", "", false
		}
		return u.ULID, u.Handle, true
	}
	var out []policyscript.PushReview
	seen := map[string]bool{}
	for _, sha := range shas {
		cr, err := s.reviews.ReviewForCommit(ctx, rec.RepoID(), sha)
		if errors.Is(err, gitserver.ErrReviewNotFound) || errors.Is(err, gitserver.ErrUnknownRev) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rev := cr.Record.Review
		if seen[rev.ReviewID] {
			continue
		}
		seen[rev.ReviewID] = true
		in := reviewpolicy.ScriptInput(&rev, policyscript.Change{}, nil, resolve)
		out = append(out, policyscript.PushReview{ID: rev.ReviewID, Author: in.Author})
		if len(out) == policyscript.MaxPushReviews {
			break
		}
	}
	return out, nil
}

// maxLandLookups caps the commits landedReviews looks up: a rebase land
// of a long stack brings each review's commits.
const maxLandLookups = 5000

// pusherHandle is the handle of the account that moved a ref, "" for the
// server or an integration.
func (s *Server) pusherHandle(ctx context.Context, actor string) string {
	if actor == "" || s.users == nil || strings.Contains(actor, ":") || actor == "server" {
		return ""
	}
	if u, ok := s.users.ByULID(ctx, actor); ok {
		return u.Handle
	}
	return ""
}

// scriptReview is the review that landed the policy.star at commit, ""
// when no review did or it can't be read.
func (s *Server) scriptReview(ctx context.Context, rec *registry.Repo, commit string) string {
	if commit == "" || s.history == nil || s.reviews == nil {
		return ""
	}
	last, found, err := s.history.LastChange(ctx, rec.RepoID(), commit, policyscript.Path)
	if err != nil || !found {
		return ""
	}
	cr, err := s.reviews.ReviewForCommit(ctx, rec.RepoID(), last.SHA)
	if err != nil {
		return ""
	}
	return cr.Record.Review.ReviewID
}

// requestPushChecks requests the checks push(p) returned for e, one
// request per builder, and says for each what was sent. A check naming no
// builder of rec, or a builder that refused it, is recorded with its
// problem and asks for nothing.
func (s *Server) requestPushChecks(ctx context.Context, rec *registry.Repo, e pushpolicy.Evaluation, reqs []policyscript.Requirement) []pushpolicy.Check {
	var out []pushpolicy.Check
	seen := map[string]bool{}
	for _, r := range reqs {
		if r.Kind != policyscript.KindCheck || seen[r.Name] {
			continue
		}
		seen[r.Name] = true
		out = append(out, pushpolicy.Check{Name: r.Name, Builder: r.Builder, OnFail: r.OnFail})
	}
	if len(out) == 0 {
		return nil
	}
	var builders []integrations.Integration
	if s.integrations != nil {
		var err error
		if builders, err = s.integrations.Builders(ctx, rec.ID); err != nil {
			log.WarnContext(ctx, "push policy: list builders", "repo", rec.QualifiedName(), "err", err)
		}
	}
	byBuilder := map[string][]int{}
	var order []string
	for i := range out {
		in, problem := pushBuilder(builders, out[i].Builder)
		if problem != "" {
			out[i].Problem = problem
			continue
		}
		out[i].BuilderID = in.ID
		if _, ok := byBuilder[in.ID]; !ok {
			order = append(order, in.ID)
		}
		byBuilder[in.ID] = append(byBuilder[in.ID], i)
	}
	target := connect.Target{Kind: connect.TargetPush, Ref: e.Ref, Before: e.Before, SHA: e.Commit}
	for _, id := range order {
		var specs []connect.CheckSpec
		for _, i := range byBuilder[id] {
			specs = append(specs, connect.CheckSpec{Name: out[i].Name})
		}
		req, err := s.RequestChecks(ctx, rec, id, target, specs)
		for _, i := range byBuilder[id] {
			if err != nil {
				out[i].Problem = err.Error()
				continue
			}
			out[i].Request = req.ID
		}
		if err != nil {
			log.WarnContext(ctx, "push policy: request checks", "repo", rec.QualifiedName(), "update", e.String(), "builder", id, "err", err)
		}
	}
	return out
}

// pushBuilder is the builder a check's by= names among builders, or the
// only one when by is "", with why there is none.
func pushBuilder(builders []integrations.Integration, by string) (integrations.Integration, string) {
	if by == "" {
		if len(builders) == 1 {
			return builders[0], ""
		}
		if len(builders) == 0 {
			return integrations.Integration{}, "this repo has no builder"
		}
		return integrations.Integration{}, "this repo has more than one builder; name one with by"
	}
	for _, in := range builders {
		if in.Name == by {
			return in, ""
		}
	}
	return integrations.Integration{}, "no builder named " + by
}

// cancelOlderPushes cancels what older updates of e's ref still run: each
// open push request of the ref on another commit, other than keep, whose
// listed checks have not all reported, unless auto-revert waits on that
// commit (Watcher.KeepsBuild). Best effort.
func (s *Server) cancelOlderPushes(ctx context.Context, rec *registry.Repo, e pushpolicy.Evaluation, keep []string) {
	if s.ciRequests == nil {
		return
	}
	open, err := s.ciRequests.OpenPushCheckRequests(ctx, rec.ID, e.Ref)
	if err != nil {
		log.WarnContext(ctx, "push policy: list open push requests", "repo", rec.QualifiedName(), "ref", e.Ref, "err", err)
		return
	}
	var ids []string
	kept := map[string]bool{}
	for _, r := range open {
		if r.SHA == e.Commit || slices.Contains(keep, r.ID) {
			continue
		}
		// Never a run auto-revert waits on: the commit it asks again, the
		// base its search builds, its revert's tip.
		k, seen := kept[r.SHA]
		if !seen {
			k = s.autorevert.KeepsBuild(ctx, rec, r.SHA)
			kept[r.SHA] = k
		}
		if !k {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	finished := map[string]bool{}
	if st := s.checkResults(); st != nil {
		results, err := st.ResultsForRequests(ctx, ids)
		if err != nil {
			log.WarnContext(ctx, "push policy: read older push results", "repo", rec.QualifiedName(), "err", err)
			return
		}
		for _, r := range open {
			done := 0
			for _, res := range results[r.ID] {
				if res.Finished() {
					done++
				}
			}
			finished[r.ID] = len(r.Checks) > 0 && done >= len(r.Checks)
		}
	}
	for _, id := range ids {
		if finished[id] {
			continue
		}
		if _, err := s.CancelChecks(ctx, id); err != nil {
			log.WarnContext(ctx, "push policy: cancel an older push's checks", "repo", rec.QualifiedName(), "request", id, "err", err)
		}
	}
}

// autorevertPush is the watcher's read of push(p) evaluations
// (autorevert.PushChecks), through the store wired at the time of the
// call: none reverts nothing.
type autorevertPush struct{ s *Server }

func (a autorevertPush) RevertChecks(ctx context.Context, repoID, ref, sha string) ([]string, bool, bool, error) {
	if a.s.pushPolicy == nil {
		return nil, false, false, nil
	}
	return a.s.pushPolicy.RevertChecks(ctx, repoID, ref, sha)
}

// Probe runs push(p) on demand on the base branch's update to sha that
// was superseded (a newer update was evaluated first, so it asked for
// nothing), as a cancelled request is run again, so the revert search has
// a result to read there. It records the evaluation in place, so the
// ref's newest evaluation stays the newest, and cancels nothing a newer
// update runs. asked is false when sha has a finished evaluation already,
// none was superseded, or push(p) asked for nothing.
func (a autorevertPush) Probe(ctx context.Context, rec *registry.Repo, sha string) (bool, error) {
	if a.s.pushPolicy == nil {
		return false, nil
	}
	ref := "refs/heads/" + rec.BaseBranch()
	evals, err := a.s.pushPolicy.ForCommit(ctx, rec.ID, sha)
	if err != nil || slices.ContainsFunc(evals, func(e pushpolicy.Evaluation) bool { return e.Ref == ref }) {
		return false, err
	}
	e, ok, err := a.s.pushPolicy.Superseded(ctx, rec.ID, ref, sha)
	if err != nil || !ok {
		return false, err
	}
	out, err := a.s.pushOutcome(ctx, rec, e, true)
	if err != nil {
		return false, err
	}
	if err := a.s.pushPolicy.Finish(ctx, out); err != nil {
		return false, err
	}
	return slices.ContainsFunc(out.Checks, func(c pushpolicy.Check) bool { return c.Request != "" }), nil
}

func (a autorevertPush) BaseBroken(ctx context.Context, repoID, ref string) (bool, error) {
	if a.s.pushPolicy == nil {
		return false, nil
	}
	return a.s.pushPolicy.BaseBroken(ctx, repoID, ref)
}

// RequestedRows reads, per commit, its base evaluation's checks with
// on_fail = "revert" from their own requests' results only
// (autorevert.RequestedRows): the builder each request went to is the only
// one whose report counts. A commit with no finished base evaluation, or
// one asking for no revert check, has no rows.
func (a autorevertPush) RequestedRows(ctx context.Context, rec *registry.Repo, shas []string) (map[string][]checks.Check, error) {
	out := map[string][]checks.Check{}
	if a.s.pushPolicy == nil || a.s.ciRequests == nil || a.s.checkResults() == nil {
		return out, nil
	}
	ref := "refs/heads/" + rec.BaseBranch()
	var kinds map[string]string
	for _, sha := range shas {
		evals, err := a.s.pushPolicy.ForCommit(ctx, rec.ID, sha)
		if err != nil {
			return nil, err
		}
		builders := map[string]string{}
		for _, e := range evals {
			if e.Ref != ref || (e.State != pushpolicy.StateDone && e.State != pushpolicy.StateBroken) {
				continue
			}
			for _, c := range e.Checks {
				if c.OnFail == policyscript.OnFailRevert && c.BuilderID != "" {
					builders[c.Name] = c.BuilderID
				}
			}
			break // the newest evaluation of the commit decides
		}
		if len(builders) == 0 {
			continue
		}
		reqs, err := a.s.ciRequests.CheckRequestsForRepoCommit(ctx, rec.ID, sha)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(reqs))
		for _, r := range reqs {
			if r.Target == connect.TargetPush && r.Ref == ref {
				ids = append(ids, r.ID)
			}
		}
		if len(ids) == 0 {
			continue
		}
		results, err := a.s.checkResults().ResultsForRequests(ctx, ids)
		if err != nil {
			return nil, err
		}
		if kinds == nil {
			kinds = map[string]string{}
			if a.s.integrations != nil {
				ins, err := a.s.integrations.Builders(ctx, rec.ID)
				if err != nil {
					return nil, err
				}
				for _, in := range ins {
					kinds[in.ID] = in.Kind
				}
			}
		}
		out[sha] = autorevert.RequestedRows(sha, ref, builders, kinds, reqs, results)
	}
	return out, nil
}
