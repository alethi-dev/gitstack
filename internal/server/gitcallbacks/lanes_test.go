package gitcallbacks

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/newaccount"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/moderation"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

const (
	laneOwnerULID   = "01J000000000000000000000A1" // alice, owns the repos
	laneContribULID = "01J000000000000000000000B2" // bob, no grant
	laneWriterULID  = "01J000000000000000000000C3" // carol, write grant
)

// laneAccessFixture is alice's public repo pub and private repo priv,
// carol a writer on both, bob a signed-in user with no grant.
func laneAccessFixture(t *testing.T) *Callbacks {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	for _, u := range []users.User{
		{ULID: laneOwnerULID, Handle: "alice", CreatedAt: "t"},
		{ULID: laneContribULID, Handle: "bob", CreatedAt: "t"},
		{ULID: laneWriterULID, Handle: "carol", CreatedAt: "t"},
	} {
		if err := us.Add(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	reg := registry.NewPostgresStore(sqlDB)
	for name, vis := range map[string]registry.Visibility{"pub": registry.VisibilityPublic, "priv": registry.VisibilityPrivate} {
		if err := reg.Create(t.Context(), registry.Repo{
			ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: laneOwnerULID,
			CreatedAt: "t", Visibility: vis, DefaultBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
		if err := reg.SetGrant(t.Context(), "alice", name, laneWriterULID, registry.RoleWrite, laneOwnerULID); err != nil {
			t.Fatal(err)
		}
	}
	return New(&config.Config{RepoRoot: t.TempDir()}, Deps{Repos: reg, Users: us})
}

func lanePush(repo, pusher string, refNames ...string) gitserver.PushAuthorization {
	return gitserver.PushAuthorization{Repo: repotest.RepoID("alice", repo), PusherULID: pusher, Refs: refNames}
}

func laneRefs(owner, branch string) []string {
	s := refs.LaneStack(owner, branch)
	return []string{s.TipRef(), s.ManifestRef()}
}

// A lane push must be the pusher's own lane, or the pusher has write; refs/heads/* still needs write; private repos have no lanes.
func TestAuthorizePushLaneAccess(t *testing.T) {
	cb := laneAccessFixture(t)
	ownerRefs := []string{"refs/heads/fix", "refs/gitstack/branches/fix/manifest"}
	cases := []struct {
		name  string
		req   gitserver.PushAuthorization
		allow bool
		code  string
	}{
		{"contributor, own lane", lanePush("pub", laneContribULID, laneRefs(laneContribULID, "fix")...), true, ""},
		{"contributor, own lane delete", lanePush("pub", laneContribULID, refs.LaneStack(laneContribULID, "fix").TipRef()), true, ""},
		{"contributor, owner branch", lanePush("pub", laneContribULID, ownerRefs...), false, "lane_only"},
		{"contributor, base branch", lanePush("pub", laneContribULID, "refs/heads/main"), false, "lane_only"},
		{"contributor, someone else's lane", lanePush("pub", laneContribULID, laneRefs(laneWriterULID, "fix")...), false, "lane_not_yours"},
		{"contributor, own lane and an owner branch", lanePush("pub", laneContribULID,
			append(laneRefs(laneContribULID, "fix"), "refs/heads/fix")...), false, "lane_only"},
		{"contributor, malformed lane path", lanePush("pub", laneContribULID, "refs/lanes/"+strings.ToLower(laneContribULID)+"/fix"), false, "lane_not_yours"},
		{"contributor, private repo lane", lanePush("priv", laneContribULID, laneRefs(laneContribULID, "fix")...), false, "lanes_private"},
		{"writer, owner branch", lanePush("pub", laneWriterULID, ownerRefs...), true, ""},
		{"writer, someone else's lane", lanePush("pub", laneWriterULID, laneRefs(laneContribULID, "fix")...), true, ""},
		{"writer, private repo lane", lanePush("priv", laneWriterULID, laneRefs(laneWriterULID, "fix")...), false, "lanes_private"},
		{"owner, owner branch on private", lanePush("priv", laneOwnerULID, ownerRefs...), true, ""},
		{"unknown pusher, own lane", lanePush("pub", "01J000000000000000000000D4", laneRefs("01J000000000000000000000D4", "fix")...), false, "push_refused"},
		{"no pusher, a lane", lanePush("pub", "", laneRefs(laneContribULID, "fix")...), false, "lane_not_yours"},
	}
	for _, c := range cases {
		v, err := cb.AuthorizePush(context.Background(), c.req)
		if err != nil {
			t.Errorf("%s: err %v", c.name, err)
			continue
		}
		if v.Allow != c.allow || (!c.allow && v.Code != c.code) {
			t.Errorf("%s: verdict %+v; want allow=%v code %q", c.name, v, c.allow, c.code)
		}
		if !v.Allow && !strings.HasPrefix(v.Message, "remote: ") {
			t.Errorf("%s: message %q; want a remote: line", c.name, v.Message)
		}
	}
}

// A writer pushes to a contributor's lane that exists, but never opens one
// under another user's id (NewLanes, which the hook fills from the repo).
func TestAuthorizePushWriterOpensNoLaneForOthers(t *testing.T) {
	cb := laneAccessFixture(t)
	newLane := func(pusher, owner string) gitserver.PushAuthorization {
		req := lanePush("pub", pusher, laneRefs(owner, "fix")...)
		req.NewLanes = []string{refs.LaneStack(owner, "fix").Key()}
		return req
	}
	cases := []struct {
		name  string
		req   gitserver.PushAuthorization
		allow bool
	}{
		{"writer, someone else's new lane", newLane(laneWriterULID, laneContribULID), false},
		{"repo owner, someone else's new lane", newLane(laneOwnerULID, laneContribULID), false},
		{"writer, someone else's existing lane", lanePush("pub", laneWriterULID, laneRefs(laneContribULID, "fix")...), true},
		{"writer, own new lane", newLane(laneWriterULID, laneWriterULID), true},
		{"writer, a malformed new lane", func() gitserver.PushAuthorization {
			req := lanePush("pub", laneWriterULID, laneRefs(laneContribULID, "fix")...)
			req.NewLanes = []string{"@not-a-ulid/fix"}
			return req
		}(), false},
	}
	for _, c := range cases {
		v, err := cb.AuthorizePush(context.Background(), c.req)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if v.Allow != c.allow {
			t.Errorf("%s: verdict %+v; want allow=%v", c.name, v, c.allow)
		}
		if !c.allow && (v.Code != "lane_not_yours" || v.Status != 403 || !strings.Contains(v.Message, "only its owner can open a lane")) {
			t.Errorf("%s: verdict %+v; want a 403 lane_not_yours naming who opens a lane", c.name, v)
		}
	}
}

// orgMemberships is a fixed OrgMembers: each user's org roles by handle.
type orgMemberships map[string]map[string]string

func (m orgMemberships) MembershipsFor(_ context.Context, userULID string) map[string]string {
	return m[userULID]
}

// An org member writes to the org's repos without a grant of their own,
// so their branch push is let through like a writer's.
func TestAuthorizePushOrgMemberWrites(t *testing.T) {
	cb := laneAccessFixture(t)
	cb.d.OrgMembers = orgMemberships{laneContribULID: {"alice": registry.OrgRoleMember}}
	for _, repo := range []string{"pub", "priv"} {
		v, err := cb.AuthorizePush(context.Background(), lanePush(repo, laneContribULID, "refs/heads/main"))
		if err != nil || !v.Allow {
			t.Errorf("%s: verdict %+v, err %v; want an org member's branch push allowed", repo, v, err)
		}
	}
	cb.d.OrgMembers = orgMemberships{laneContribULID: {"someone-else": registry.OrgRoleMember}}
	if v, _ := cb.AuthorizePush(context.Background(), lanePush("pub", laneContribULID, "refs/heads/main")); v.Allow || v.Code != "lane_only" {
		t.Errorf("verdict %+v; want lane_only for a member of another org", v)
	}
}

// A non-writer's refusal to push a branch tells them where to push.
func TestAuthorizePushLaneOnlyHint(t *testing.T) {
	cb := laneAccessFixture(t)
	v, _ := cb.AuthorizePush(context.Background(), lanePush("pub", laneContribULID, "refs/heads/fix"))
	if !strings.Contains(v.Message, "gs submit") || !strings.Contains(v.Message, "refs/heads/fix") {
		t.Errorf("message %q; want the ref and a gs submit hint", v.Message)
	}
}

// A lane's move never becomes a mirror update, whichever operation
// published it.
func TestMirrorUpdatesSkipLanes(t *testing.T) {
	got := mirrorUpdates([]gitserver.BranchMove{
		{Branch: refs.LaneStack(laneContribULID, "fix").Key(), New: "aa"},
		{Branch: "fix", New: "bb"},
	})
	if len(got) != 1 || got[0].Ref != "refs/heads/fix" {
		t.Errorf("mirror updates = %+v; want only refs/heads/fix", got)
	}
}

// Lane objects count against the contributor, never the repo owner: a
// namespace frozen over its plan refuses its members' pushes, but not a
// push that writes only lanes.
func TestPlanGateLetsLanePushesThrough(t *testing.T) {
	fx := newPushGateFixture(t, 3<<30)
	if err := fx.reg.(*registry.PostgresStore).SetVisibility(t.Context(), "alice", "demo", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	if err := fx.cb.d.Users.(*users.PostgresStore).Add(t.Context(), users.User{ULID: laneContribULID, Handle: "bob", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	demo := repotest.RepoID("alice", "demo")
	v, err := fx.cb.AuthorizePush(context.Background(), gitserver.PushAuthorization{Repo: demo, PusherULID: laneContribULID, Refs: laneRefs(laneContribULID, "fix")})
	if err != nil || !v.Allow {
		t.Errorf("lane push into a frozen namespace: %+v, %v; want allowed", v, err)
	}
	v, _ = fx.cb.AuthorizePush(context.Background(), gitserver.PushAuthorization{Repo: demo, PusherULID: "01J000000000000000000000A1", Refs: []string{"refs/heads/fix"}})
	if v.Allow || v.Code != "plan_readonly" {
		t.Errorf("owner branch push into a frozen namespace: %+v; want plan_readonly", v)
	}
}

// A lane push is not one of the namespace's sync operations.
func TestLanePushIsNotMetered(t *testing.T) {
	sqlDB := dbtest.Open(t)
	meter := syncmeter.New(sqlDB)
	cb := New(&config.Config{RepoRoot: t.TempDir()}, Deps{Meter: meter})
	lane := refs.LaneStack(laneContribULID, "fix").Key()
	ctx := context.Background()
	if err := cb.Publish(ctx, gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{Repo: repotest.RepoID("alice", "pub")},
		Cause: gitserver.CausePush, ActorULID: laneContribULID, Lanes: []string{lane}}); err != nil {
		t.Fatal(err)
	}
	if n, _ := meter.Used(ctx, "alice"); n != 0 {
		t.Errorf("namespace usage after a lane push = %d; want 0", n)
	}
	if err := cb.Publish(ctx, gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{Repo: repotest.RepoID("alice", "pub")},
		Cause: gitserver.CausePush, ActorULID: laneOwnerULID, Moves: []gitserver.BranchMove{{Branch: "fix", New: "aa"}}}); err != nil {
		t.Fatal(err)
	}
	if n, _ := meter.Used(ctx, "alice"); n != 1 {
		t.Errorf("namespace usage after a branch push = %d; want 1", n)
	}
}

// A new account's lane pushes are capped per day: each accepted lane push
// counts, and the next past the cap is refused before any ref moves.
func TestNewAccountLanePushCap(t *testing.T) {
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	now := time.Now().UTC().Format(time.RFC3339)
	for _, u := range []users.User{{ULID: laneOwnerULID, Handle: "alice", CreatedAt: "2026-01-01T00:00:00Z"}, {ULID: laneContribULID, Handle: "bob", CreatedAt: now}} {
		if err := us.Add(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	reg := registry.NewPostgresStore(sqlDB)
	if err := reg.Create(t.Context(), registry.Repo{ID: repotest.ID("alice", "pub"), Namespace: "alice", Name: "pub", OwnerULID: laneOwnerULID,
		CreatedAt: "t", Visibility: registry.VisibilityPublic, DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	cb := New(&config.Config{RepoRoot: t.TempDir()}, Deps{Repos: reg, Users: us,
		NewAccounts: newaccount.New(sqlDB, newaccount.Limits{Pushes: 1})})
	ctx := context.Background()
	push := lanePush("pub", laneContribULID, laneRefs(laneContribULID, "fix")...)
	if v, err := cb.AuthorizePush(ctx, push); err != nil || !v.Allow {
		t.Fatalf("first lane push: %+v, %v", v, err)
	}
	if err := cb.Publish(ctx, gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{Repo: repotest.RepoID("alice", "pub")},
		Cause: gitserver.CausePush, ActorULID: laneContribULID, Lanes: []string{refs.LaneStack(laneContribULID, "fix").Key()}}); err != nil {
		t.Fatal(err)
	}
	v, _ := cb.AuthorizePush(ctx, push)
	if v.Allow || v.Code != "new_account_daily" || !strings.Contains(v.Message, "1 lane pushes a day") {
		t.Fatalf("second lane push of a new account: %+v; want new_account_daily", v)
	}
	// The repo's own writers are not held to it.
	if v, _ := cb.AuthorizePush(ctx, lanePush("pub", laneOwnerULID, "refs/heads/fix")); !v.Allow {
		t.Fatalf("owner push: %+v", v)
	}
}

// A user the repo's owners blocked cannot push to it at all.
func TestBlockedUserCannotPush(t *testing.T) {
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	for _, u := range []users.User{{ULID: laneOwnerULID, Handle: "alice", CreatedAt: "t"}, {ULID: laneContribULID, Handle: "bob", CreatedAt: "t"}} {
		if err := us.Add(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	reg := registry.NewPostgresStore(sqlDB)
	if err := reg.Create(t.Context(), registry.Repo{ID: repotest.ID("alice", "pub"), Namespace: "alice", Name: "pub", OwnerULID: laneOwnerULID,
		CreatedAt: "t", Visibility: registry.VisibilityPublic, DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	mod := moderation.New(sqlDB)
	if err := mod.Block(context.Background(), "alice", "pub", laneContribULID, laneOwnerULID); err != nil {
		t.Fatal(err)
	}
	cb := New(&config.Config{RepoRoot: t.TempDir()}, Deps{Repos: reg, Users: us, Moderation: mod})
	v, err := cb.AuthorizePush(context.Background(), lanePush("pub", laneContribULID, laneRefs(laneContribULID, "fix")...))
	if err != nil || v.Allow || v.Code != "blocked" {
		t.Fatalf("blocked user's lane push = %+v, %v; want blocked", v, err)
	}
}

// The git side's own stack gate: whatever a route admitted, a server
// stack operation writes another user's stack only for a writer.
func TestAuthorizeStack(t *testing.T) {
	cb := laneAccessFixture(t)
	own, theirs := refs.LaneStack(laneContribULID, "fix").Key(), refs.LaneStack(laneWriterULID, "fix").Key()
	for _, c := range []struct {
		name, repo, actor, key string
		allow                  bool
	}{
		{"contributor, own lane", "pub", laneContribULID, own, true},
		{"contributor, an owner branch", "pub", laneContribULID, "feature", false},
		{"contributor, someone else's lane", "pub", laneContribULID, theirs, false},
		{"contributor, own lane on a private repo", "priv", laneContribULID, own, false},
		{"writer, an owner branch", "pub", laneWriterULID, "feature", true},
		{"writer, a contributor's lane", "pub", laneWriterULID, own, true},
		{"no actor (the server)", "pub", "", "feature", true},
	} {
		v, err := cb.AuthorizeStack(context.Background(), repotest.RepoID("alice", c.repo), c.actor, c.key)
		if err != nil || v.Allow != c.allow {
			t.Errorf("%s: %+v, %v; want allow=%v", c.name, v, err, c.allow)
		}
	}
}

// An org member changes any stack of the org's repos without a grant of
// their own, as their branch push does.
func TestAuthorizeStackOrgMemberWrites(t *testing.T) {
	cb := laneAccessFixture(t)
	cb.d.OrgMembers = orgMemberships{laneContribULID: {"alice": registry.OrgRoleMember}}
	for _, repo := range []string{"pub", "priv"} {
		v, err := cb.AuthorizeStack(context.Background(), repotest.RepoID("alice", repo), laneContribULID, "feature")
		if err != nil || !v.Allow {
			t.Errorf("%s: %+v, %v; want an org member's stack operation allowed", repo, v, err)
		}
	}
	cb.d.OrgMembers = orgMemberships{laneContribULID: {"someone-else": registry.OrgRoleMember}}
	if v, _ := cb.AuthorizeStack(context.Background(), repotest.RepoID("alice", "pub"), laneContribULID, "feature"); v.Allow || v.Code != "lane_only" {
		t.Errorf("%+v; want lane_only for a member of another org", v)
	}
}

// A block list that cannot be read refuses the stack operation, and says
// so rather than calling the actor blocked.
func TestAuthorizeStackBlockListUnreadable(t *testing.T) {
	cb := laneAccessFixture(t)
	modDB := dbtest.Open(t)
	cb.d.Moderation = moderation.New(modDB)
	if err := modDB.Close(); err != nil {
		t.Fatal(err)
	}
	v, err := cb.AuthorizeStack(context.Background(), repotest.RepoID("alice", "pub"), laneWriterULID, "feature")
	if err != nil || v.Allow || v.Code != "forbidden" || !strings.Contains(v.Message, "could not be read") {
		t.Fatalf("%+v, %v; want forbidden, the block list could not be read", v, err)
	}
}

// A tag is an owner ref: a lane contributor cannot push one at all, a
// writer creates tags but cannot delete them, and an owner (an owner
// collaborator, a site admin) deletes them.
func TestAuthorizePushTags(t *testing.T) {
	cb := laneAccessFixture(t)
	const ownerCollab = "01J000000000000000000000E5" // dave, owner grant
	const admin = "01J000000000000000000000F6"       // erin, site admin
	for _, u := range []users.User{
		{ULID: ownerCollab, Handle: "dave", CreatedAt: "t"},
		{ULID: admin, Handle: "erin", CreatedAt: "t", IsAdmin: true},
	} {
		if err := cb.d.Users.Add(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	if err := cb.d.Repos.SetGrant(t.Context(), "alice", "pub", ownerCollab, registry.RoleOwner, laneOwnerULID); err != nil {
		t.Fatal(err)
	}
	tagPush := func(pusher string, deletes ...string) gitserver.PushAuthorization {
		req := lanePush("pub", pusher, "refs/tags/v1")
		req.TagDeletes = deletes
		return req
	}
	cases := []struct {
		name  string
		req   gitserver.PushAuthorization
		allow bool
		code  string
	}{
		{"contributor, tag create", tagPush(laneContribULID), false, "lane_only"},
		{"contributor, tag delete", tagPush(laneContribULID, "refs/tags/v1"), false, "lane_only"},
		{"writer, tag create", tagPush(laneWriterULID), true, ""},
		{"writer, tag delete", tagPush(laneWriterULID, "refs/tags/v1"), false, "tag_delete_owner"},
		{"owner, tag delete", tagPush(laneOwnerULID, "refs/tags/v1"), true, ""},
		{"owner collaborator, tag delete", tagPush(ownerCollab, "refs/tags/v1"), true, ""},
		{"site admin, tag delete", tagPush(admin, "refs/tags/v1"), true, ""},
	}
	for _, c := range cases {
		v, err := cb.AuthorizePush(context.Background(), c.req)
		if err != nil {
			t.Errorf("%s: err %v", c.name, err)
			continue
		}
		if v.Allow != c.allow || (!c.allow && v.Code != c.code) {
			t.Errorf("%s: verdict %+v; want allow=%v code %q", c.name, v, c.allow, c.code)
		}
	}
}
