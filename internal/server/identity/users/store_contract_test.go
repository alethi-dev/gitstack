package users

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// runStoreContract is the shared contract every Store impl must pass.
// Call it from each impl's test file:
// runStoreContract(t, func(t *testing.T) Store { return NewPostgresStore(...) }).
func runStoreContract(t *testing.T, newStore func(t *testing.T) Store) {
	t.Helper()

	t.Run("AddAndLookup", func(t *testing.T) {
		s := newStore(t)
		uid, _ := ulid.New()
		u := User{ULID: uid, Handle: "alice", DisplayName: "Alice", Email: "alice@example.com",
			CreatedAt: "2026-05-19T00:00:00Z"}
		if err := s.Add(context.Background(), u); err != nil {
			t.Fatalf("Add: %v", err)
		}
		got, ok := s.ByULID(context.Background(), uid)
		if !ok || got.Handle != "alice" {
			t.Errorf("ByULID = (%+v, %v)", got, ok)
		}
		if got, ok := s.ByHandle(context.Background(), "alice"); !ok || got.ULID != uid {
			t.Errorf("ByHandle = (%+v, %v)", got, ok)
		}
		if got, ok := s.ByEmail(context.Background(), "ALICE@example.com"); !ok || got.ULID != uid {
			t.Errorf("ByEmail (case) = (%+v, %v)", got, ok)
		}
	})

	t.Run("ByULIDs", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		var ids []string
		for _, h := range []string{"ann", "ben", "cat"} {
			uid, _ := ulid.New()
			if err := s.Add(ctx, User{ULID: uid, Handle: h, DisplayName: h, CreatedAt: "2026-05-19T00:00:00Z"}); err != nil {
				t.Fatalf("Add: %v", err)
			}
			ids = append(ids, uid)
		}
		missing, _ := ulid.New()
		got, err := s.ByULIDs(ctx, []string{ids[2], ids[0], ids[0], missing, ""})
		if err != nil {
			t.Fatalf("ByULIDs: %v", err)
		}
		if len(got) != 2 || got[ids[0]] == nil || got[ids[0]].Handle != "ann" || got[ids[2]] == nil || got[ids[2]].Handle != "cat" {
			t.Errorf("ByULIDs = %+v, want ann and cat alone", got)
		}
		if got, err := s.ByULIDs(ctx, nil); err != nil || len(got) != 0 {
			t.Errorf("ByULIDs(nil) = %v, %v", got, err)
		}
	})

	t.Run("AddRejectsDuplicateULID", func(t *testing.T) {
		s := newStore(t)
		uid, _ := ulid.New()
		_ = s.Add(context.Background(), User{ULID: uid, Handle: "a", DisplayName: "A", CreatedAt: "t"})
		if err := s.Add(context.Background(), User{ULID: uid, Handle: "b", DisplayName: "B", CreatedAt: "t"}); err == nil {
			t.Errorf("duplicate ULID accepted")
		}
	})

	t.Run("AddRejectsDuplicateHandle", func(t *testing.T) {
		s := newStore(t)
		a, _ := ulid.New()
		b, _ := ulid.New()
		_ = s.Add(context.Background(), User{ULID: a, Handle: "x", DisplayName: "X", CreatedAt: "t"})
		if err := s.Add(context.Background(), User{ULID: b, Handle: "x", DisplayName: "Y", CreatedAt: "t"}); err == nil {
			t.Errorf("duplicate handle accepted")
		}
	})

	t.Run("AddRejectsInvalidHandle", func(t *testing.T) {
		s := newStore(t)
		uid, _ := ulid.New()
		for _, bad := range []string{"", "Alice", "alice!", "-alice", "alice--bad", "thisisaveryveryveryveryveryveryverylonghandle"} {
			if err := s.Add(context.Background(), User{ULID: uid, Handle: bad, DisplayName: "X", CreatedAt: "t"}); err == nil {
				t.Errorf("handle %q accepted", bad)
			}
		}
	})

	t.Run("Update", func(t *testing.T) {
		s := newStore(t)
		uid, _ := ulid.New()
		_ = s.Add(context.Background(), User{ULID: uid, Handle: "z", DisplayName: "Z", CreatedAt: "t"})
		u, _ := s.ByULID(context.Background(), uid)
		updated := *u
		updated.DisplayName, updated.Email = "Zed", "zed@example.com"
		if err := s.Update(context.Background(), updated); err != nil {
			t.Fatalf("Update: %v", err)
		}
		got, _ := s.ByULID(context.Background(), uid)
		if got.DisplayName != "Zed" || got.Email != "zed@example.com" {
			t.Errorf("profile after Update = (%q, %q); want (Zed, zed@example.com)", got.DisplayName, got.Email)
		}
	})

	// A site admin's disable or demotion (SetAccess) survives a full-row
	// Update from a copy read before it, such as the request-memoized user
	// of a request that was in flight, and an Update cannot set them at all.
	t.Run("UpdateLeavesAccess", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		keep, _ := ulid.New()
		_ = s.Add(ctx, User{ULID: keep, Handle: "keeper", CreatedAt: "t", IsAdmin: true})
		uid, _ := ulid.New()
		_ = s.Add(ctx, User{ULID: uid, Handle: "z", DisplayName: "Z", CreatedAt: "t", IsAdmin: true})
		stale, _ := s.ByULID(ctx, uid)
		no, yes := false, true
		if _, err := s.SetAccess(ctx, uid, AccessChange{Admin: &no, Disabled: &yes}); err != nil {
			t.Fatalf("SetAccess: %v", err)
		}
		next := *stale
		next.DisplayName = "Zed"
		if err := s.Update(ctx, next); err != nil {
			t.Fatalf("Update: %v", err)
		}
		got, _ := s.ByULID(ctx, uid)
		if got.IsAdmin || !got.Disabled {
			t.Errorf("after a stale Update: IsAdmin=%v Disabled=%v; want false, true", got.IsAdmin, got.Disabled)
		}
		if got.DisplayName != "Zed" {
			t.Errorf("DisplayName = %q; want Zed", got.DisplayName)
		}
		next = *got
		next.IsAdmin, next.Disabled = true, false
		if err := s.Update(ctx, next); err != nil {
			t.Fatalf("Update: %v", err)
		}
		if got, _ := s.ByULID(ctx, uid); got.IsAdmin || !got.Disabled {
			t.Errorf("Update wrote the access flags: IsAdmin=%v Disabled=%v", got.IsAdmin, got.Disabled)
		}
	})

	// PostAsSelf, the installations and the GitHub App tokens are each
	// written alone: a stale full-row Update cannot roll them back, nor
	// can one setter's copy roll back another's column.
	t.Run("NarrowSettersSurviveStaleUpdate", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		uid, _ := ulid.New()
		_ = s.Add(ctx, User{ULID: uid, Handle: "z", DisplayName: "Z", CreatedAt: "t"})
		stale, _ := s.ByULID(ctx, uid)
		if err := s.SetPostAsSelf(ctx, uid, true); err != nil {
			t.Fatalf("SetPostAsSelf: %v", err)
		}
		if err := s.SetGitHubInstallations(ctx, uid, []int64{7, 9}); err != nil {
			t.Fatalf("SetGitHubInstallations: %v", err)
		}
		toks := GitHubAppTokens{AccessToken: "a", AccessTokenExpiresAt: "t1", RefreshToken: "r", RefreshTokenExpiresAt: "t2"}
		if err := s.SetGitHubAppTokens(ctx, uid, toks); err != nil {
			t.Fatalf("SetGitHubAppTokens: %v", err)
		}
		next := *stale
		next.DisplayName = "Zed"
		if err := s.Update(ctx, next); err != nil {
			t.Fatalf("Update: %v", err)
		}
		got, _ := s.ByULID(ctx, uid)
		if !got.PostAsSelf || !slices.Equal(got.GitHubInstallations, []int64{7, 9}) {
			t.Errorf("after a stale Update: PostAsSelf=%v installations=%v", got.PostAsSelf, got.GitHubInstallations)
		}
		if got.GitHubAppAccessToken != "a" || got.GitHubAppAccessTokenExpiresAt != "t1" ||
			got.GitHubAppRefreshToken != "r" || got.GitHubAppRefreshTokenExpiresAt != "t2" {
			t.Errorf("tokens after a stale Update = %+v", got)
		}
		missing := "01NOSUCHUSER0000000000000"
		if err := s.SetPostAsSelf(ctx, missing, true); !errors.Is(err, ErrNotFound) {
			t.Errorf("SetPostAsSelf(missing) = %v; want ErrNotFound", err)
		}
		if err := s.SetGitHubInstallations(ctx, missing, nil); !errors.Is(err, ErrNotFound) {
			t.Errorf("SetGitHubInstallations(missing) = %v; want ErrNotFound", err)
		}
		if err := s.SetGitHubAppTokens(ctx, missing, toks); !errors.Is(err, ErrNotFound) {
			t.Errorf("SetGitHubAppTokens(missing) = %v; want ErrNotFound", err)
		}
	})

	// Update writes everything but the GitHub account: a caller holding a
	// copy read before a connect cannot undo it.
	t.Run("UpdateLeavesGitHubAccount", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		uid, _ := ulid.New()
		_ = s.Add(ctx, User{ULID: uid, Handle: "z", DisplayName: "Z", CreatedAt: "t"})
		stale, _ := s.ByULID(ctx, uid)
		if _, err := s.SetGitHubAccount(ctx, uid, GitHubAccount{ID: 77, Login: "zed", AvatarURL: "https://a/77"}); err != nil {
			t.Fatalf("SetGitHubAccount: %v", err)
		}
		next := *stale
		next.DisplayName = "Zed"
		if err := s.Update(ctx, next); err != nil {
			t.Fatalf("Update: %v", err)
		}
		got, _ := s.ByULID(ctx, uid)
		if got.DisplayName != "Zed" {
			t.Errorf("DisplayName = %q; want Zed", got.DisplayName)
		}
		if got.GitHubID != 77 || got.GitHubLogin != "zed" || got.GitHubAvatarURL != "https://a/77" {
			t.Errorf("GitHub account after a stale Update = (%d, %q, %q); want (77, zed, https://a/77)",
				got.GitHubID, got.GitHubLogin, got.GitHubAvatarURL)
		}

		// Nor can an Update that sets them on purpose.
		next = *got
		next.GitHubID, next.GitHubLogin, next.GitHubAvatarURL = 78, "other", ""
		if err := s.Update(ctx, next); err != nil {
			t.Fatalf("Update: %v", err)
		}
		if got, _ := s.ByULID(ctx, uid); got.GitHubID != 77 || got.GitHubLogin != "zed" {
			t.Errorf("Update wrote the GitHub account: (%d, %q)", got.GitHubID, got.GitHubLogin)
		}
	})

	// The commit identity is written alone, cleaned, and a stale full-row
	// Update cannot roll it back.
	t.Run("SetCommitIdentity", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		uid, _ := ulid.New()
		_ = s.Add(ctx, User{ULID: uid, Handle: "z", DisplayName: "Z", CreatedAt: "t"})
		stale, _ := s.ByULID(ctx, uid)
		if err := s.SetCommitIdentity(ctx, uid, "  Zed   Q ", "z@example.com"); err != nil {
			t.Fatalf("SetCommitIdentity: %v", err)
		}
		got, _ := s.ByULID(ctx, uid)
		if got.CommitName != "Zed Q" || got.CommitEmail != "z@example.com" {
			t.Errorf("commit identity = (%q, %q); want (Zed Q, z@example.com)", got.CommitName, got.CommitEmail)
		}
		next := *stale
		next.DisplayName = "Zed"
		if err := s.Update(ctx, next); err != nil {
			t.Fatalf("Update: %v", err)
		}
		if got, _ := s.ByULID(ctx, uid); got.CommitName != "Zed Q" || got.CommitEmail != "z@example.com" {
			t.Errorf("a stale Update rolled the commit identity back to (%q, %q)", got.CommitName, got.CommitEmail)
		}
		if err := s.SetCommitIdentity(ctx, uid, "Ev<il>", ""); !errors.Is(err, ErrCommitName) {
			t.Errorf("a name with angle brackets: %v; want ErrCommitName", err)
		}
		if err := s.SetCommitIdentity(ctx, uid, "", ""); err != nil {
			t.Fatalf("SetCommitIdentity back to the default: %v", err)
		}
		if got, _ := s.ByULID(ctx, uid); got.CommitName != "" || got.CommitEmail != "" {
			t.Errorf("after the reset: (%q, %q); want the default", got.CommitName, got.CommitEmail)
		}
		if err := s.SetCommitIdentity(ctx, "01NOSUCHUSER0000000000000", "", ""); !errors.Is(err, ErrNotFound) {
			t.Errorf("a missing user: %v; want ErrNotFound", err)
		}
	})

	t.Run("SetAccess", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		add := func(h string, admin bool) string {
			uid, _ := ulid.New()
			if err := s.Add(ctx, User{ULID: uid, Handle: h, DisplayName: h, CreatedAt: "2026-05-19T00:00:00Z", IsAdmin: admin}); err != nil {
				t.Fatalf("Add %s: %v", h, err)
			}
			return uid
		}
		yes, no := true, false
		ann, ben := add("ann", true), add("ben", false)

		// The only admin who can sign in keeps it: neither demoted nor
		// disabled, and nothing changes.
		if _, err := s.SetAccess(ctx, ann, AccessChange{Admin: &no}); !errors.Is(err, ErrLastAdmin) {
			t.Fatalf("demote the last admin: %v; want ErrLastAdmin", err)
		}
		if _, err := s.SetAccess(ctx, ann, AccessChange{Disabled: &yes}); !errors.Is(err, ErrLastAdmin) {
			t.Fatalf("disable the last admin: %v; want ErrLastAdmin", err)
		}
		if got, _ := s.ByULID(ctx, ann); !got.ActiveAdmin() {
			t.Fatalf("ann after the refusals = %+v; want an active admin", got)
		}

		// A disabled admin is no admin who can sign in: with ben made an
		// admin and disabled, ann is still the last.
		got, err := s.SetAccess(ctx, ben, AccessChange{Admin: &yes, Disabled: &yes})
		if err != nil || !got.IsAdmin || !got.Disabled {
			t.Fatalf("SetAccess(ben admin, disabled) = %+v, %v", got, err)
		}
		if _, err := s.SetAccess(ctx, ann, AccessChange{Admin: &no}); !errors.Is(err, ErrLastAdmin) {
			t.Fatalf("demote ann beside a disabled admin: %v; want ErrLastAdmin", err)
		}

		// Once ben can sign in, ann may go.
		if _, err := s.SetAccess(ctx, ben, AccessChange{Disabled: &no}); err != nil {
			t.Fatalf("enable ben: %v", err)
		}
		got, err = s.SetAccess(ctx, ann, AccessChange{Admin: &no})
		if err != nil || got.IsAdmin {
			t.Fatalf("demote ann = %+v, %v", got, err)
		}
		if got, _ := s.ByULID(ctx, ann); got.IsAdmin || got.Disabled {
			t.Fatalf("ann stored = %+v; want a plain account", got)
		}

		// No change at all writes nothing and answers the user.
		if got, err := s.SetAccess(ctx, ann, AccessChange{}); err != nil || got.Handle != "ann" {
			t.Fatalf("empty change = %+v, %v", got, err)
		}
		missing, _ := ulid.New()
		if _, err := s.SetAccess(ctx, missing, AccessChange{Disabled: &yes}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing user: %v; want ErrNotFound", err)
		}
	})

	t.Run("SetGitHubAccount", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		ana, _ := ulid.New()
		bo, _ := ulid.New()
		_ = s.Add(ctx, User{ULID: ana, Handle: "ana", CreatedAt: "t"})
		_ = s.Add(ctx, User{ULID: bo, Handle: "bo", CreatedAt: "t"})

		if _, err := s.SetGitHubAccount(ctx, ana, GitHubAccount{ID: 5, Login: "ana-gh", AvatarURL: "https://a/5"}); err != nil {
			t.Fatalf("connect: %v", err)
		}
		if got, ok, err := s.ByGitHubID(ctx, 5); err != nil || !ok || got.ULID != ana || got.GitHubLogin != "ana-gh" {
			t.Fatalf("ByGitHubID(5) = (%+v, %v, %v); want ana", got, ok, err)
		}
		// The same account again refreshes its login and avatar.
		if _, err := s.SetGitHubAccount(ctx, ana, GitHubAccount{ID: 5, Login: "ana-renamed", AvatarURL: "https://a/5b"}); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		if got, _ := s.ByULID(ctx, ana); got.GitHubLogin != "ana-renamed" || got.GitHubAvatarURL != "https://a/5b" {
			t.Errorf("after refresh: login %q, avatar %q", got.GitHubLogin, got.GitHubAvatarURL)
		}
		// Another user cannot take it.
		if _, err := s.SetGitHubAccount(ctx, bo, GitHubAccount{ID: 5, Login: "ana-renamed"}); !errors.Is(err, ErrGitHubAccountTaken) {
			t.Errorf("taking ana's account = %v; want ErrGitHubAccountTaken", err)
		}
		// A user with an account cannot swap it for another.
		if _, err := s.SetGitHubAccount(ctx, ana, GitHubAccount{ID: 6, Login: "ana-alt"}); !errors.Is(err, ErrGitHubAccountMismatch) {
			t.Errorf("swapping ana's account = %v; want ErrGitHubAccountMismatch", err)
		}
		if got, _ := s.ByULID(ctx, bo); got.GitHubID != 0 {
			t.Errorf("bo GitHubID = %d after refusals; want 0", got.GitHubID)
		}
		if got, _ := s.ByULID(ctx, ana); got.GitHubID != 5 {
			t.Errorf("ana GitHubID = %d after refusals; want 5", got.GitHubID)
		}

		missing, _ := ulid.New()
		if _, err := s.SetGitHubAccount(ctx, missing, GitHubAccount{ID: 9, Login: "x"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("missing user = %v; want ErrNotFound", err)
		}
		for _, bad := range []GitHubAccount{{ID: 0, Login: "x"}, {ID: -1, Login: "x"}, {ID: 9}} {
			if _, err := s.SetGitHubAccount(ctx, bo, bad); err == nil {
				t.Errorf("SetGitHubAccount(%+v) accepted", bad)
			}
		}
	})

	t.Run("Delete", func(t *testing.T) {
		s := newStore(t)
		uid, _ := ulid.New()
		_ = s.Add(context.Background(), User{ULID: uid, Handle: "z", DisplayName: "Z", CreatedAt: "t"})
		if err := s.Delete(context.Background(), uid); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, ok := s.ByULID(context.Background(), uid); ok {
			t.Errorf("user still present after Delete")
		}
	})

	t.Run("ByGitHubIDHitAndMiss", func(t *testing.T) {
		s := newStore(t)
		uid, _ := ulid.New()
		_ = s.Add(context.Background(), User{
			ULID: uid, Handle: "alice", DisplayName: "Alice",
			CreatedAt: "2026-05-29T00:00:00Z", GitHubID: 99,
			GitHubLogin: "alice",
		})
		got, ok, err := s.ByGitHubID(context.Background(), 99)
		if err != nil || !ok || got.ULID != uid {
			t.Errorf("ByGitHubID(hit) = (%+v, %v, %v)", got, ok, err)
		}
		// A miss is a normal outcome: ok=false with a NIL error. A
		// non-nil error is reserved for store-read failures.
		if _, ok, err := s.ByGitHubID(context.Background(), 12345); ok || err != nil {
			t.Errorf("ByGitHubID(miss) = (ok=%v, err=%v); want (false, nil)", ok, err)
		}
		// GitHubID=0 must NEVER match, even though the store may hold
		// legacy users with GitHubID=0.
		if _, ok, err := s.ByGitHubID(context.Background(), 0); ok || err != nil {
			t.Errorf("ByGitHubID(0) = (ok=%v, err=%v); sentinel must never match", ok, err)
		}
	})

	t.Run("CreateTakesThePickedHandle", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		u, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 42, Login: "Octo-Cat"}, "octo", ""))
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if u.Handle != "octo" || u.GitHubLogin != "Octo-Cat" {
			t.Errorf("handle %q, login %q; want octo, Octo-Cat", u.Handle, u.GitHubLogin)
		}
		// A sign-in afterwards keeps the handle that was picked.
		again, err := s.RefreshGitHub(ctx, GitHubProfile{ID: 42, Login: "Octo-Cat"})
		if err != nil || again.Handle != "octo" || again.ULID != u.ULID {
			t.Fatalf("RefreshGitHub = %+v, %v; want the same user, handle octo", again, err)
		}
		// A picked handle someone holds is refused.
		if _, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 43, Login: "mona"}, "octo", "")); !errors.Is(err, ErrHandleTaken) {
			t.Errorf("taken picked handle: err = %v; want ErrHandleTaken", err)
		}
		if _, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 44, Login: "mona"}, "Not Valid", "")); err == nil {
			t.Error("invalid picked handle accepted")
		}
	})

	t.Run("RefreshGitHubRefreshesInPlace", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		uid, _ := ulid.New()
		_ = s.Add(ctx, User{
			ULID: uid, Handle: "alice", DisplayName: "Old",
			Email: "old@example.com", CreatedAt: "2026-05-29T00:00:00Z",
			GitHubID: 99, GitHubLogin: "alice",
			GitHubAvatarURL: "https://avatars.githubusercontent.com/u/99?v=old",
		})
		out, err := s.RefreshGitHub(ctx, GitHubProfile{
			ID: 99, Login: "alice", Email: "new@example.com", DisplayName: "New",
			AvatarURL: "https://avatars.githubusercontent.com/u/99?v=new",
		})
		if err != nil {
			t.Fatal(err)
		}
		if out.ULID != uid || out.Email != "new@example.com" || out.DisplayName != "New" ||
			out.GitHubAvatarURL != "https://avatars.githubusercontent.com/u/99?v=new" {
			t.Errorf("RefreshGitHub = %+v; want email, display name and avatar refreshed", out)
		}
		if got, _ := s.ByULID(ctx, uid); got.Email != "new@example.com" || got.GitHubAvatarURL != out.GitHubAvatarURL {
			t.Errorf("stored after refresh: %+v", got)
		}
		// The sign-in is recorded on its identity.
		if ids, _ := s.Identities(ctx, uid); len(ids) != 1 || ids[0].LastUsedAt == "" {
			t.Errorf("Identities after a sign-in = %+v; want a last_used_at", ids)
		}
		// An empty display name keeps the stored one.
		if out, err := s.RefreshGitHub(ctx, GitHubProfile{ID: 99, Login: "alice"}); err != nil || out.DisplayName != "New" {
			t.Errorf("RefreshGitHub with no display name = %+v, %v; want New kept", out, err)
		}
	})

	t.Run("RefreshGitHubNeedsTheSignIn", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		if _, err := s.RefreshGitHub(ctx, GitHubProfile{ID: 404, Login: "nobody"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("unknown account = %v; want ErrNotFound", err)
		}
		// A connected account whose sign-in was removed signs no one in.
		u, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 55, Login: "kit"}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddIdentity(ctx, Identity{UserULID: u.ULID, Method: MethodPasskey, Provider: "gitstack.example", Subject: "cred-k"}); err != nil {
			t.Fatal(err)
		}
		if err := s.RemoveIdentity(ctx, u.ULID, MethodGitHub, "", "55", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RefreshGitHub(ctx, GitHubProfile{ID: 55, Login: "kit"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("connected but not a sign-in = %v; want ErrNotFound", err)
		}
		for _, bad := range []GitHubProfile{{ID: 0, Login: "x"}, {ID: 9}} {
			if _, err := s.RefreshGitHub(ctx, bad); err == nil {
				t.Errorf("RefreshGitHub(%+v) accepted", bad)
			}
		}
	})

	t.Run("GitHubSignInStoresVerifiedEmails", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		out, err := s.Create(ctx, NewGitHubUser(GitHubProfile{
			ID: 7, Login: "joel", Email: "joel@personal.example",
			VerifiedEmails: []string{" Joel@Work.example ", "joel@personal.example", "", "JOEL@work.example"},
		}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		uid := out.ULID
		if got := emailAddrs(t, s, uid); !slices.Equal(got, []string{"joel@personal.example", "joel@work.example"}) {
			t.Fatalf("Emails after signup = %v; want both, lowercased, once each", got)
		}
		all, _ := s.Emails(ctx, uid)
		if all[0].Source != EmailSourceGitHub || all[0].VerifiedAt == "" {
			t.Errorf("Emails()[0] = %+v; want source github and a verified_at", all[0])
		}

		// A later sign-in replaces the list: an email GitHub no longer
		// reports as verified goes.
		if _, err := s.RefreshGitHub(ctx, GitHubProfile{ID: 7, Login: "joel", VerifiedEmails: []string{"joel@new.example"}}); err != nil {
			t.Fatal(err)
		}
		if got := emailAddrs(t, s, uid); !slices.Equal(got, []string{"joel@new.example"}) {
			t.Errorf("Emails after refresh = %v; want [joel@new.example]", got)
		}

		// nil means GitHub's list was not read: keep what is stored.
		if _, err := s.RefreshGitHub(ctx, GitHubProfile{ID: 7, Login: "joel"}); err != nil {
			t.Fatal(err)
		}
		if got := emailAddrs(t, s, uid); !slices.Equal(got, []string{"joel@new.example"}) {
			t.Errorf("Emails after a sign-in with no list = %v; want them kept", got)
		}

		// An empty list (none verified) drops them.
		if _, err := s.RefreshGitHub(ctx, GitHubProfile{ID: 7, Login: "joel", VerifiedEmails: []string{}}); err != nil {
			t.Fatal(err)
		}
		if got := emailAddrs(t, s, uid); len(got) != 0 {
			t.Errorf("Emails after an empty list = %v; want none", got)
		}
	})

	t.Run("EmailsMayBeHeldByTwoUsers", func(t *testing.T) {
		// GitHub can move a verified email to another account; the old
		// account keeps its row until it signs in again. Storing must not
		// fail either sign-in: matching decides what a shared email means.
		s := newStore(t)
		a, err := s.Create(context.Background(), NewGitHubUser(GitHubProfile{ID: 1, Login: "ann", VerifiedEmails: []string{"shared@example.com"}}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		b, err := s.Create(context.Background(), NewGitHubUser(GitHubProfile{ID: 2, Login: "bob", VerifiedEmails: []string{"Shared@example.com"}}, "", ""))
		if err != nil {
			t.Fatalf("second user's signup with the same email: %v", err)
		}
		for _, uid := range []string{a.ULID, b.ULID} {
			if got := emailAddrs(t, s, uid); !slices.Equal(got, []string{"shared@example.com"}) {
				t.Errorf("Emails(%s) = %v; want [shared@example.com]", uid, got)
			}
		}
	})

	t.Run("EmailHeldByOthers", func(t *testing.T) {
		s := newStore(t)
		a, err := s.Create(context.Background(), NewGitHubUser(GitHubProfile{ID: 1, Login: "ann", Email: "ann@home.example",
			VerifiedEmails: []string{"ann@home.example", "ann@work.example", "team@work.example"}}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		b, err := s.Create(context.Background(), NewGitHubUser(GitHubProfile{ID: 2, Login: "bob", Email: "Team@Work.example"}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			ulid, email string
			want        bool
		}{
			{a.ULID, "ann@work.example", false}, // only ann's
			{a.ULID, "ann@home.example", false}, // her account email and a verified one
			{a.ULID, "TEAM@work.example", true}, // bob's account email
			{b.ULID, "team@work.example", true}, // ann verified it
			{b.ULID, "ann@work.example", true},  // ann's, asked for bob
			{a.ULID, "nobody@example.com", false},
			{a.ULID, "", false},
		} {
			got, err := s.EmailHeldByOthers(context.Background(), tc.ulid, tc.email)
			if err != nil || got != tc.want {
				t.Errorf("EmailHeldByOthers(%s, %q) = %v, %v; want %v", tc.ulid, tc.email, got, err, tc.want)
			}
		}
	})

	t.Run("EmailsGoWithTheUser", func(t *testing.T) {
		s := newStore(t)
		out, err := s.Create(context.Background(), NewGitHubUser(GitHubProfile{ID: 3, Login: "cy", VerifiedEmails: []string{"cy@example.com"}}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(context.Background(), out.ULID); err != nil {
			t.Fatal(err)
		}
		if got := emailAddrs(t, s, out.ULID); len(got) != 0 {
			t.Errorf("Emails of a deleted user = %v; want none", got)
		}
	})

	t.Run("RefreshGitHubKeepsHandleWhenLoginChanges", func(t *testing.T) {
		s := newStore(t)
		uid, _ := ulid.New()
		_ = s.Add(context.Background(), User{
			ULID: uid, Handle: "alice", DisplayName: "Alice",
			CreatedAt: "2026-05-29T00:00:00Z", GitHubID: 99, GitHubLogin: "alice",
		})
		out, err := s.RefreshGitHub(context.Background(), GitHubProfile{
			ID: 99, Login: "alice-renamed", Email: "a@example.com", DisplayName: "Alice",
		})
		if err != nil {
			t.Fatal(err)
		}
		if out.Handle != "alice" || out.GitHubLogin != "alice-renamed" {
			t.Errorf("after GitHub rename: handle %q, login %q; want alice, alice-renamed", out.Handle, out.GitHubLogin)
		}
		if got, ok := s.ByHandle(context.Background(), "alice"); !ok || got.ULID != uid || got.GitHubLogin != "alice-renamed" {
			t.Errorf("ByHandle(alice) = (%+v, %v); want the same user with the new login", got, ok)
		}
	})

	t.Run("CreateRefusesTakenHandleOnGitHubSignup", func(t *testing.T) {
		s := newStore(t)
		uid, _ := ulid.New()
		// alice renamed on GitHub and kept her handle; someone else now
		// holds the GitHub login "alice".
		_ = s.Add(context.Background(), User{
			ULID: uid, Handle: "alice", CreatedAt: "t", GitHubID: 99, GitHubLogin: "alice-renamed",
		})
		_, err := s.Create(context.Background(), NewGitHubUser(GitHubProfile{ID: 100, Login: "Alice"}, "", ""))
		if !errors.Is(err, ErrHandleTaken) {
			t.Fatalf("signup onto a taken handle = %v; want ErrHandleTaken", err)
		}
	})

	runIdentityContract(t, newStore)
}

// emailAddrs is the addresses Emails returns for uid.
func emailAddrs(t *testing.T, s Store, uid string) []string {
	t.Helper()
	emails, err := s.Emails(context.Background(), uid)
	if err != nil {
		t.Fatalf("Emails(%s): %v", uid, err)
	}
	out := make([]string, len(emails))
	for i, e := range emails {
		out[i] = e.Address
	}
	return out
}
