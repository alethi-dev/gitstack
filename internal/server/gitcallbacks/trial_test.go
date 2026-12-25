package gitcallbacks

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// The pre-receive gate refuses a push to a private repo whose trial ended
// on the free plan, with its own machine tag, and lets a public repo and a
// self-host through.
func TestAuthorizePushTrialEnded(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	if err := us.Add(ctx, users.User{ULID: "01J000000000000000000000A1", Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	reg := registry.NewPostgresStore(sqlDB)
	for _, r := range []registry.Repo{
		{ID: repotest.ID("alice", "secret"), Namespace: "alice", Name: "secret", OwnerULID: "01J000000000000000000000A1", CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main"},
		{ID: repotest.ID("alice", "open"), Namespace: "alice", Name: "open", OwnerULID: "01J000000000000000000000A1", CreatedAt: "t", Visibility: registry.VisibilityPublic, DefaultBranch: "main"},
	} {
		if err := reg.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	store := billing.NewStore(sqlDB)
	if _, err := store.StartTrial(ctx, "alice", time.Now().Add(-billing.TrialLength-time.Hour)); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{RepoRoot: t.TempDir(), PublicURL: "https://gitstack.example", Hosted: true}
	cfg.Plans.Enforce = true
	cb := New(cfg, Deps{Repos: reg, Users: us, Resolver: billing.NewResolver(store, false).WithTrials(store, trialOn), Measure: diskMeasurer(cfg.RepoRoot)})
	push := func(name string) gitserver.Verdict {
		v, err := cb.AuthorizePush(ctx, gitserver.PushAuthorization{Repo: repotest.RepoID("alice", name), PusherULID: "01J000000000000000000000A1", Refs: []string{"refs/heads/main"}})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := push("secret")
	if v.Allow || v.Code != "trial_ended" {
		t.Fatalf("private push = %+v; want trial_ended", v)
	}
	if !strings.HasPrefix(v.Message, "gs-trial-ended: the 14-day trial of private repos in alice ended on ") ||
		!strings.Contains(v.Message, "buy a plan at https://gitstack.example/buy?ns=alice&reason=private_trial, or make the repo public\n") {
		t.Errorf("message = %q; want the tagged trial sentence and the /buy link", v.Message)
	}
	if v := push("open"); !v.Allow {
		t.Errorf("public push = %+v; want allowed", v)
	}
	cfg.Hosted = false
	if v := push("secret"); !v.Allow {
		t.Errorf("self-host private push = %+v; want allowed", v)
	}
}

// trialOn is the trial switch turned on (settings.PrivateTrial).
func trialOn() bool { return true }
