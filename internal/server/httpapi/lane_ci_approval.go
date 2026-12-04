package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/cisetup"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/laneci"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/cirun"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Approving CI for a contributor's lane
// (docs/design/2026-11-24-lane-ci-approval.md). A lane's code reaches the
// GitHub mirror, whose workflows run with the repo's secrets, and the
// repo's connected CI services, only when a writer lets it. Before this a
// land was the one way; now a writer may also approve CI on one tip of a
// lane review (gs review ci, Approve CI), which runs it as the land would
// and lands nothing. The approval is recorded (package laneci), covers that
// tip alone, and a cancel withdraws it. Automerge never approves.

// laneCIApprovalMsg is the refusal for anyone but a writer.
const laneCIApprovalMsg = "a maintainer approves CI for a contributor's lane"

// requireCIApprover is requirePerm(PermWrite) for POST .../reviews/{id}/ci,
// except that a signed-in caller without write asking about a review on a
// contributor's lane is refused with lane_ci_approval, which says who can.
func (s *Server) requireCIApprover(next http.Handler) http.Handler {
	write := s.requirePerm(authz.PermWrite)(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := ctxUser(r)
		if u == nil || authz.CanWrite(u, ctxRepo(r)) {
			write.ServeHTTP(w, r)
			return
		}
		if key, ok, _ := reviewStack(s, r); ok && refs.IsLaneKey(key) {
			writeErr(w, 403, "lane_ci_approval", laneCIApprovalMsg)
			return
		}
		write.ServeHTTP(w, r)
	})
}

// maxCIFiles bounds the CI files a response lists: a few name the change,
// and a lane rewriting hundreds of them is listed as its first ones.
const maxCIFiles = 50

// laneCIFiles lists the files rev's latest tip changes against its base
// branch (from where the lane left it, the merge-base) that CI setup
// reads: what an approved run executes in the contributor's version. A
// rename counts by either side.
func (s *Server) laneCIFiles(ctx context.Context, rec *registry.Repo, rev *store.Review) ([]aggregate.CIFile, error) {
	out := []aggregate.CIFile{}
	if len(rev.Patchsets) == 0 || s.diffs == nil {
		return out, nil
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	list, err := s.diffs.FileList(ctx, rec.RepoID(), gitserver.DiffRange{Tip: tip, BaseBranch: cmp.Or(rev.BaseBranch, rec.BaseBranch())})
	if err != nil {
		return nil, err
	}
	for _, f := range list.Files {
		path := f.Path
		if !cisetup.Reads(path) {
			if f.OldPath == "" || !cisetup.Reads(f.OldPath) {
				continue
			}
			path = f.OldPath
		}
		out = append(out, aggregate.CIFile{Path: path, Added: f.Added, Removed: f.Removed})
		if len(out) == maxCIFiles {
			break
		}
	}
	return out, nil
}

// laneApproval is the approval a lane's CI request runs under.
type laneApproval struct {
	approval laneci.Approval
	// fresh: this request recorded it; false for a tip approved before,
	// whose run is asked again.
	fresh    bool
	patchset int
}

// approveLaneCI is the lane half of POST .../reviews/{id}/ci, run before
// any CI is asked for: when reviewID is open on a contributor's lane, or is
// a pull request's review (an outsider's code too, often a fork's, whose
// head GitHub moves under GitHub's rules), it records the caller's approval
// of its latest tip
// (the route gate let only a writer through). tip is the tip the caller saw
// and approves: it must be the review's latest, so a patchset pushed after
// the writer looked is never what runs. With none the answer is
// tip_required; with another tip it is tip_moved, recording nothing. A tip whose approval stands is asked again
// as it is, a rerun of the same approved code. Otherwise, when the lane's
// change touches files CI setup reads, the caller has to say so (confirm),
// or it answers ci_files_changed with the files. ok false means it
// answered; a nil approval means the review is neither a lane's nor a pull
// request's, or is one the normal path refuses (unknown, not open, a repo
// with no CI to run).
func (s *Server) approveLaneCI(w http.ResponseWriter, r *http.Request, rec *registry.Repo, reviewID, tip string, confirm bool) (*laneApproval, bool) {
	ctx := r.Context()
	loaded, err := s.reviews.Review(ctx, rec.RepoID(), reviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		return nil, true
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "load", err)
		return nil, false
	}
	rev := loaded.Review
	pr := rev.Origin == "github-pr"
	if (!refs.IsLaneKey(rev.BranchName) && !pr) || rev.Status != store.StatusOpen || len(rev.Patchsets) == 0 {
		return nil, true
	}
	if !s.ciRunnable(rec) {
		// With no GitHub mirror and no CI service there is nothing to
		// approve: the normal path answers ci_unavailable.
		ints, err := s.repoCIIntegrations(ctx, rec)
		if err != nil {
			writeInternalErr(r.Context(), w, "ci_integrations", err)
			return nil, false
		}
		if len(ints) == 0 {
			return nil, true
		}
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]
	if tip == "" {
		writeErr(w, 400, "tip_required", "say which tip you approve: tip_sha")
		return nil, false
	}
	if tip != ps.TipSHA {
		writeErrDetails(w, 409, "tip_moved", reviewID+" has a new patchset since you looked; approve its latest tip",
			map[string]any{"review_id": reviewID, "tip_sha": ps.TipSHA, "patchset": ps.Num})
		return nil, false
	}
	if a, ok, err := s.laneCI.Get(ctx, rec.ID, reviewID, ps.TipSHA); err != nil {
		writeInternalErr(r.Context(), w, "lane_ci_approval", err)
		return nil, false
	} else if ok && a.Live() {
		return &laneApproval{approval: a, patchset: ps.Num}, true
	}
	files, err := s.laneCIFiles(ctx, rec, &rev)
	if err != nil {
		writeInternalErr(r.Context(), w, "ci_files", err)
		return nil, false
	}
	if len(files) > 0 && !confirm {
		writeErrDetails(w, 409, "ci_files_changed", reviewID+" changes the CI you are about to run",
			map[string]any{"review_id": reviewID, "tip_sha": ps.TipSHA, "files": files,
				"required_action": "read the change to these files, then approve again with confirm_ci_files"})
		return nil, false
	}
	a, fresh, err := s.laneCI.Approve(ctx, rec.ID, reviewID, ps.TipSHA, ctxUser(r).ULID)
	if err != nil {
		writeInternalErr(r.Context(), w, "lane_ci_approval", err)
		return nil, false
	}
	if fresh {
		log.InfoContext(ctx, "lane CI approved", "repo", rec.QualifiedName(), "review", reviewID, "tip", ps.TipSHA,
			"by", a.ApprovedBy, "ci_files", len(files))
	}
	return &laneApproval{approval: a, fresh: fresh, patchset: ps.Num}, true
}

