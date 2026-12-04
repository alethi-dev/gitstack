package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubactions"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// Starting CI on a review branch: with [checks] dispatch set in
// .gitstack/policy.toml, GitStack starts that workflow on the branch when it
// needs the required checks on a tip they have not run on (a land, an
// automerge pass, gs checks run), instead of CI running on every push. The
// run's checks come back through the ordinary check webhooks keyed by commit
// SHA, so the land gate reads them like any other.

// checksDispatchWindow is how long a dispatch for one repo and tip stands
// before that tip can be started again: long enough for the run to report
// its first check, so the land path, automerge's 30-second sweep and a
// second click reuse one run.
const checksDispatchWindow = 10 * time.Minute

// checksDispatchMaxKeys caps the dispatch records. Evicting one early costs
// at most a second run of that tip.
const checksDispatchMaxKeys = 10_000

// newChecksDispatchStore is the store of recent dispatches, keyed by repo
// and tip (checksDispatchKey), holding when each was started.
func newChecksDispatchStore(now func() time.Time) *ttlstore.Memory[time.Time] {
	return ttlstore.NewMemory(now, ttlstore.Options[time.Time]{MaxKeys: checksDispatchMaxKeys, EvictOldest: true})
}

// checksIntentTTL is how long a land's wish to start checks on a tip GitHub
// has not received yet (checksIntent) waits for the mirror push to land. It
// outlasts the push's own pending marker (githubapp's 15 minutes), so an
// intent is never dropped while its push can still succeed.
const checksIntentTTL = 20 * time.Minute

// checksIntent is a land that wanted to start workflow on branch but was
// refused mirror_pending: the mirror push of the tip, once it succeeds,
// starts the checks (mirrorPushed). Keyed by checksDispatchKey.
type checksIntent struct {
	Workflow string
	Branch   string
}

// newChecksIntentStore is the store of checksIntents.
func newChecksIntentStore(now func() time.Time) *ttlstore.Memory[checksIntent] {
	return ttlstore.NewMemory(now, ttlstore.Options[checksIntent]{MaxKeys: checksDispatchMaxKeys, EvictOldest: true})
}

func checksDispatchKey(rec *registry.Repo, sha string) string {
	return githubactions.StartKey(*rec, sha)
}

// workflowRunner is the GitHub App provider's Actions runner, nil when the
// provider has none (no App, the disabled provider).
func (s *Server) workflowRunner() githubapp.ActionsRunner {
	runner, _ := githubapp.Current(s.ghAppProvider).(githubapp.ActionsRunner)
	return runner
}

// checksDispatchable reports whether GitStack can start CI for rec: the
// repo mirrors to GitHub through an installed App whose provider runs
// workflows. Otherwise CI runs only when GitHub's own triggers start it.
func (s *Server) checksDispatchable(rec *registry.Repo) bool {
	return rec != nil && rec.GitHubLink.Configured() && rec.GitHubLink.MirrorEnabled && s.workflowRunner() != nil
}

// githubBranchAt reports whether the last successful mirror push of branch
// put sha on GitHub. A dispatch runs on GitHub's copy of the branch, so it
// tests sha only when that copy is at sha. Read failures report false.
func (s *Server) githubBranchAt(ctx context.Context, rec *registry.Repo, branch, sha string) bool {
	if sha == "" {
		return false
	}
	statuses, err := s.repos.ListGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return false
	}
	for _, st := range statuses {
		if st.Ref == "refs/heads/"+branch {
			return st.Error == "" && st.SHA == sha
		}
	}
	return false
}

// startChecks starts workflow on GitHub's ref of rec to test sha, through
// GitHub Actions' connect.CI (githubActions), unless a run for that repo
// and sha was started within checksDispatchWindow: then it starts nothing
// and reports already. The caller has checked checksDispatchable and that
// GitHub's ref is at sha. A dispatch GitHub refuses is forgotten, so the
// next attempt tries again, and its error returned.
func (s *Server) startChecks(ctx context.Context, rec *registry.Repo, workflow, ref, sha string) (already bool, err error) {
	run, err := s.githubActions().Request(ctx, githubactions.Integration(*rec, workflow), connect.Tip{SHA: sha, Branch: ref})
	return run.Existing, err
}

// githubActions is GitHub Actions as a connect.CI, dispatching through the
// provider's runner and deduping starts with the dispatch window.
func (s *Server) githubActions() githubactions.CI {
	return githubactions.CI{Actions: s.workflowRunner, Starts: dispatchStarts{s}}
}

// dispatchStarts is the dispatch window (checksStarted) as
// githubactions.Starts: a claim holds a tip for checksDispatchWindow.
type dispatchStarts struct{ s *Server }

