package scopedtokens_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

var created = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// fixture is a store over a fresh database with one user and two repos.
type fixture struct {
	s            *scopedtokens.Store
	q            *db.Queries
	user, other  string
	repo, repo2  string
	expires      time.Time
	pushSyncSpec scopedtokens.Spec
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	f := fixture{s: scopedtokens.NewStore(sqlDB, sqlDB), q: db.New(sqlDB), expires: created.Add(scopedtokens.DefaultExpiry),
		pushSyncSpec: scopedtokens.Spec{Scopes: []string{"push"}, Branches: []string{"sync-upstream"}}}
	f.s.Now = func() time.Time { return created }
	for _, p := range []*string{&f.user, &f.other} {
		*p, _ = ulid.New()
		if err := us.Add(ctx, users.User{ULID: *p, Handle: "u" + strings.ToLower((*p)[20:]), CreatedAt: created.Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
	}
	for i, name := range []string{"dotfiles", "site"} {
		id := repotest.ID("alice", name)
		if err := f.q.InsertRepo(ctx, db.InsertRepoParams{ID: id, Namespace: "alice", Name: name, OwnerULID: f.user,
			CreatedAt: created.Format(time.RFC3339), Visibility: "private", DefaultBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			f.repo = id
		} else {
			f.repo2 = id
		}
	}
	return f
}

// The store's contract, modeled on the devices store's: what Create
// returns resolves by its plaintext and by id, lists by user and by repo,
// touches with a debounce, and deletes at once.
func TestStoreContract(t *testing.T) {
	ctx := context.Background()

	t.Run("CreateResolvesByPlaintextOnly", func(t *testing.T) {
		f := newFixture(t)
		plain, tok, err := f.s.Create(ctx, f.user, f.repo, " dotfiles-sync ", f.pushSyncSpec, f.expires)
		if err != nil {
			t.Fatal(err)
		}
		if !scopedtokens.IsToken(plain) || len(plain) < len(scopedtokens.Prefix)+40 {
			t.Fatalf("plaintext %q lacks the prefix or is short", plain)
		}
		if tok.Name != "dotfiles-sync" || tok.UserULID != f.user || tok.RepoID != f.repo ||
			strings.Join(tok.Scopes, ",") != "read,push" || strings.Join(tok.Branches, ",") != "sync-upstream" ||
			tok.ExpiresAt != f.expires.Format(time.RFC3339) || tok.CreatedAt != created.Format(time.RFC3339) {
			t.Fatalf("record %+v", tok)
		}
		got, ok, err := f.s.Resolve(ctx, plain)
		if err != nil || !ok || got.ID != tok.ID || !got.Has(scopedtokens.ScopePush) {
			t.Fatalf("Resolve = %+v, %v, %v", got, ok, err)
		}
		row, err := f.q.GetScopedToken(ctx, tok.ID)
		if err != nil || row.Hash != auth.HashToken(plain) || strings.Contains(row.Hash, plain) {
			t.Fatalf("stored hash %q (err %v); want only the hash of the plaintext", row.Hash, err)
		}
		for _, miss := range []string{"", "gst_not-a-token", strings.TrimPrefix(plain, scopedtokens.Prefix), "gsi_" + strings.TrimPrefix(plain, scopedtokens.Prefix)} {
			if _, ok, err := f.s.Resolve(ctx, miss); ok || err != nil {
				t.Errorf("Resolve(%q) = %v, %v; want a miss", miss, ok, err)
			}
		}
		if got, ok, err := f.s.Get(ctx, tok.ID); err != nil || !ok || got.Name != "dotfiles-sync" {
			t.Errorf("Get = %+v, %v, %v", got, ok, err)
		}
		if _, ok, err := f.s.Get(ctx, "01J000000000000000000000ZZ"); ok || err != nil {
			t.Errorf("Get(missing) = %v, %v", ok, err)
		}
	})

	t.Run("CreateRefusesBadInput", func(t *testing.T) {
		f := newFixture(t)
		for _, tc := range []struct {
			name, user, repo, tokName string
			spec                      scopedtokens.Spec
			expires                   time.Time
		}{
			{"no name", f.user, f.repo, " ", f.pushSyncSpec, f.expires},
			{"long name", f.user, f.repo, strings.Repeat("x", scopedtokens.MaxNameLen+1), f.pushSyncSpec, f.expires},
			{"name with a newline", f.user, f.repo, "ci\nbot", f.pushSyncSpec, f.expires},
			{"name with an escape", f.user, f.repo, "ci\x1b[31m", f.pushSyncSpec, f.expires},
			{"name not UTF-8", f.user, f.repo, "ci\xff", f.pushSyncSpec, f.expires},
			{"no expiry", f.user, f.repo, "n", f.pushSyncSpec, time.Time{}},
			{"no user", "", f.repo, "n", f.pushSyncSpec, f.expires},
			{"bad scope", f.user, f.repo, "n", scopedtokens.Spec{Scopes: []string{"land"}}, f.expires},
			{"push without branches", f.user, f.repo, "n", scopedtokens.Spec{Scopes: []string{"push"}}, f.expires},
			{"unknown repo", f.user, repotest.ID("alice", "nope"), "n", f.pushSyncSpec, f.expires},
		} {
			if _, _, err := f.s.Create(ctx, tc.user, tc.repo, tc.tokName, tc.spec, tc.expires); err == nil {
				t.Errorf("%s: Create succeeded", tc.name)
			}
		}
	})

	t.Run("ByUserAndByRepo", func(t *testing.T) {
		f := newFixture(t)
		_, a, _ := f.s.Create(ctx, f.user, f.repo, "a", scopedtokens.Spec{}, f.expires)
		f.s.Now = func() time.Time { return created.Add(time.Second) }
		_, b, _ := f.s.Create(ctx, f.user, f.repo2, "b", scopedtokens.Spec{}, f.expires)
		_, c, _ := f.s.Create(ctx, f.other, f.repo, "c", scopedtokens.Spec{}, f.expires)
		mine, err := f.s.ByUser(ctx, f.user)
		if err != nil || len(mine) != 2 || mine[0].ID != a.ID || mine[1].ID != b.ID {
			t.Errorf("ByUser = %+v, %v; want a then b", mine, err)
		}
		onRepo, err := f.s.ByRepo(ctx, f.repo)
		if err != nil || len(onRepo) != 2 || onRepo[0].ID != a.ID || onRepo[1].ID != c.ID {
			t.Errorf("ByRepo = %+v, %v; want a then c", onRepo, err)
		}
		if none, err := f.s.ByUser(ctx, "01J000000000000000000000ZZ"); err != nil || len(none) != 0 {
			t.Errorf("ByUser(nobody) = %+v, %v", none, err)
		}
	})

	t.Run("TouchDebounces", func(t *testing.T) {
		f := newFixture(t)
		_, tok, _ := f.s.Create(ctx, f.user, f.repo, "n", scopedtokens.Spec{}, f.expires)
		first := created.Add(time.Minute)
		if err := f.s.Touch(ctx, tok.ID, first, "203.0.113.1"); err != nil {
			t.Fatal(err)
		}
		if err := f.s.Touch(ctx, tok.ID, first.Add(30*time.Second), "203.0.113.2"); err != nil {
			t.Fatal(err)
		}
		got, _, _ := f.s.Get(ctx, tok.ID)
		if got.LastUsedAt != first.Format(time.RFC3339) || got.LastUsedIP != "203.0.113.1" {
			t.Errorf("within the window: %s %s; want the first use", got.LastUsedAt, got.LastUsedIP)
		}
		later := first.Add(2 * time.Minute)
		if err := f.s.Touch(ctx, tok.ID, later, "203.0.113.3"); err != nil {
			t.Fatal(err)
		}
		got, _, _ = f.s.Get(ctx, tok.ID)
		if got.LastUsedAt != later.Format(time.RFC3339) || got.LastUsedIP != "203.0.113.3" {
			t.Errorf("past the window: %s %s; want the later use", got.LastUsedAt, got.LastUsedIP)
		}
		if err := f.s.Touch(ctx, "01J000000000000000000000ZZ", later, "x"); !errors.Is(err, scopedtokens.ErrNotFound) {
			t.Errorf("Touch(missing) = %v, want ErrNotFound", err)
		}
	})

	t.Run("DeleteRevokesAtOnce", func(t *testing.T) {
		f := newFixture(t)
		plain, tok, _ := f.s.Create(ctx, f.user, f.repo, "n", scopedtokens.Spec{}, f.expires)
		if err := f.s.Delete(ctx, tok.ID); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := f.s.Resolve(ctx, plain); ok {
			t.Error("a deleted token still resolves")
		}
		if err := f.s.Delete(ctx, tok.ID); !errors.Is(err, scopedtokens.ErrNotFound) {
			t.Errorf("second Delete = %v, want ErrNotFound", err)
		}
	})

	t.Run("DeleteByUserTakesOnlyTheirs", func(t *testing.T) {
		f := newFixture(t)
		a, _, _ := f.s.Create(ctx, f.user, f.repo, "a", scopedtokens.Spec{}, f.expires)
		b, _, _ := f.s.Create(ctx, f.user, f.repo2, "b", scopedtokens.Spec{}, f.expires)
		c, _, _ := f.s.Create(ctx, f.other, f.repo, "c", scopedtokens.Spec{}, f.expires)
		if n, err := f.s.DeleteByUser(ctx, f.user); err != nil || n != 2 {
			t.Fatalf("DeleteByUser = %d, %v; want 2", n, err)
		}
		for _, plain := range []string{a, b} {
			if _, ok, _ := f.s.Resolve(ctx, plain); ok {
				t.Error("a token of a signed-out user still resolves")
			}
		}
		if _, ok, _ := f.s.Resolve(ctx, c); !ok {
			t.Error("another user's token went with them")
		}
	})

	t.Run("RepoDeleteTakesItsTokens", func(t *testing.T) {
		f := newFixture(t)
		plain, _, _ := f.s.Create(ctx, f.user, f.repo, "n", scopedtokens.Spec{}, f.expires)
		if _, err := f.q.DeleteRepo(ctx, db.DeleteRepoParams{Namespace: "alice", Name: "dotfiles"}); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := f.s.Resolve(ctx, plain); ok {
			t.Error("a token of a deleted repo still resolves")
		}
	})
}

func TestSpecNormalize(t *testing.T) {
	for _, tc := range []struct {
		name             string
		in               scopedtokens.Spec
		scopes, branches string
		wantErr          bool
	}{
		{"read is always in", scopedtokens.Spec{}, "read", "", false},
		{"push in display order", scopedtokens.Spec{Scopes: []string{"push", "read"}, Branches: []string{" sync-* ", "docs", "docs"}}, "read,push", "sync-*,docs", false},
		{"unknown scope", scopedtokens.Spec{Scopes: []string{"admin"}}, "", "", true},
		{"push needs a branch", scopedtokens.Spec{Scopes: []string{"push"}}, "", "", true},
		{"branches need push", scopedtokens.Spec{Branches: []string{"x"}}, "", "", true},
		{"bad glob", scopedtokens.Spec{Scopes: []string{"push"}, Branches: []string{"["}}, "", "", true},
		{"comma", scopedtokens.Spec{Scopes: []string{"push"}, Branches: []string{"a,b"}}, "", "", true},
		{"lane key", scopedtokens.Spec{Scopes: []string{"push"}, Branches: []string{"@*"}}, "", "", true},
	} {
		got, err := tc.in.Normalize()
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, want error %v", tc.name, err, tc.wantErr)
			continue
		}
		if err == nil && (strings.Join(got.Scopes, ",") != tc.scopes || strings.Join(got.Branches, ",") != tc.branches) {
			t.Errorf("%s: %+v, want scopes %s branches %s", tc.name, got, tc.scopes, tc.branches)
		}
	}
}

// Branch patterns are path.Match globs: * never crosses a /, and a lane
// key never matches.
func TestMatchesBranch(t *testing.T) {
	tok := scopedtokens.Token{Scopes: []string{"read", "push"}, Branches: []string{"sync-upstream", "bot/*"}}
	for branch, want := range map[string]bool{
		"sync-upstream":   true,
		"sync-upstream/x": false,
		"bot/a":           true,
		"bot/a/b":         false,
		"main":            false,
		"":                false,
		"@01ABC/bot/a":    false,
	} {
		if got := tok.MatchesBranch(branch); got != want {
			t.Errorf("MatchesBranch(%q) = %v, want %v", branch, got, want)
		}
	}
	readOnly := scopedtokens.Token{Scopes: []string{"read"}, Branches: []string{"*"}}
	if readOnly.MatchesBranch("x") {
		t.Error("a token without push matches a branch")
	}
}

func TestExpired(t *testing.T) {
	at := created.Add(time.Hour)
	tok := scopedtokens.Token{ExpiresAt: at.Format(time.RFC3339)}
	if tok.Expired(at.Add(-time.Second)) || !tok.Expired(at) || !tok.Expired(at.Add(time.Second)) {
		t.Error("expiry is not the instant ExpiresAt names")
	}
	if !(scopedtokens.Token{ExpiresAt: "garbage"}).Expired(created) {
		t.Error("an unreadable expiry does not read as expired")
	}
}
