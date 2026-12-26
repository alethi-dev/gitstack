package gitcallbacks

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// The per-ref rule of a scoped token: its branches and their manifests,
// created, moved, force-moved or deleted; never the base branch, another
// branch, a tag, a lane, a note or another refs/gitstack/* ref.
func TestScopedRefRule(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	tok := scopedtokens.Token{Scopes: []string{"read", "push"}, Branches: []string{"sync-upstream", "bot/*"}}
	everything := scopedtokens.Token{Scopes: []string{"read", "push"}, Branches: []string{"*"}}
	for _, tc := range []struct {
		name string
		tok  scopedtokens.Token
		u    gitserver.RefUpdate
		ok   bool
	}{
		{"create its branch", tok, gitserver.RefUpdate{Ref: "refs/heads/sync-upstream", Old: zeroRef, New: a}, true},
		{"move its branch", tok, gitserver.RefUpdate{Ref: "refs/heads/sync-upstream", Old: a, New: b}, true},
		{"force-move its branch", tok, gitserver.RefUpdate{Ref: "refs/heads/sync-upstream", Old: b, New: a}, true},
		{"delete its branch", tok, gitserver.RefUpdate{Ref: "refs/heads/sync-upstream", Old: a, New: zeroRef}, true},
		{"its manifest", tok, gitserver.RefUpdate{Ref: "refs/gitstack/branches/sync-upstream/manifest", Old: zeroRef, New: a}, true},
		{"delete its manifest", tok, gitserver.RefUpdate{Ref: "refs/gitstack/branches/sync-upstream/manifest", Old: a, New: zeroRef}, true},
		{"a matching branch with /", tok, gitserver.RefUpdate{Ref: "refs/heads/bot/a", Old: zeroRef, New: a}, true},
		{"its manifest, with /", tok, gitserver.RefUpdate{Ref: "refs/gitstack/branches/bot/a/manifest", Old: zeroRef, New: a}, true},
		{"* does not cross /", tok, gitserver.RefUpdate{Ref: "refs/heads/bot/a/b", Old: zeroRef, New: a}, false},
		{"a deeper branch's manifest", tok, gitserver.RefUpdate{Ref: "refs/gitstack/branches/sync-upstream/x/manifest", Old: zeroRef, New: a}, false},
		{"another branch", tok, gitserver.RefUpdate{Ref: "refs/heads/feature", Old: a, New: b}, false},
		{"another branch's manifest", tok, gitserver.RefUpdate{Ref: "refs/gitstack/branches/feature/manifest", Old: a, New: b}, false},
		{"the base branch", everything, gitserver.RefUpdate{Ref: "refs/heads/main", Old: a, New: b}, false},
		{"the base branch's manifest", everything, gitserver.RefUpdate{Ref: "refs/gitstack/branches/main/manifest", Old: zeroRef, New: a}, false},
		{"delete the base branch", everything, gitserver.RefUpdate{Ref: "refs/heads/main", Old: a, New: zeroRef}, false},
		{"a tag", everything, gitserver.RefUpdate{Ref: "refs/tags/v1", Old: zeroRef, New: a}, false},
		{"a lane", everything, gitserver.RefUpdate{Ref: "refs/lanes/01J000000000000000000000B2/x", Old: zeroRef, New: a}, false},
		{"a lane manifest", everything, gitserver.RefUpdate{Ref: "refs/gitstack/lanes/01J000000000000000000000B2/x/manifest", Old: zeroRef, New: a}, false},
		{"a note", everything, gitserver.RefUpdate{Ref: "refs/notes/commits", Old: zeroRef, New: a}, false},
		{"another refs/gitstack ref", everything, gitserver.RefUpdate{Ref: "refs/gitstack/reviews/R1", Old: zeroRef, New: a}, false},
		{"a branches ref that is no manifest", everything, gitserver.RefUpdate{Ref: "refs/gitstack/branches/x/other", Old: zeroRef, New: a}, false},
		{"a malformed manifest ref", everything, gitserver.RefUpdate{Ref: "refs/gitstack/branches//manifest", Old: zeroRef, New: a}, false},
		{"without push", scopedtokens.Token{Scopes: []string{"read"}}, gitserver.RefUpdate{Ref: "refs/heads/sync-upstream", Old: zeroRef, New: a}, false},
	} {
		msg := scopedRefRule(tc.tok, "alice/dotfiles", "main", tc.u)
		if (msg == "") != tc.ok {
			t.Errorf("%s: allowed = %v, want %v (%q)", tc.name, msg == "", tc.ok, msg)
		}
		if msg != "" && !strings.Contains(msg, "alice/dotfiles") {
			t.Errorf("%s: message %q does not name the repo", tc.name, msg)
		}
	}
	if msg := scopedRefRule(tok, "alice/dotfiles", "main", gitserver.RefUpdate{Ref: "refs/heads/main", Old: a, New: b}); msg != "this token may push only sync-upstream, bot/* on alice/dotfiles, not main (the base branch, which changes only through a land)" {
		t.Errorf("base branch message = %q", msg)
	}
}