func (d dispatchStarts) Claim(ctx context.Context, key string) (bool, error) {
	now := time.Now()
	claimed := false
	err := d.s.checksStarted.Update(ctx, key, func(started time.Time, ok bool) (time.Time, time.Time, bool) {
		if ok {
			claimed = false
			return started, started.Add(checksDispatchWindow), true
		}
		claimed = true
		return now, now.Add(checksDispatchWindow), true
	})
	return claimed, err
}

func (d dispatchStarts) Forget(ctx context.Context, key string) { d.s.checksStarted.Take(ctx, key) }

// checksStartedOn reports when GitStack last started CI on rec's sha within
// checksDispatchWindow: a dispatch (startChecks), or a CI request's push to
// the mirror's CI branch (noteCIPushed). Until GitHub reports a check, the
// tip reads as missing; this tells "started, not reported yet" apart.
func (s *Server) checksStartedOn(rec *registry.Repo, sha string) (time.Time, bool) {
	if rec == nil || sha == "" {
		return time.Time{}, false
	}
	key := checksDispatchKey(rec, sha)
	var at time.Time
	var ok bool
	// Both stores are in memory, which never fails.
	ctx := context.Background()
	if s.checksStarted != nil {
		at, ok, _ = s.checksStarted.Get(ctx, key)
	}
	if s.ciPushed != nil {
		if pushed, pok, _ := s.ciPushed.Get(ctx, key); pok && (!ok || pushed.After(at)) {
			at, ok = pushed, true
		}
	}
	return at, ok
}

// setChecksStarted fills row's checks_started_at and checks_started_tip
// for an open review GitStack started CI on (checksStartedOn).
func (s *Server) setChecksStarted(rec *registry.Repo, rv *store.Review, row *apiReview) {
	if rv.Status != store.StatusOpen || len(rv.Patchsets) == 0 {
		return
	}
	tip := rv.Patchsets[len(rv.Patchsets)-1].TipSHA
	if at, ok := s.checksStartedOn(rec, tip); ok {
		row.ChecksStartedAt, row.ChecksStartedTip = at.UTC().Format(time.RFC3339), tip
	}
}

// noteCIPushed records that a CI request's push put sha on the mirror's CI
// branch, where on-push workflows start (checksStartedOn).
func (s *Server) noteCIPushed(rec *registry.Repo, sha string) {
	now := time.Now()
	if err := s.ciPushed.Put(context.Background(), checksDispatchKey(rec, sha), now, now.Add(checksDispatchWindow)); err != nil {
		log.Warn("record CI request push", "repo", rec.QualifiedName(), "sha", sha, "err", err)
	}
}

// markChecksDispatch marks a checks_missing land refusal whose checks
// GitStack can start: the policy names a dispatch workflow, the batch
// boundary is the head of branch (branchSHA) and GitHub's copy of the
// branch is at it, and either no required check has a result on it (none
// reported, or only cancelled runs) or every check still missing has a
// cancelled run there. A run that reported some checks and is under way
// gates as pending instead, and one that finished without ever reporting a
// required name is misnamed: another run would not help. A cancelled run is
// no result, which a new run replaces; the dispatch window (startChecks)
// keeps the cancelled rows of the push run a dispatch just replaced from
// starting a second run. The refusal gains the workflow (dispatch) and the
// tip (tip_sha); the land's caller starts the run outside the repo lock
// (startMissingChecks). A boundary below the branch head keeps the gs
// review ci remedy (decorateCIRunnable).
//
// A mirror_pending refusal (decorateMirrorStale) is marked the same way
// without GitHub's copy being at the tip yet: its caller records the wish,
// and the mirror push starts the run when it lands (mirrorPushed).
func (s *Server) markChecksDispatch(ctx context.Context, rec *registry.Repo, policy checkpolicy.Policy, branch, branchSHA string, plan *landing.Plan, lerr *landing.LandErr) {
	if lerr == nil || (lerr.Code != "checks_missing" && lerr.Code != "mirror_pending") || policy.Dispatch == "" || plan == nil || len(plan.Landing) == 0 || !s.checksDispatchable(rec) || lerr.Details["lane"] == true {
		return
	}
	if stale, _ := lerr.Details["mirror_stale"].(bool); stale {
		return
	}
	boundary := plan.Landing[len(plan.Landing)-1]
	if len(boundary.Patchsets) == 0 || boundary.Origin == "github-pr" {
		return
	}
	tip := boundary.Patchsets[len(boundary.Patchsets)-1].TipSHA
	if tip != branchSHA || (lerr.Code == "checks_missing" && !s.githubBranchAt(ctx, rec, branch, tip)) {
		return
	}
	missing, _ := lerr.Details["checks"].([]string)
	noResult, _ := lerr.Details["no_result"].([]string)
	if len(policy.Required) == 0 || len(missing) == 0 || (len(missing) != len(policy.Required) && len(noResult) != len(missing)) {
		return
	}
	lerr.Details["dispatch"] = policy.Dispatch
	lerr.Details["tip_sha"] = tip
}

