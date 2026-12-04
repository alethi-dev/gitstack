package httpapi

import (
	"context"
	"errors"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/autorevert"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// newAutorevertGateServer is a server with the auto-revert store wired and
// one repo, tester/demo, whose landing policy needs two LGTMs and a
// required check: everything an auto-revert land skips.
func newAutorevertGateServer(t *testing.T) (*Server, *autorevert.Store, string) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewSQLiteStore(sqlDB)
	uid, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{ULID: uid, Handle: "tester", DisplayName: "tester", CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	sess := sessions.NewStore(nil)
	s, err := New(&config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t)}, "test-token", us, registry.NewSQLiteStore(sqlDB), sess, seedDevicesForUsers(t, nil, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	mustCreateRepo(t, s, "tester", "demo")
	st := autorevert.NewStoreRW(sqlDB, sqlDB)
	s.WithAutorevert(st)
	return s, st, uid
}

func autorevertPlan(stage gitserver.LandStage, branchSHA, author string) gitserver.LandPlan {
	rev := store.Review{ReviewID: "R9", AuthorULID: author, BranchName: "autorevert-r1", Status: store.StatusOpen,
		Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: branchSHA, PushedByULID: refs.AutorevertULID}}}
	return gitserver.LandPlan{
		Stage: stage, Branch: "autorevert-r1", TargetReviewID: "R9",
		BaseBranch: "main", AutoRevert: true, BranchSHA: branchSHA,
		Reviews: []gitserver.LandingReview{{Review: rev}},
		Config: gitserver.ConfigFiles{reviewpolicy.PolicyPath: []byte(
			"[approvals]\nmin_lgtms = 2\nowners_bypass = false\n\n[checks]\nenabled = true\nrequired = [\"build\"]\n")},
	}
}

func TestAutorevertLandGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, st, userULID := newAutorevertGateServer(t)
	rec, _ := s.repos.Get(ctx, "tester", "demo")
	plan := func(stage gitserver.LandStage, sha, author string) gitserver.LandPlan {
		p := autorevertPlan(stage, sha, author)
		p.Repo = rec.RepoID()
		return p
	}
	verdict := func(p gitserver.LandPlan) gitserver.Verdict {
		t.Helper()
		v, err := s.ApproveLand(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	// Nothing recorded: the branch is not the server's revert.
	if v := verdict(plan(gitserver.LandStarting, "tip1", refs.AutorevertULID)); v.Allow || v.Code != "autorevert_unknown" {
		t.Fatalf("no red: %+v", v)
	}
	now := time.Now()
	if _, err := st.Create(ctx, autorevert.Red{Namespace: "tester", Name: "demo", TopSHA: "red1", State: autorevert.StateReverting,
		RevertBranch: "autorevert-r1", Data: autorevert.Data{BaseBranch: "main", RevertTip: "tip1", Required: []string{"build"}}}, now); err != nil {
		t.Fatal(err)
	}
	if v := verdict(plan(gitserver.LandStarting, "tip1", refs.AutorevertULID)); !v.Allow {
		t.Fatalf("start of the watcher's land refused: %+v", v)
	}
	// Approvals (min_lgtms = 2, no owner bypass) and the required check are
	// skipped for the watcher's own revert.
	if v := verdict(plan(gitserver.LandPlanned, "tip1", refs.AutorevertULID)); !v.Allow || v.Checks != nil {
		t.Fatalf("the watcher's revert was refused, or records checks under policy.toml: %+v", v)
	}
	// Under a policy.star the revert land records the red's required
	// checks, so the watcher sees the revert itself go red.
	star := plan(gitserver.LandPlanned, "tip1", refs.AutorevertULID)
	star.Config = gitserver.ConfigFiles{policyscript.Path: []byte("def review(r):\n    return [check(\"build\")]\n")}
	if v := verdict(star); !v.Allow || strings.Join(v.Checks, ",") != "build" {
		t.Fatalf("the watcher's revert under a policy.star: %+v; want allowed, held to build", v)
	}
	// A push to the branch since the watcher built it stops the land.
	if v := verdict(plan(gitserver.LandPlanned, "tip2", refs.AutorevertULID)); v.Allow || v.Code != "autorevert_moved" {
		t.Fatalf("moved branch: %+v", v)
	}
	// A review a person wrote is not the server's revert.
	if v := verdict(plan(gitserver.LandPlanned, "tip1", userULID)); v.Allow || v.Code != "autorevert_foreign" {
		t.Fatalf("foreign review: %+v", v)
	}
	// A patchset someone pushed onto the server's revert is not the server's.
	p0 := plan(gitserver.LandPlanned, "tip1", refs.AutorevertULID)
	p0.Reviews[0].Review.Patchsets = append(p0.Reviews[0].Review.Patchsets, store.Patchset{Num: 2, Kind: "extended", TipSHA: "tip1", PushedByULID: userULID})
	if v := verdict(p0); v.Allow || v.Code != "autorevert_foreign" {
		t.Fatalf("pushed-to revert: %+v", v)
	}
	// A person can't land with AutoRevert, even on the watcher's branch.
	p := plan(gitserver.LandPlanned, "tip1", refs.AutorevertULID)
	p.LanderULID = userULID
	if v := verdict(p); v.Allow || v.Code != "forbidden" {
		t.Fatalf("user with AutoRevert: %+v", v)
	}
	// Without AutoRevert the same branch is gated like any land: the
	// automerge path (no lander) is off here, so it is refused.
	p = plan(gitserver.LandStarting, "tip1", refs.AutorevertULID)
	p.AutoRevert = false
	if v := verdict(p); v.Allow {
		t.Fatalf("a no-lander land without AutoRevert passed: %+v", v)
	}
	// Once the red is done, its branch gets no bypass.
	red, _, _ := st.Get(ctx, "tester", "demo", "red1")
	red.State = autorevert.StateReverted
	if _, err := st.Update(ctx, red, now); err != nil {
		t.Fatal(err)
	}
	if v := verdict(plan(gitserver.LandPlanned, "tip1", refs.AutorevertULID)); v.Allow || v.Code != "autorevert_unknown" {
		t.Fatalf("finished red: %+v", v)
	}
}

// TestAutorevertRerunner drives the Actions re-run adapter over the local
// GitHub provider: it maps check runs to their workflow runs and re-runs
// each once, and turns everything it can't re-run into a reason the
// watcher only reports.
func TestAutorevertRerunner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	prov, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{ghAppProvider: prov}
	rr := autorevertRerunner{s}
	rec := &registry.Repo{Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "octo", Repo: "site", RepoID: 1, InstallationID: 1, MirrorEnabled: true}}
	dir := filepath.Join(root, "octo", "site.actions")
	cantReason := func(err error) string {
		t.Helper()
		var cant *autorevert.RerunError
		if !errors.As(err, &cant) {
			t.Fatalf("err = %v; want a RerunError", err)
		}
		return cant.Reason
	}

	// Two failing checks of one workflow run, one of another: two re-runs.
	runs := []autorevert.CheckRun{{Name: "build", Kind: "check_run", GitHubID: 41}, {Name: "lint", Kind: "check_run", GitHubID: 41}, {Name: "test", Kind: "check_run", GitHubID: 42}}
	asked, err := rr.Rerun(ctx, rec, runs, true, nil)
	if err != nil || len(asked) != 2 {
		t.Fatalf("asked %v, %v", asked, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "reruns")); string(b) != "41 failed\n42 failed\n" {
		t.Fatalf("reruns = %q", b)
	}
	// Cancelling goes to every run given.
	if err := rr.Cancel(ctx, rec, []int64{41, 42}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "cancels")); string(b) != "41\n42\n" {
		t.Fatalf("cancels = %q", b)
	}
	// A workflow run already re-run for the question is left out.
	if asked, err := rr.Rerun(ctx, rec, runs, true, []int64{41}); err != nil || len(asked) != 1 || asked[0] != 42 {
		t.Fatalf("with 41 asked already: %v, %v", asked, err)
	}

	// A commit status is no Actions job.
	if why := cantReason(second(rr.Rerun(ctx, rec, []autorevert.CheckRun{{Name: "ci/circle", Kind: "status", GitHubID: 9}}, true, nil))); !strings.Contains(why, "`ci/circle` is a commit status") {
		t.Fatalf("status: %q", why)
	}
	// Another app's check run neither.
	if err := os.WriteFile(filepath.Join(dir, "third-party"), []byte("43\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if why := cantReason(second(rr.Rerun(ctx, rec, []autorevert.CheckRun{{Name: "buildkite", Kind: "check_run", GitHubID: 43}}, true, nil))); !strings.Contains(why, "not a GitHub Actions job") {
		t.Fatalf("third-party: %q", why)
	}
	// No Actions write on the installation: say so.
	if err := os.WriteFile(filepath.Join(dir, "forbidden"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if why := cantReason(second(rr.Rerun(ctx, rec, runs, true, nil))); why != reasonNoActionsWrite {
		t.Fatalf("forbidden: %q", why)
	}
	// No GitHub App at all.
	if why := cantReason(second(autorevertRerunner{&Server{}}.Rerun(ctx, rec, runs, true, nil))); !strings.Contains(why, "no GitHub App") {
		t.Fatalf("no app: %q", why)
	}
}

// stubRunner is a GitHub App provider whose Actions calls answer as set;
// nothing else on it is called.
type stubRunner struct {
	githubapp.Provider
	jobErr, rerunErr error
	running          bool
}

func (s stubRunner) ActionsJobForCheckRun(context.Context, registry.GitHubLink, int64) (githubapp.ActionsJob, error) {
	return githubapp.ActionsJob{RunID: 7, RunCompleted: !s.running}, s.jobErr
}

func (s stubRunner) RerunActionsRun(context.Context, registry.GitHubLink, int64, bool) error {
	return s.rerunErr
}

func (s stubRunner) CancelActionsRun(context.Context, registry.GitHubLink, int64) error {
	return s.rerunErr
}

func (s stubRunner) DispatchWorkflow(context.Context, registry.GitHubLink, string, string) error {
	return s.rerunErr
}

// TestAutorevertRerunnerGitHubAnswers pins how GitHub's other answers map:
// a run still going (or already re-running) waits, and any other refusal
// is reported with GitHub's own words.
func TestAutorevertRerunnerGitHubAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rec := &registry.Repo{Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "octo", Repo: "site", RepoID: 1, InstallationID: 1, MirrorEnabled: true}}
	runs := []autorevert.CheckRun{{Name: "build", Kind: "check_run", GitHubID: 41}}
	rerun := func(s stubRunner) error {
		return second(autorevertRerunner{&Server{ghAppProvider: s}}.Rerun(ctx, rec, runs, true, nil))
	}
	for name, s := range map[string]stubRunner{
		"run still going":     {running: true},
		"job lookup: running": {jobErr: githubapp.ErrRunInProgress},
		"rerun: running":      {rerunErr: githubapp.ErrRunInProgress},
	} {
		if err := rerun(s); !errors.Is(err, autorevert.ErrRerunNotReady) {
			t.Errorf("%s: %v; want ErrRerunNotReady", name, err)
		}
	}
	err := rerun(stubRunner{rerunErr: &githubapp.ActionsRefusal{Status: 403, Message: "Unable to re-run this workflow run because it was created over a month ago."}})
	var cant *autorevert.RerunError
	if !errors.As(err, &cant) || !strings.Contains(cant.Reason, "created over a month ago") {
		t.Fatalf("an old run: %v; want GitHub's reason", err)
	}
	if err := rerun(stubRunner{}); err != nil {
		t.Fatalf("a plain re-run: %v", err)
	}
	// What may clear by itself is a plain error, tried again later, never a
	// reason to give up on the red.
	for name, s := range map[string]stubRunner{
		"rerun 502":      {rerunErr: &githubapp.ActionsRefusal{Status: 502, Message: "Bad Gateway"}},
		"rerun 429":      {rerunErr: &githubapp.ActionsRefusal{Status: 429, Message: "rate limited"}},
		"job lookup 503": {jobErr: &githubapp.ActionsRefusal{Status: 503, Message: "unavailable"}},
		"network":        {rerunErr: errors.New("dial tcp: connection reset by peer")},
	} {
		err := rerun(s)
		if err == nil || errors.As(err, &cant) || errors.Is(err, autorevert.ErrRerunNotReady) {
			t.Errorf("%s: %v; want a plain error", name, err)
		}
	}
	if err := rerun(stubRunner{jobErr: githubapp.ErrInstallationRequired}); !errors.As(err, &cant) {
		t.Errorf("no installation: %v; want a RerunError", err)
	}
}

