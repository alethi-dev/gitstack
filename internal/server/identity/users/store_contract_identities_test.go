package users

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// runIdentityContract is the identities half of runStoreContract: signups
// through Create, and linking, unlinking and using sign-in identities.
func runIdentityContract(t *testing.T, newStore func(t *testing.T) Store) {
	t.Helper()
	ctx := context.Background()
	passkey := func(uid, subject string) Identity {
		return Identity{UserULID: uid, Method: MethodPasskey, Provider: "gitstack.example", Subject: subject,
			Name: "laptop", Credential: `{"id":"` + subject + `"}`}
	}

	t.Run("CreateGitHubSignup", func(t *testing.T) {
		s := newStore(t)
		inviter, _ := ulid.New()
		gh := GitHubProfile{ID: 42, Login: "Octo-Cat", Email: "octo@example.com", DisplayName: "Octo",
			AvatarURL: "https://a/42", VerifiedEmails: []string{"Octo@Example.com", "octo@work.example"}}
		u, err := s.Create(ctx, NewGitHubUser(gh, "octo", inviter))
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if u.Handle != "octo" || u.DisplayName != "Octo" || u.Email != "octo@example.com" || u.InvitedBy != inviter ||
			u.GitHubID != 42 || u.GitHubLogin != "Octo-Cat" || u.GitHubAvatarURL != "https://a/42" || u.CreatedAt == "" {
			t.Errorf("Create = %+v", u)
		}
		got, ok, err := s.ByIdentity(ctx, MethodGitHub, "", "42")
		if err != nil || !ok || got.ULID != u.ULID || got.InvitedBy != inviter {
			t.Fatalf("ByIdentity(github 42) = (%+v, %v, %v); want the new user", got, ok, err)
		}
		if got, ok := s.ByHandle(ctx, "octo"); !ok || got.ULID != u.ULID {
			t.Errorf("ByHandle(octo) = (%+v, %v)", got, ok)
		}
		if got, ok, err := s.ByGitHubID(ctx, 42); err != nil || !ok || got.ULID != u.ULID {
			t.Errorf("ByGitHubID(42) = (%+v, %v, %v)", got, ok, err)
		}
		ids, err := s.Identities(ctx, u.ULID)
		want := Identity{UserULID: u.ULID, Method: MethodGitHub, Subject: "42", Name: "Octo-Cat", CreatedAt: u.CreatedAt}
		if err != nil || len(ids) != 1 || ids[0] != want {
			t.Errorf("Identities = %+v, %v; want [%+v]", ids, err, want)
		}
		if got := emailAddrs(t, s, u.ULID); !slices.Equal(got, []string{"octo@example.com", "octo@work.example"}) {
			t.Errorf("Emails = %v", got)
		}
	})

	t.Run("CreatePasskeySignup", func(t *testing.T) {
		s := newStore(t)
		id := passkey("", "cred-1")
		u, err := s.Create(ctx, NewUser{Handle: "pat", DisplayName: "Pat", Identity: id})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if u.GitHubID != 0 || u.GitHubLogin != "" {
			t.Errorf("a passkey signup has GitHub account (%d, %q)", u.GitHubID, u.GitHubLogin)
		}
		ids, err := s.Identities(ctx, u.ULID)
		id.UserULID, id.CreatedAt = u.ULID, u.CreatedAt
		if err != nil || len(ids) != 1 || ids[0] != id {
			t.Errorf("Identities = %+v, %v; want [%+v]", ids, err, id)
		}
		if got, ok, err := s.ByIdentity(ctx, MethodPasskey, "gitstack.example", "cred-1"); err != nil || !ok || got.ULID != u.ULID {
			t.Errorf("ByIdentity = (%+v, %v, %v)", got, ok, err)
		}
		// The provider is part of the key: the same subject at another
		// RP ID is someone else's, or nobody's.
		if _, ok, err := s.ByIdentity(ctx, MethodPasskey, "other.example", "cred-1"); ok || err != nil {
			t.Errorf("ByIdentity at another provider = (%v, %v); want a miss", ok, err)
		}
	})

	t.Run("CreateRefusals", func(t *testing.T) {
		s := newStore(t)
		first, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 7, Login: "ann"}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		if first.Handle != "ann" {
			t.Errorf("handle %q; want the lowercased login", first.Handle)
		}
		// The identity signs ann in already, whatever the handle.
		if _, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 7, Login: "ann"}, "ann2", "")); !errors.Is(err, ErrIdentityTaken) {
			t.Errorf("same GitHub account again = %v; want ErrIdentityTaken", err)
		}
		// A taken handle writes nothing: the identity stays free.
		if _, err := s.Create(ctx, NewUser{Handle: "ann", Identity: passkey("", "cred-ann")}); !errors.Is(err, ErrHandleTaken) {
			t.Errorf("taken handle = %v; want ErrHandleTaken", err)
		}
		if _, ok, err := s.ByIdentity(ctx, MethodPasskey, "gitstack.example", "cred-ann"); ok || err != nil {
			t.Errorf("a refused signup left its identity: (%v, %v)", ok, err)
		}

		// A GitHub account that is someone's connected account but not
		// their sign-in is still theirs.
		if err := s.AddIdentity(ctx, passkey(first.ULID, "cred-first")); err != nil {
			t.Fatal(err)
		}
		if err := s.RemoveIdentity(ctx, first.ULID, MethodGitHub, "", "7", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 7, Login: "ann"}, "ann3", "")); !errors.Is(err, ErrGitHubAccountTaken) {
			t.Errorf("signup with a connected account = %v; want ErrGitHubAccountTaken", err)
		}

		for name, nu := range map[string]NewUser{
			"bad handle":             {Handle: "Not Valid", Identity: passkey("", "c1")},
			"unknown method":         {Handle: "x1", Identity: Identity{Method: "password", Subject: "x"}},
			"empty subject":          {Handle: "x2", Identity: Identity{Method: MethodOIDC, Provider: "https://idp.example"}},
			"github with no profile": {Handle: "x3", Identity: GitHubIdentity(9, "x")},
			"profile of another id":  {Handle: "x4", Identity: GitHubIdentity(9, "x"), GitHub: &GitHubProfile{ID: 10, Login: "x"}},
			"github with provider":   {Handle: "x5", Identity: Identity{Method: MethodGitHub, Provider: "p", Subject: "9"}, GitHub: &GitHubProfile{ID: 9, Login: "x"}},
			"github subject not id":  {Handle: "x6", Identity: Identity{Method: MethodGitHub, Subject: "09"}, GitHub: &GitHubProfile{ID: 9, Login: "x"}},
			"passkey with profile":   {Handle: "x7", Identity: passkey("", "c2"), GitHub: &GitHubProfile{ID: 9, Login: "x"}},
		} {
			if _, err := s.Create(ctx, nu); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
	})

	t.Run("ByIdentity", func(t *testing.T) {
		s := newStore(t)
		if u, ok, err := s.ByIdentity(ctx, MethodGitHub, "", "404"); u != nil || ok || err != nil {
			t.Errorf("miss = (%v, %v, %v); want (nil, false, nil)", u, ok, err)
		}
		if _, _, err := s.ByIdentity(ctx, "password", "", "x"); err == nil {
			t.Error("unknown method: no error")
		}
	})

	t.Run("AddIdentity", func(t *testing.T) {
		s := newStore(t)
		ana, err := s.Create(ctx, NewUser{Handle: "ana", Identity: passkey("", "cred-a")})
		if err != nil {
			t.Fatal(err)
		}
		bo, err := s.Create(ctx, NewUser{Handle: "bo", Identity: passkey("", "cred-b")})
		if err != nil {
			t.Fatal(err)
		}
		oidc := Identity{UserULID: ana.ULID, Method: MethodOIDC, Provider: "https://idp.example", Subject: "sub-1", Name: "Ana"}
		if err := s.AddIdentity(ctx, oidc); err != nil {
			t.Fatalf("AddIdentity: %v", err)
		}
		ids, err := s.Identities(ctx, ana.ULID)
		i := slices.IndexFunc(ids, func(id Identity) bool { return id.Method == MethodOIDC })
		if err != nil || len(ids) != 2 || i < 0 || ids[i].CreatedAt == "" || ids[i].Name != "Ana" {
			t.Errorf("Identities = %+v, %v; want the passkey and the oidc, with a created_at", ids, err)
		}
		oidc.UserULID = bo.ULID
		if err := s.AddIdentity(ctx, oidc); !errors.Is(err, ErrIdentityTaken) {
			t.Errorf("another user's identity = %v; want ErrIdentityTaken", err)
		}
		oidc.UserULID = ana.ULID
		if err := s.AddIdentity(ctx, oidc); !errors.Is(err, ErrIdentityTaken) {
			t.Errorf("the user's own identity again = %v; want ErrIdentityTaken", err)
		}
		missing, _ := ulid.New()
		if err := s.AddIdentity(ctx, passkey(missing, "cred-m")); !errors.Is(err, ErrNotFound) {
			t.Errorf("missing user = %v; want ErrNotFound", err)
		}
		// A github identity is the user's connected account or nothing.
		if err := s.AddIdentity(ctx, Identity{UserULID: ana.ULID, Method: MethodGitHub, Subject: "5"}); !errors.Is(err, ErrGitHubAccountMismatch) {
			t.Errorf("github identity with no connected account = %v; want ErrGitHubAccountMismatch", err)
		}
		if err := s.AddIdentity(ctx, Identity{UserULID: ana.ULID, Method: "password", Subject: "x"}); err == nil {
			t.Error("unknown method accepted")
		}
	})

	t.Run("RemoveIdentity", func(t *testing.T) {
		s := newStore(t)
		u, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 11, Login: "cy", AvatarURL: "https://a/11"}, "cy", ""))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RemoveIdentity(ctx, u.ULID, MethodGitHub, "", "11", nil); !errors.Is(err, ErrLastSignInMethod) {
			t.Fatalf("removing the only method = %v; want ErrLastSignInMethod", err)
		}
		other, err := s.Create(ctx, NewUser{Handle: "dee", Identity: passkey("", "cred-d")})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RemoveIdentity(ctx, u.ULID, MethodPasskey, "gitstack.example", "cred-d", nil); !errors.Is(err, ErrNotFound) {
			t.Errorf("removing another user's identity = %v; want ErrNotFound", err)
		}
		if ids, _ := s.Identities(ctx, other.ULID); len(ids) != 1 {
			t.Errorf("dee's identities = %+v; want hers kept", ids)
		}
		if err := s.AddIdentity(ctx, passkey(u.ULID, "cred-c")); err != nil {
			t.Fatal(err)
		}
		if err := s.RemoveIdentity(ctx, u.ULID, MethodGitHub, "", "11", nil); err != nil {
			t.Fatalf("RemoveIdentity: %v", err)
		}
		if _, ok, err := s.ByIdentity(ctx, MethodGitHub, "", "11"); ok || err != nil {
			t.Errorf("github sign-in after removal = (%v, %v); want a miss", ok, err)
		}
		// The connected account stays.
		if got, _ := s.ByULID(ctx, u.ULID); got.GitHubID != 11 || got.GitHubLogin != "cy" {
			t.Errorf("GitHub account after unlinking sign-in = (%d, %q); want (11, cy)", got.GitHubID, got.GitHubLogin)
		}
		// Refreshing the connected account does not make it a sign-in again.
		if added, err := s.SetGitHubAccount(ctx, u.ULID, GitHubAccount{ID: 11, Login: "cy-renamed"}); err != nil || added {
			t.Fatalf("SetGitHubAccount refresh = (%v, %v); want nothing added", added, err)
		}
		if _, ok, _ := s.ByIdentity(ctx, MethodGitHub, "", "11"); ok {
			t.Error("a refresh of the connected account linked its sign-in again")
		}
	})

	// The guard counts only the identities that work on this server: a
	// passkey the server cannot use does not keep GitHub removable, and
	// is itself removable while GitHub works.
	t.Run("RemoveIdentityCountsWorkingMethods", func(t *testing.T) {
		s := newStore(t)
		u, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 12, Login: "flo"}, "flo", ""))
		if err != nil {
			t.Fatal(err)
		}
		for _, cred := range []string{"cred-f1", "cred-f2"} {
			if err := s.AddIdentity(ctx, passkey(u.ULID, cred)); err != nil {
				t.Fatal(err)
			}
		}
		githubOnly := func(id Identity) bool { return id.Method == MethodGitHub }
		if err := s.RemoveIdentity(ctx, u.ULID, MethodGitHub, "", "12", githubOnly); !errors.Is(err, ErrLastSignInMethod) {
			t.Fatalf("removing the only working method = %v; want ErrLastSignInMethod", err)
		}
		if err := s.RemoveIdentity(ctx, u.ULID, MethodPasskey, "gitstack.example", "cred-f1", githubOnly); err != nil {
			t.Fatalf("removing a method that does not work: %v", err)
		}
		nothing := func(Identity) bool { return false }
		if err := s.RemoveIdentity(ctx, u.ULID, MethodPasskey, "gitstack.example", "cred-f2", nothing); !errors.Is(err, ErrLastSignInMethod) {
			t.Fatalf("removing with nothing working = %v; want ErrLastSignInMethod", err)
		}
		if ids, _ := s.Identities(ctx, u.ULID); len(ids) != 2 {
			t.Errorf("identities = %+v; want github and cred-f2", ids)
		}
	})

	// Linking GitHub sign-in brings back an unlinked sign-in of the
	// connected account, and connects one for a user who had none; another
	// account than the connected one, or another user's, is refused.
	t.Run("LinkGitHub", func(t *testing.T) {
		s := newStore(t)
		u, err := s.Create(ctx, NewUser{Handle: "gil", Identity: passkey("", "cred-g")})
		if err != nil {
			t.Fatal(err)
		}
		if added, err := s.LinkGitHub(ctx, u.ULID, GitHubAccount{ID: 20, Login: "gil-gh", AvatarURL: "https://a/20"}); err != nil || !added {
			t.Fatalf("first link: added %v, %v; want added", added, err)
		}
		if got, ok, _ := s.ByIdentity(ctx, MethodGitHub, "", "20"); !ok || got.ULID != u.ULID || got.GitHubLogin != "gil-gh" {
			t.Fatalf("after the first link: %+v, %v; want gil connected and signing in with 20", got, ok)
		}
		if err := s.RemoveIdentity(ctx, u.ULID, MethodGitHub, "", "20", nil); err != nil {
			t.Fatal(err)
		}
		if added, err := s.LinkGitHub(ctx, u.ULID, GitHubAccount{ID: 20, Login: "gil-renamed"}); err != nil || !added {
			t.Fatalf("relink: added %v, %v; want added", added, err)
		}
		if got, ok, _ := s.ByIdentity(ctx, MethodGitHub, "", "20"); !ok || got.GitHubLogin != "gil-renamed" {
			t.Errorf("after the relink: %+v, %v; want the sign-in back and the login refreshed", got, ok)
		}
		if added, err := s.LinkGitHub(ctx, u.ULID, GitHubAccount{ID: 20, Login: "gil-renamed"}); err != nil || added {
			t.Errorf("linking the sign-in gil has: added %v, %v; want a no-op", added, err)
		}
		if _, err := s.LinkGitHub(ctx, u.ULID, GitHubAccount{ID: 21, Login: "other"}); !errors.Is(err, ErrGitHubAccountMismatch) {
			t.Errorf("another account than the connected one = %v; want ErrGitHubAccountMismatch", err)
		}
		holder, err := s.Create(ctx, NewUser{Handle: "hal", Identity: passkey("", "cred-h")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetGitHubAccount(ctx, holder.ULID, GitHubAccount{ID: 22, Login: "hal-gh"}); err != nil {
			t.Fatal(err)
		}
		if err := s.RemoveIdentity(ctx, holder.ULID, MethodGitHub, "", "22", nil); err != nil {
			t.Fatal(err)
		}
		ivy, err := s.Create(ctx, NewUser{Handle: "ivy", Identity: passkey("", "cred-i")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.LinkGitHub(ctx, ivy.ULID, GitHubAccount{ID: 22, Login: "hal-gh"}); !errors.Is(err, ErrGitHubAccountTaken) {
			t.Errorf("another user's connected account = %v; want ErrGitHubAccountTaken", err)
		}
		if _, err := s.LinkGitHub(ctx, ivy.ULID, GitHubAccount{ID: 20, Login: "gil-renamed"}); !errors.Is(err, ErrGitHubAccountTaken) {
			t.Errorf("another user's sign-in = %v; want ErrGitHubAccountTaken", err)
		}
		if ids, _ := s.Identities(ctx, ivy.ULID); len(ids) != 1 {
			t.Errorf("ivy's identities = %+v; want her passkey alone", ids)
		}
	})

	t.Run("TouchIdentity", func(t *testing.T) {
		s := newStore(t)
		u, err := s.Create(ctx, NewUser{Handle: "eve", Identity: passkey("", "cred-e")})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.TouchIdentity(ctx, MethodPasskey, "gitstack.example", "cred-e"); err != nil {
			t.Fatalf("TouchIdentity: %v", err)
		}
		if ids, _ := s.Identities(ctx, u.ULID); len(ids) != 1 || ids[0].LastUsedAt == "" {
			t.Errorf("Identities after a touch = %+v; want a last_used_at", ids)
		}
		if err := s.TouchIdentity(ctx, MethodPasskey, "gitstack.example", "nobody"); !errors.Is(err, ErrNotFound) {
			t.Errorf("touching no one's identity = %v; want ErrNotFound", err)
		}
	})

	t.Run("SetIdentityCredential", func(t *testing.T) {
		s := newStore(t)
		u, err := s.Create(ctx, NewUser{Handle: "gus", Identity: passkey("", "cred-g")})
		if err != nil {
			t.Fatal(err)
		}
		other, err := s.Create(ctx, NewUser{Handle: "hal", Identity: passkey("", "cred-h")})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetIdentityCredential(ctx, u.ULID, MethodPasskey, "gitstack.example", "cred-g", `{"v":2}`); err != nil {
			t.Fatalf("SetIdentityCredential: %v", err)
		}
		if ids, _ := s.Identities(ctx, u.ULID); len(ids) != 1 || ids[0].Credential != `{"v":2}` {
			t.Errorf("Identities after the write = %+v; want the new credential", ids)
		}
		if err := s.SetIdentityCredential(ctx, other.ULID, MethodPasskey, "gitstack.example", "cred-g", "{}"); !errors.Is(err, ErrNotFound) {
			t.Errorf("writing another user's credential = %v; want ErrNotFound", err)
		}
	})

	t.Run("RenameIdentity", func(t *testing.T) {
		s := newStore(t)
		u, err := s.Create(ctx, NewUser{Handle: "ida", Identity: passkey("", "cred-i")})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RenameIdentity(ctx, u.ULID, MethodPasskey, "gitstack.example", "cred-i", "  Work   laptop "); err != nil {
			t.Fatalf("RenameIdentity: %v", err)
		}
		if ids, _ := s.Identities(ctx, u.ULID); len(ids) != 1 || ids[0].Name != "Work laptop" {
			t.Errorf("Identities after a rename = %+v; want the cleaned name", ids)
		}
		if err := s.RenameIdentity(ctx, u.ULID, MethodPasskey, "gitstack.example", "cred-i", strings.Repeat("x", MaxIdentityName+1)); !errors.Is(err, ErrIdentityName) {
			t.Errorf("a long name = %v; want ErrIdentityName", err)
		}
		if err := s.RenameIdentity(ctx, "01HZ"+strings.Repeat("Z", 22), MethodPasskey, "gitstack.example", "cred-i", "x"); !errors.Is(err, ErrNotFound) {
			t.Errorf("renaming another user's identity = %v; want ErrNotFound", err)
		}
	})

	t.Run("CreateWithChosenULID", func(t *testing.T) {
		s := newStore(t)
		want := "01JBX7T2N9Q4S8V6W3Y5Z0A1B9"
		u, err := s.Create(ctx, NewUser{ULID: want, Handle: "jo", Identity: passkey("", "cred-j")})
		if err != nil {
			t.Fatal(err)
		}
		if u.ULID != want {
			t.Errorf("created ULID = %s; want %s", u.ULID, want)
		}
		if _, err := s.Create(ctx, NewUser{ULID: "not-a-ulid", Handle: "jp", Identity: passkey("", "cred-k")}); err == nil {
			t.Error("Create with an invalid ULID succeeded")
		}
	})

	// A link's emails: the GitHub emails, and the account email only when
	// the user has none, for the user's own connected account only; a nil
	// list keeps the stored one and an empty email keeps the account email.
	t.Run("SetGitHubEmails", func(t *testing.T) {
		s := newStore(t)
		u, err := s.Create(ctx, NewUser{Handle: "ivy", Identity: passkey("", "cred-ivy")})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetGitHubEmails(ctx, u.ULID, 31, "ivy@example.com", []string{"ivy@example.com"}); !errors.Is(err, ErrGitHubAccountMismatch) {
			t.Fatalf("SetGitHubEmails with no GitHub account = %v; want ErrGitHubAccountMismatch", err)
		}
		if _, err := s.LinkGitHub(ctx, u.ULID, GitHubAccount{ID: 31, Login: "ivy-gh"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetGitHubEmails(ctx, u.ULID, 32, "x@example.com", nil); !errors.Is(err, ErrGitHubAccountMismatch) {
			t.Fatalf("SetGitHubEmails for another account = %v; want ErrGitHubAccountMismatch", err)
		}
		if err := s.SetGitHubEmails(ctx, u.ULID, 31, "Ivy@Example.com", []string{"Ivy@Example.com", "ivy@work.example"}); err != nil {
			t.Fatalf("SetGitHubEmails: %v", err)
		}
		got, _ := s.ByULID(ctx, u.ULID)
		if got.Email != "Ivy@Example.com" {
			t.Errorf("account email = %q; want GitHub's", got.Email)
		}
		emails, err := s.Emails(ctx, u.ULID)
		if err != nil || len(emails) != 2 || emails[0].Address != "ivy@example.com" || emails[1].Address != "ivy@work.example" || emails[0].Source != EmailSourceGitHub {
			t.Fatalf("emails = %+v (%v); want both, from GitHub", emails, err)
		}
		// GitHub's list could not be read, and no public email: both kept.
		if err := s.SetGitHubEmails(ctx, u.ULID, 31, "", nil); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.ByULID(ctx, u.ULID); got.Email != "Ivy@Example.com" {
			t.Errorf("account email after an empty read = %q; want it kept", got.Email)
		}
		if emails, _ := s.Emails(ctx, u.ULID); len(emails) != 2 {
			t.Errorf("emails after a nil list = %+v; want them kept", emails)
		}
		// An account email the user has is never replaced; the list is.
		if err := s.SetGitHubEmails(ctx, u.ULID, 31, "new@example.com", []string{"new@example.com"}); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.ByULID(ctx, u.ULID); got.Email != "Ivy@Example.com" {
			t.Errorf("account email = %q; want the one ivy had kept", got.Email)
		}
		if emails, _ := s.Emails(ctx, u.ULID); len(emails) != 1 || emails[0].Address != "new@example.com" {
			t.Errorf("emails = %+v; want GitHub's new list", emails)
		}
		if err := s.SetGitHubEmails(ctx, "01NOSUCHUSER0000000000000", 31, "", nil); !errors.Is(err, ErrNotFound) {
			t.Errorf("SetGitHubEmails for a missing user = %v; want ErrNotFound", err)
		}
	})

	// A user's github identity always has users.github_id as its subject:
	// connecting GitHub, and adding a user with a GitHub account, write
	// both.
	t.Run("GitHubAccountIsTheGitHubIdentity", func(t *testing.T) {
		s := newStore(t)
		u, err := s.Create(ctx, NewUser{Handle: "fay", Identity: passkey("", "cred-f")})
		if err != nil {
			t.Fatal(err)
		}
		if added, err := s.SetGitHubAccount(ctx, u.ULID, GitHubAccount{ID: 21, Login: "fay-gh"}); err != nil || !added {
			t.Fatalf("SetGitHubAccount = (%v, %v); want the sign-in added", added, err)
		}
		got, ok, err := s.ByIdentity(ctx, MethodGitHub, "", "21")
		if err != nil || !ok || got.ULID != u.ULID || got.GitHubID != 21 {
			t.Errorf("ByIdentity(github 21) after connecting = (%+v, %v, %v)", got, ok, err)
		}

		added, _ := ulid.New()
		if err := s.Add(ctx, User{ULID: added, Handle: "gus", CreatedAt: "2026-05-29T00:00:00Z", GitHubID: 22, GitHubLogin: "gus"}); err != nil {
			t.Fatal(err)
		}
		ids, err := s.Identities(ctx, added)
		want := Identity{UserULID: added, Method: MethodGitHub, Subject: "22", Name: "gus", CreatedAt: "2026-05-29T00:00:00Z"}
		if err != nil || len(ids) != 1 || ids[0] != want {
			t.Errorf("Identities after Add = %+v, %v; want [%+v]", ids, err, want)
		}
		plain, _ := ulid.New()
		if err := s.Add(ctx, User{ULID: plain, Handle: "hal", CreatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
		if ids, err := s.Identities(ctx, plain); err != nil || len(ids) != 0 {
			t.Errorf("Identities of a user with no GitHub account = %+v, %v; want none", ids, err)
		}
	})

	t.Run("IdentitiesGoWithTheUser", func(t *testing.T) {
		s := newStore(t)
		u, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 31, Login: "ivy"}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, u.ULID); err != nil {
			t.Fatal(err)
		}
		if ids, err := s.Identities(ctx, u.ULID); err != nil || len(ids) != 0 {
			t.Errorf("Identities of a deleted user = %+v, %v", ids, err)
		}
		// The identity is free for a new signup.
		if _, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 31, Login: "ivy"}, "", "")); err != nil {
			t.Errorf("signup with a deleted user's identity: %v", err)
		}
	})
}