// scopedPushFixture is laneAccessFixture's alice/pub and alice/priv
// (carol writes both, bob has no grant) with a scoped token store.
func scopedPushFixture(t *testing.T) (*Callbacks, *scopedtokens.Store) {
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
	st := scopedtokens.NewStore(sqlDB, sqlDB)
	return New(&config.Config{RepoRoot: t.TempDir()}, Deps{Repos: reg, Users: us, ScopedTokens: st}), st
}

// scopedPush is a push to alice/repo by pusher with token, updating refs
// (each created).
func scopedPush(repo, pusher, token string, refNames ...string) gitserver.PushAuthorization {
	req := gitserver.PushAuthorization{Repo: repotest.RepoID("alice", repo), PusherULID: pusher, TokenID: token, Refs: refNames}
	for _, ref := range refNames {
		req.Updates = append(req.Updates, gitserver.RefUpdate{Ref: ref, Old: zeroRef, New: strings.Repeat("a", 40)})
	}
	return req
}

// AuthorizePush holds a scoped token's push to the token's repo and
// branches, then to its user's own access.
func TestAuthorizePushScopedToken(t *testing.T) {
	cb, st := scopedPushFixture(t)
	ctx := context.Background()
	day := time.Now().Add(24 * time.Hour)
	push := scopedtokens.Spec{Scopes: []string{"push"}, Branches: []string{"sync-*"}}
	mint := func(user, repo string, spec scopedtokens.Spec, expires time.Time) string {
		t.Helper()
		_, tok, err := st.Create(ctx, user, repotest.ID("alice", repo), "t", spec, expires)
		if err != nil {
			t.Fatal(err)
		}
		return tok.ID
	}
	carol := mint(laneWriterULID, "priv", push, day)
	carolPub := mint(laneWriterULID, "pub", push, day)
	carolRead := mint(laneWriterULID, "priv", scopedtokens.Spec{}, day)
	carolAll := mint(laneWriterULID, "priv", scopedtokens.Spec{Scopes: []string{"push"}, Branches: []string{"*"}}, day)
	expired := mint(laneWriterULID, "priv", push, time.Now().Add(-time.Minute))
	bob := mint(laneContribULID, "priv", push, day)
	revoked := mint(laneWriterULID, "priv", push, day)
	if err := st.Delete(ctx, revoked); err != nil {
		t.Fatal(err)
	}
	stack := []string{"refs/heads/sync-1", "refs/gitstack/branches/sync-1/manifest"}
	for _, tc := range []struct {
		name  string
		req   gitserver.PushAuthorization
		allow bool
		code  string
	}{
		{"its branch and manifest", scopedPush("priv", laneWriterULID, carol, stack...), true, ""},
		{"the base branch", scopedPush("priv", laneWriterULID, carolAll, "refs/heads/main"), false, "token_scope"},
		{"another branch", scopedPush("priv", laneWriterULID, carol, "refs/heads/feature"), false, "token_scope"},
		{"its branch and another", scopedPush("priv", laneWriterULID, carol, "refs/heads/sync-1", "refs/heads/feature"), false, "token_scope"},
		{"a tag", scopedPush("priv", laneWriterULID, carolAll, "refs/tags/v1"), false, "token_scope"},
		{"another repo", scopedPush("priv", laneWriterULID, carolPub, stack...), false, "token_scope"},
		{"read only", scopedPush("priv", laneWriterULID, carolRead, stack...), false, "token_scope"},
		{"expired", scopedPush("priv", laneWriterULID, expired, stack...), false, "token_expired"},
		{"revoked", scopedPush("priv", laneWriterULID, revoked, stack...), false, "token_scope"},
		{"another pusher's token", scopedPush("priv", laneContribULID, carol, stack...), false, "token_scope"},
		{"a user without write", scopedPush("priv", laneContribULID, bob, stack...), false, "lane_only"},
		{"no token: the writer pushes main", scopedPush("priv", laneWriterULID, "", "refs/heads/main"), true, ""},
	} {
		v, err := cb.AuthorizePush(ctx, tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if v.Allow != tc.allow || (!tc.allow && v.Code != tc.code) {
			t.Errorf("%s: allow %v code %q (%q), want allow %v code %q", tc.name, v.Allow, v.Code, v.Message, tc.allow, tc.code)
		}
		if strings.HasPrefix(v.Code, "token_") && !strings.HasPrefix(v.Message, scopedRefusalTag) {
			t.Errorf("%s: message %q does not start with %q", tc.name, v.Message, scopedRefusalTag)
		}
	}
	// With no store wired, a scoped push is refused, never let through.
	bare := New(&config.Config{RepoRoot: t.TempDir()}, Deps{Repos: cb.d.Repos, Users: cb.d.Users})
	if v, _ := bare.AuthorizePush(ctx, scopedPush("priv", laneWriterULID, carol, stack...)); v.Allow {
		t.Error("a scoped push went through with no token store wired")
	}
}

// An accepted push made with a scoped token is audited with the token's
// id and every ref it updated, a manifest-only push and a delete included;
// a push with no token writes no such row.
func TestScopedPushIsAudited(t *testing.T) {
	sqlDB := dbtest.Open(t)
	cb := New(&config.Config{RepoRoot: t.TempDir()}, Deps{Audit: adminstate.NewAuditWriter(sqlDB)})
	repo := gitserver.RepoIDFor(repotest.ID("alice", "priv"), "alice", "priv")
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	manifest := "refs/gitstack/branches/sync-1/manifest " + a + " " + b
	deleted := "refs/heads/sync-2 " + a + " " + zeroRef
	cb.recordPushActivity(gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{Repo: repo}, ActorULID: laneWriterULID, ActorAgent: true,
		ActorToken: "01TOKEN", StackPush: true, TokenUpdates: []gitserver.RefUpdate{
			{Ref: "refs/gitstack/branches/sync-1/manifest", Old: a, New: b},
		}})
	cb.recordPushActivity(gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{Repo: repo}, ActorULID: laneWriterULID, ActorAgent: true,
		ActorToken: "01TOKEN", Moves: []gitserver.BranchMove{{Branch: "sync-2", Old: a, New: zeroRef}}, TokenUpdates: []gitserver.RefUpdate{
			{Ref: "refs/heads/sync-2", Old: a, New: zeroRef},
		}})
	cb.recordPushActivity(gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{Repo: repo}, ActorULID: laneWriterULID,
		Moves: []gitserver.BranchMove{{Branch: "main", New: a}}})
	rows, err := sqlDB.Query(`SELECT actor_ulid, target_id, args FROM admin_audit WHERE action = 'token.push'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var actor, target, args string
		if err := rows.Scan(&actor, &target, &args); err != nil {
			t.Fatal(err)
		}
		if actor != laneWriterULID || target != "01TOKEN" {
			t.Errorf("row = %s %s %s", actor, target, args)
		}
		got = append(got, args)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if all := strings.Join(got, "\n"); len(got) != 2 || !strings.Contains(all, manifest) || !strings.Contains(all, deleted) {
		t.Errorf("token.push rows = %q; want the manifest push and the delete", got)
	}
}

// A site admin's push skips the plan gate; the same admin's scoped token
// does not: it keeps none of the staff bypasses.
func TestScopedPushHasNoAdminBypass(t *testing.T) {
	fx := newPushGateFixture(t, 3<<30)
	ctx := context.Background()
	const root = "01J000000000000000000000R9"
	if err := fx.cb.d.Users.(*users.PostgresStore).Add(ctx, users.User{ULID: root, Handle: "root", CreatedAt: "t", IsAdmin: true}); err != nil {
		t.Fatal(err)
	}
	st := scopedtokens.NewStore(fx.db, fx.db)
	fx.cb.d.ScopedTokens = st
	_, tok, err := st.Create(ctx, root, repotest.ID("alice", "demo"), "t",
		scopedtokens.Spec{Scopes: []string{"push"}, Branches: []string{"fix"}}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	push := scopedPush("demo", root, "", "refs/heads/fix")
	if v, _ := fx.cb.AuthorizePush(ctx, push); !v.Allow {
		t.Errorf("the site admin's own push into a frozen namespace: %+v; want allowed", v)
	}
	push.TokenID = tok.ID
	if v, _ := fx.cb.AuthorizePush(ctx, push); v.Allow || v.Code != "plan_readonly" {
		t.Errorf("the site admin's scoped token's push: %+v; want plan_readonly", v)
	}
}
