package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubactions"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// GitHub Actions runs GitStack asks for: the record of the tips a
// workflow was dispatched on, which keeps one check request from
// dispatching its workflow twice (githubactions.Starts), and of the CI
// requests' pushes to the mirror's CI branches (gs review ci), so a review
// reads "started" until GitHub reports a check.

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

func checksDispatchKey(rec *registry.Repo, sha string) string {
	return githubactions.StartKey(*rec, sha)
}

// workflowRunner is the GitHub App provider's Actions runner, nil when the
// provider has none (no App, the disabled provider).
func (s *Server) workflowRunner() githubapp.ActionsRunner {
	runner, _ := githubapp.Current(s.ghAppProvider).(githubapp.ActionsRunner)
	return runner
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
// checksDispatchWindow: a dispatch for a check request (githubactions), or a CI request's push to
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

// mirrorPushed is the mirror's OnOutcome hook. Every outcome of a review
// branch's push, success or failure, tells the branch's review pages to
// read their checks again, so a "Waiting for GitHub" status
// (decorateMirrorPending) moves on. The base branch holds no open reviews,
// so its pushes (a land's) publish nothing.
func (s *Server) mirrorPushed(rec registry.Repo, ref, sha string, _ error) {
	branch := strings.TrimPrefix(ref, "refs/heads/")
	if s.bus != nil && branch != rec.BaseBranch() && rec.ID != "" {
		if body, err := json.Marshal(map[string]any{"commit_shas": []string{sha}}); err == nil {
			s.bus.Publish(events.Event{Name: "checks.updated", Payload: body}, events.BranchTopic(rec.ID, branch))
		}
	}
}

// githubBranchAt reports whether the last successful mirror push of branch
// put sha on GitHub. Read failures report false.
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
