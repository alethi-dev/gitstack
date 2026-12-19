package httpapi

import (
	"context"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// automergeActor identifies automerge as the actor for GitHub issue write-back
// when a stack auto-lands.
var automergeActor = connect.Actor{Handle: "gitstack-automerge"}

// automergeSweepInterval is how often the backstop sweep re-evaluates every
// automerge-enabled stack. It catches any eligibility change an inline trigger
// missed: the in-memory event bus drops events for slow subscribers, and push /
// CI-poller updates have no inline hook.
const automergeSweepInterval = 30 * time.Second

// StartAutomergeSweep runs the periodic backstop sweep until ctx is done. It is
// a no-op when automerge is not configured. Called once by the serve graft node.
func (s *Server) StartAutomergeSweep(ctx context.Context) {
	if s.automerge == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name:     "automerge-sweep",
		Scope:    jobs.Cluster,
		Interval: automergeSweepInterval,
		Run:      s.sweepAutomerge,
	})
}

func (s *Server) sweepAutomerge(ctx context.Context) {
	stacks, err := s.automerge.ListAllEnabled(ctx)
	if err != nil {
		log.WarnContext(ctx, "automerge sweep: list enabled", "err", err)
		return
	}
	for _, st := range stacks {
		s.evaluateAutomerge(ctx, st.Namespace, st.Name, st.Branch)
	}
}

// evaluateRepoAutomerge evaluates every automerge-enabled branch in one repo.
// Used by the CI-update trigger, which knows the repo but not which branch the
// updated commit belongs to.
func (s *Server) evaluateRepoAutomerge(ctx context.Context, ns, name string) {
	if s.automerge == nil {
		return
	}
	branches, err := s.automerge.ListEnabledBranches(ctx, ns, name)
	if err != nil {
		log.WarnContext(ctx, "automerge: list enabled branches", "repo", ns+"/"+name, "err", err)
		return
	}
	for _, b := range branches {
		s.evaluateAutomerge(ctx, ns, name, b)
	}
}

// evaluateAutomerge lands the whole stack on branch if automerge is enabled and
// the stack is fully eligible: every review approved, CI green, and no uncovered
// commits, and, when the flag is pinned, every review still at its pinned tip. When the required checks never ran on the stack's head and the
// policy names a dispatch workflow, it starts them instead. It is best-effort and idempotent — any unmet condition or transient
// error simply returns without landing, and the next trigger or the backstop
// sweep retries. The land re-checks every condition fresh under the repo lock
// (the flag through the land gate, the coverage through RequireCovered), so it
// is safe to call concurrently from any trigger.
func (s *Server) evaluateAutomerge(ctx context.Context, ns, name, branch string) {
	// A contributor's lane never lands by itself: a writer starts its land
	// (and with it the lane's CI run).
	if s.automerge == nil || branch == "" || refs.IsLaneKey(branch) {
		return
	}
	am, err := s.automerge.State(ctx, ns, name, branch)
	if err != nil || !am.Enabled {
		return
	}
	repoRec, ok := s.repos.Get(ctx, ns, name)
	// An archived repo lands nothing; its automerge flags wait for an
	// unarchive.
	if !ok || repoRec.Archived() {
		return
	}
	// Low-disk read-only mode: an automerge land writes merge commits
	// like any other land, so check here too. Skip quietly; the next trigger
	// (or sweep) re-evaluates once space frees.
	if !s.storageWritable() {
		return
	}
	repoQual := repoRec.QualifiedName()
	// Land the whole stack. The land gate enforces real approval (and owners
	// approval) per review and the CI-green gate, so automerge never lands
	// unapproved or red work. An empty merge kind makes each review land with
	// its own DefaultMergeKind.
	// A pinned flag lands only the tips it names: the land gate refuses
	// stale_tip under the repo lock when any moved, and that turns the
	// flag off (a push that moved one has usually done so already).
	res, err := s.gitStacks().Land(ctx, gitserver.LandRequest{
		Repo:            repoRec.RepoID(),
		Branch:          branch,
		RequireCovered:  true,
		DefaultBranch:   repoRec.BaseBranch(),
		ReviewURLPrefix: s.reviewURLPrefix(repoRec),
		ExpectedTips:    am.ExpectedTips,
	})
	if err != nil {
		if d := disarmFromStaleTip(err); d != nil {
			s.disarmStalePin(ctx, ns, name, branch, am.ExpectedTips, *d)
			return
		}
		// A conflict with the moved base flags the review needs_rebase,
		// so the next pass is refused early until a push rebases it.
		if id, files, ok := s.publishLandConflict(repoRec, branch, err); ok {
			log.InfoContext(ctx, "automerge: stack conflicts with its base; flagged needs_rebase",
				"repo", repoQual, "branch", branch, "review", id, "files", files)
			return
		}
		// Required checks that never ran on the stack's head were asked
		// for by the land gate (requestLandChecks), and the stack lands on
		// a later pass once they are green.
		// A failure to read the stack, an empty one and uncovered commits
		// just wait for the next trigger; a land that failed is logged.
		var se *gitserver.StackError
		if errors.As(err, &se) && se.Status >= 500 && se.Details["phase"] != "stack" {
			log.WarnContext(ctx, "automerge: land error", "repo", repoQual, "branch", branch,
				"code", se.Code, "msg", se.Message)
		}
		return
	}
	if len(res.Landed) == 0 {
		return
	}
	s.afterLand(ctx, repoRec, branch, res, automergeActor, "")
	log.InfoContext(ctx, "automerge: landed stack", "repo", repoQual, "branch", branch)
}