// approvalJSON is the approval as the /ci response names it.
func (s *Server) approvalJSON(ctx context.Context, a *laneApproval) map[string]any {
	return map[string]any{
		"by":       s.resolveIdentity(ctx, a.approval.ApprovedBy).Handle,
		"tip":      a.approval.TipSHA,
		"patchset": a.patchset,
		"fresh":    a.fresh,
	}
}

// startLaneTipCI starts the GitHub CI of a contributor's lane review, or a
// pull request's review, at its latest tip, as a writer's land or CI
// approval does: it records the CI
// request for it (cirun.StartLand), which queues the push of the tip to the
// mirror's CI ref (gitstack/ci/<id>), and, when the policy names a dispatch
// workflow, asks that push to start it there. The caller has checked that
// a writer lets it; tip, when not "", is the tip they let run, and a review
// that moved past it is refused (tip_moved).
func (s *Server) startLaneTipCI(ctx context.Context, rec *registry.Repo, reviewID, tip string) (*cirun.Started, error) {
	started, err := cirun.StartLand(ctx, s.github, *rec, s.mirror, reviewID, tip)
	if err != nil {
		return nil, err
	}
	ciBranch := githubapp.CIBranchPrefix + reviewID
	if policy, perr := s.loadChecksPolicy(ctx, rec); perr == nil && policy.Dispatch != "" && s.checksDispatchable(rec) {
		if perr := s.checksOnMirror.Put(ctx, checksDispatchKey(rec, started.TipSHA), checksIntent{Workflow: policy.Dispatch, Branch: ciBranch},
			time.Now().Add(checksIntentTTL)); perr != nil {
			log.WarnContext(ctx, "lane CI: record checks to start", "repo", rec.QualifiedName(), "err", perr)
		}
	}
	go s.withdrawUnpushedApproval(*rec, reviewID, started)
	return started, nil
}

// ciPushSettleTimeout bounds how long withdrawUnpushedApproval follows a
// CI branch push, as cirun's own waiter does: past the mirror's worst case
// for one push.
const ciPushSettleTimeout = 15 * time.Minute

// withdrawUnpushedApproval follows the push of started's tip to the
// mirror's CI branch. When the mirror gives up on it (its last attempt
// failed) or a deletion took its place, CI never ran on the tip, so the
// approval of that tip is withdrawn and Approve CI is offered again. It
// touches only the approval of the tip whose push failed, never a newer
// one.
func (s *Server) withdrawUnpushedApproval(rec registry.Repo, reviewID string, started *cirun.Started) {
	if started == nil || started.Ticket == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), ciPushSettleTimeout)
	defer cancel()
	out, done := started.Ticket.Wait(ctx)
	tip := started.TipSHA
	failed := out.Err != nil && out.SHA == tip
	if !done || !failed && out.SHA != githubapp.ZeroSHA {
		return
	}
	a, ok, err := s.laneCI.Get(ctx, rec.ID, reviewID, tip)
	if err != nil || !ok || !a.Live() {
		return
	}
	if _, err := s.laneCI.Cancel(ctx, rec.ID, reviewID, tip, a.ApprovedBy); err != nil {
		log.WarnContext(ctx, "lane CI: withdraw the approval of a tip the mirror never pushed", "repo", rec.QualifiedName(), "review", reviewID, "tip", tip, "err", err)
		return
	}
	log.WarnContext(ctx, "lane CI: the mirror never pushed the approved tip; approval withdrawn", "repo", rec.QualifiedName(), "review", reviewID, "tip", tip, "push_err", out.Err)
}