// second is a two-value call's error.
func second[T any](_ T, err error) error { return err }

// stubSteps is a GitHub App provider whose job steps answer as set.
type stubSteps struct {
	githubapp.Provider
	steps []githubapp.ActionsStep
	err   error
}

func (s stubSteps) ActionsJobSteps(context.Context, registry.GitHubLink, int64) ([]githubapp.ActionsStep, error) {
	return s.steps, s.err
}

// TestAutorevertSteps pins how a job's steps and GitHub's refusals map for
// the watcher: what can never be read is ErrNoSteps (the failure counts as
// real), and what may clear is a plain error (the watcher waits).
func TestAutorevertSteps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rec := &registry.Repo{Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "octo", Repo: "site", RepoID: 1, InstallationID: 1, MirrorEnabled: true}}
	build := autorevert.CheckRun{Name: "build", Kind: "check_run", GitHubID: 41}
	read := func(s githubapp.Provider, run autorevert.CheckRun) ([]autorevert.Step, error) {
		return autorevertSteps{&Server{ghAppProvider: s}}.JobSteps(ctx, rec, run)
	}

	got, err := read(stubSteps{steps: []githubapp.ActionsStep{{Number: 12, Name: "Run sqlc-dev/setup-sqlc@v5", Status: "completed", Conclusion: "failure"}}}, build)
	if err != nil || len(got) != 1 || got[0] != (autorevert.Step{Number: 12, Name: "Run sqlc-dev/setup-sqlc@v5", Conclusion: "failure"}) {
		t.Fatalf("steps = %+v, %v", got, err)
	}
	for name, s := range map[string]githubapp.Provider{
		"no GitHub App":         nil,
		"not an Actions job":    stubSteps{err: githubapp.ErrNotActionsJob},
		"no Actions permission": stubSteps{err: githubapp.ErrActionsForbidden},
		"no installation":       stubSteps{err: githubapp.ErrInstallationRequired},
	} {
		if _, err := read(s, build); !errors.Is(err, autorevert.ErrNoSteps) {
			t.Errorf("%s: %v; want ErrNoSteps", name, err)
		}
	}
	if _, err := read(stubSteps{}, autorevert.CheckRun{Name: "ci/circle", Kind: "status"}); !errors.Is(err, autorevert.ErrNoSteps) {
		t.Errorf("a commit status: %v; want ErrNoSteps", err)
	}
	for name, s := range map[string]stubSteps{
		"502": {err: &githubapp.ActionsRefusal{Status: 502, Message: "Bad Gateway"}},
		// GitHub sends primary and secondary rate limits as 403s.
		"403 rate limit":           {err: &githubapp.ActionsRefusal{Status: 403, Message: "API rate limit exceeded for installation ID 1."}},
		"403 secondary rate limit": {err: &githubapp.ActionsRefusal{Status: 403, Message: "You have exceeded a secondary rate limit."}},
		"another 4xx":              {err: &githubapp.ActionsRefusal{Status: 422, Message: "Unprocessable"}},
		"429":                      {err: &githubapp.ActionsRefusal{Status: 429, Message: "rate limited"}},
		"network":                  {err: errors.New("dial tcp: connection reset by peer")},
	} {
		if _, err := read(s, build); err == nil || errors.Is(err, autorevert.ErrNoSteps) {
			t.Errorf("%s: %v; want a plain error, tried again later", name, err)
		}
	}
}