// startMissingChecks starts the run a land refusal was marked for
// (markChecksDispatch) on branch, and returns the refusal to answer with:
// checks_started, or checks_dispatch_failed with GitHub's reason when the
// dispatch fails. Nil for any other error, which the caller reports as it
// is. A tip started within the window is not started again, and still
// answers checks_started: its run has not reported yet.
//
// A marked mirror_pending refusal records a checksIntent instead, so the
// mirror push starts the run when it lands, and answers nil: the refusal
// goes out as it is. If GitHub got the tip between the gate and here, the
// push's outcome may have come before the intent, so the run is started
// now, unless the push's hook already took the intent.
func (s *Server) startMissingChecks(ctx context.Context, rec *registry.Repo, branch string, err error) *landing.LandErr {
	var se *gitserver.StackError
	if !errors.As(err, &se) || (se.Code != "checks_missing" && se.Code != "mirror_pending") {
		return nil
	}
	workflow, _ := se.Details["dispatch"].(string)
	tip, _ := se.Details["tip_sha"].(string)
	if workflow == "" || tip == "" {
		return nil
	}
	if se.Code == "mirror_pending" {
		key := checksDispatchKey(rec, tip)
		if err := s.checksOnMirror.Put(ctx, key, checksIntent{Workflow: workflow, Branch: branch}, time.Now().Add(checksIntentTTL)); err != nil {
			log.WarnContext(ctx, "record checks to start on mirror", "repo", rec.QualifiedName(), "branch", branch, "err", err)
			return nil
		}
		if !s.githubBranchAt(ctx, rec, branch, tip) {
			return nil
		}
		if _, took, _ := s.checksOnMirror.Take(ctx, key); !took {
			return nil
		}
	}
	details := map[string]any{"review_id": se.Details["review_id"], "checks": se.Details["checks"], "tip_sha": tip}
	if _, err := s.startChecks(ctx, rec, workflow, branch, tip); err != nil {
		log.WarnContext(ctx, "start required checks", "repo", rec.QualifiedName(), "branch", branch, "workflow", workflow, "err", err)
		details["required_action"] = "fix what GitHub reports, or run the checks another way, then land again"
		return &landing.LandErr{Status: 409, Code: "checks_dispatch_failed",
			Msg: "required checks had not run on this commit, and starting them failed: " + err.Error(), Details: details}
	}
	details["required_action"] = "wait for the checks to pass, then land again"
	return &landing.LandErr{Status: 409, Code: "checks_started", Msg: "required checks had not run on this commit; started them", Details: details}
}

// mirrorPushedTimeout bounds the dispatch a mirror push's outcome starts.
const mirrorPushedTimeout = 30 * time.Second

// mirrorPushed is the mirror's OnOutcome hook. A successful push of a tip
// a land wanted checks on (checksIntent) starts them now, through the
// per-tip dedupe (startChecks); taking the intent makes that happen once
// per intent. Every outcome of a review branch's push, success or failure,
// tells the branch's review pages to read their checks again, so a
// "Waiting for GitHub" status (decorateMirrorPending) moves on. The base
// branch holds no open reviews, so its pushes (a land's) publish nothing.
func (s *Server) mirrorPushed(rec registry.Repo, ref, sha string, pushErr error) {
	branch := strings.TrimPrefix(ref, "refs/heads/")
	if s.bus != nil && branch != rec.BaseBranch() && rec.ID != "" {
		if body, err := json.Marshal(map[string]any{"commit_shas": []string{sha}}); err == nil {
			s.bus.Publish(events.Event{Name: "checks.updated", Payload: body}, events.BranchTopic(rec.ID, branch))
		}
	}
	if pushErr != nil {
		return
	}
	intent, ok, _ := s.checksOnMirror.Take(context.Background(), checksDispatchKey(&rec, sha))
	if !ok || intent.Branch != branch || !s.checksDispatchable(&rec) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mirrorPushedTimeout)
	defer cancel()
	if _, err := s.startChecks(ctx, &rec, intent.Workflow, branch, sha); err != nil {
		log.WarnContext(ctx, "start required checks after mirror push", "repo", rec.QualifiedName(), "branch", branch, "workflow", intent.Workflow, "err", err)
	}
}