// rerunLaneRuns re-runs the failed GitHub Actions runs on an approved lane
// review's CI branch at tip: the newest run of each workflow there, when it
// finished failed, timed out or cancelled. Pushing the same tip again
// starts nothing on GitHub, so asking an approved tip's CI again would
// otherwise do nothing. It answers the runs it re-ran; with no App that
// can list and re-run runs, none.
func (s *Server) rerunLaneRuns(ctx context.Context, rec *registry.Repo, reviewID, tip string) ([]int64, error) {
	lister, runner := s.runLister(), s.workflowRunner()
	if lister == nil || runner == nil || !rec.GitHubLink.Configured() {
		return nil, nil
	}
	runs, err := lister.ListActionsRuns(ctx, rec.GitHubLink, tip)
	if err != nil {
		return nil, err
	}
	ciBranch := githubapp.CIBranchPrefix + reviewID
	seen := map[string]bool{}
	var rerun []int64
	// Newest first: a workflow's newest run on the branch is its result.
	for _, run := range runs {
		if run.HeadBranch != ciBranch || run.HeadSHA != tip {
			continue
		}
		workflow := cmp.Or(run.Path, run.Name)
		if seen[workflow] {
			continue
		}
		seen[workflow] = true
		if run.Status != "completed" {
			continue
		}
		switch run.Conclusion {
		case "failure", "timed_out", "cancelled", "startup_failure":
		default:
			continue
		}
		if err := runner.RerunActionsRun(ctx, rec.GitHubLink, run.ID, true); err != nil {
			return rerun, err
		}
		rerun = append(rerun, run.ID)
	}
	return rerun, nil
}

// decorateLaneCI sets a lane review's CI approval capabilities for v
// (see aggregate.Capabilities): CIApproval for anyone who reads it, and for
// a writer on the open top of the lane whose checks have not run on a tip
// no approval covers, CanApproveCI and the CI setup files the approval has
// to confirm. A pull request's review gets them the same way.
// Run it after decorateCheckCapability, whose Checks it reads.
// The approvals live outside the review refs the aggregate ETag hashes, so
// it writes what it decided into key.
func (s *Server) decorateLaneCI(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, v viewer, key *strings.Builder) error {
	if len(agg.Patchsets) == 0 {
		return nil
	}
	caps := &agg.Capabilities
	tip := agg.Patchsets[len(agg.Patchsets)-1].TipSHA
	a, ok, err := s.laneCI.Latest(ctx, rec.ID, agg.ReviewID)
	if err != nil {
		return err
	}
	live := false
	if ok {
		approval := &aggregate.CIApproval{By: s.resolveIdentity(ctx, a.ApprovedBy).Handle, Tip: a.TipSHA}
		for _, ps := range agg.Patchsets {
			if ps.TipSHA == a.TipSHA {
				approval.Patchset = ps.Num
			}
		}
		if !a.Live() {
			approval.CancelledBy = s.resolveIdentity(ctx, a.CancelledBy).Handle
		}
		caps.CIApproval = approval
		live = a.Live() && a.TipSHA == tip
		fmt.Fprintf(key, "lca:%s:%s:%s;", a.TipSHA, a.ApprovedBy, a.CancelledBy)
	}
	if !v.canWrite || agg.Status != store.StatusOpen || live || agg.Checks == nil || agg.Checks.State != string(checkpolicy.StateMissing) {
		return nil
	}
	if m := agg.Manifest; m == nil || len(m.Reviews) == 0 || m.Reviews[len(m.Reviews)-1].ReviewID != agg.ReviewID {
		return nil
	}
	if !s.ciRunnable(rec) {
		ints, err := s.repoCIIntegrations(ctx, rec)
		if err != nil || len(ints) == 0 {
			return err
		}
	}
	rev, err := s.reviews.Review(ctx, rec.RepoID(), agg.ReviewID)
	if err != nil {
		return err
	}
	files, err := s.laneCIFiles(ctx, rec, &rev.Review)
	if err != nil {
		return err
	}
	caps.CanApproveCI, caps.CIFiles = true, files
	fmt.Fprintf(key, "lcf:%v;", files)
	return nil
}

// laneChecksGoing reports whether the checks on a lane review's tip may
// still be running: one is running, or a required one has not reported.
// A cancel is offered on a lane only then; once every check finished there
// is nothing to stop.
func laneChecksGoing(c *aggregate.Checks) bool {
	if c == nil {
		return true
	}
	if c.State == string(checkpolicy.StatePending) || c.State == string(checkpolicy.StateMissing) {
		return true
	}
	for _, rows := range [][]aggregate.CheckRow{c.Required, c.Optional} {
		if slices.ContainsFunc(rows, func(r aggregate.CheckRow) bool { return r.State == aggregate.CheckRunning }) {
			return true
		}
	}
	return false
}
