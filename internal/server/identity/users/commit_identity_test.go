package users

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// A commit the server writes for a user is authored by them: their
// display name (else handle) at their GitHub noreply address when GitHub
// is connected, else GitStack's noreply address on the server's host,
// unless they chose a name or an email that is still theirs.
func TestCommitIdentity(t *testing.T) {
	gh := func(u User) *User { u.GitHubID, u.GitHubLogin = 4242, "grindlemire"; return &u }
	for _, tc := range []struct {
		name        string
		u           *User
		verified    []string
		wName, mail string
	}{
		{"github connected", gh(User{Handle: "joel", DisplayName: "Joel Holsteen"}), nil, "Joel Holsteen", "4242+grindlemire@users.noreply.github.com"},
		{"no display name", &User{Handle: "octo", GitHubID: 7, GitHubLogin: "octo-gh"}, nil, "octo", "7+octo-gh@users.noreply.github.com"},
		{"no github", &User{Handle: "dev", DisplayName: "Dev One", Email: "private@example.com"}, nil, "Dev One", "dev@users.noreply.gitstack.sh"},
		{"a github id without a login is not connected", &User{Handle: "dev", GitHubID: 9}, nil, "dev", "dev@users.noreply.gitstack.sh"},
		{"nil", nil, nil, "", ""},

		{"a chosen name", &User{Handle: "dev", DisplayName: "Dev One", CommitName: "D. One"}, nil, "D. One", "dev@users.noreply.gitstack.sh"},
		{"a chosen verified email", gh(User{Handle: "joel", CommitEmail: "joel@work.example"}), []string{"joel@work.example"}, "joel", "joel@work.example"},
		{"a chosen email compares without case", gh(User{Handle: "joel", CommitEmail: "Joel@Work.example"}), []string{"joel@work.example"}, "joel", "joel@work.example"},
		{"a chosen email no longer verified falls back", gh(User{Handle: "joel", CommitEmail: "joel@old.example"}), []string{"joel@work.example"}, "joel", "4242+grindlemire@users.noreply.github.com"},
		{"the GitStack noreply over GitHub's", gh(User{Handle: "joel", CommitEmail: "joel@users.noreply.gitstack.sh"}), nil, "joel", "joel@users.noreply.gitstack.sh"},
		{"a chosen GitStack noreply follows the host", &User{Handle: "dev", CommitEmail: "dev@users.noreply.old.example"}, nil, "dev", "dev@users.noreply.gitstack.sh"},
		{"another handle's noreply falls back", &User{Handle: "dev", CommitEmail: "joel@users.noreply.gitstack.sh"}, nil, "dev", "dev@users.noreply.gitstack.sh"},
		{"a chosen GitHub noreply after a disconnect falls back", &User{Handle: "joel", CommitEmail: "4242+grindlemire@users.noreply.github.com"}, nil, "joel", "joel@users.noreply.gitstack.sh"},
		{"a chosen GitHub noreply of another account falls back", gh(User{Handle: "joel", CommitEmail: "77+someone@users.noreply.github.com"}), nil, "joel", "4242+grindlemire@users.noreply.github.com"},
		// A GitHub login with capitals: the default and the choice are
		// lowercased alike, so the choice still reads as the default.
		{"a login with capitals", &User{Handle: "joel", GitHubID: 4242, GitHubLogin: "Joel-GH"}, nil, "joel", "4242+joel-gh@users.noreply.github.com"},
		{"a login with capitals, chosen", &User{Handle: "joel", GitHubID: 4242, GitHubLogin: "Joel-GH", CommitEmail: "4242+Joel-GH@users.noreply.github.com"}, nil, "joel", "4242+joel-gh@users.noreply.github.com"},
	} {
		if name, email := CommitIdentity(tc.u, tc.verified, "gitstack.sh"); name != tc.wName || email != tc.mail {
			t.Errorf("%s: CommitIdentity = %q <%s>; want %q <%s>", tc.name, name, email, tc.wName, tc.mail)
		}
	}
}

// The choices are the default first, the other noreply, then the verified
// emails, each once.
func TestCommitEmailChoices(t *testing.T) {
	u := &User{Handle: "joel", GitHubID: 4242, GitHubLogin: "grindlemire"}
	got := CommitEmailChoices(u, []string{"Joel@Work.example", "joel@work.example", "4242+grindlemire@users.noreply.github.com"}, "gitstack.sh")
	want := []string{"4242+grindlemire@users.noreply.github.com", "joel@users.noreply.gitstack.sh", "joel@work.example"}
	if !slices.Equal(got, want) {
		t.Errorf("with GitHub = %v; want %v", got, want)
	}
	mixed := &User{Handle: "joel", GitHubID: 4242, GitHubLogin: "Joel-GH"}
	if got := CommitEmailChoices(mixed, nil, "gitstack.sh"); got[0] != DefaultCommitEmail(mixed, "gitstack.sh") || got[0] != "4242+joel-gh@users.noreply.github.com" {
		t.Errorf("with a capitalized login = %v; want the default, lowercased, first", got)
	}
	got = CommitEmailChoices(&User{Handle: "dev"}, nil, "gitstack.sh")
	if want := []string{"dev@users.noreply.gitstack.sh"}; !slices.Equal(got, want) {
		t.Errorf("without GitHub = %v; want %v", got, want)
	}
	if got := CommitEmailChoices(nil, nil, "gitstack.sh"); got != nil {
		t.Errorf("nil user = %v", got)
	}
}

func TestCleanCommitName(t *testing.T) {
	for in, want := range map[string]string{
		"":               "",
		"  Joel   Q  ":   "Joel Q",
		"Zoë Ångström":   "Zoë Ångström",
		"tab\tseparated": "tab separated",
	} {
		if got, err := CleanCommitName(in); err != nil || got != want {
			t.Errorf("CleanCommitName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"a<b", "a>b", "line\nbreak", "nul\x00", "\xff", "\u202eevil", "zero\u200bwidth", strings.Repeat("x", MaxCommitName+1)} {
		if _, err := CleanCommitName(bad); !errors.Is(err, ErrCommitName) {
			t.Errorf("CleanCommitName(%q) = %v; want ErrCommitName", bad, err)
		}
	}
	if _, err := CleanCommitName(strings.Repeat("é", MaxCommitName)); err != nil {
		t.Errorf("a name of exactly MaxCommitName characters: %v", err)
	}
}

func TestGitStackNoreplyHandle(t *testing.T) {
	for email, want := range map[string]string{
		"joel@users.noreply.gitstack.sh": "joel",
		"Joel@Users.Noreply.127.0.0.1":   "joel",
		"joel@users.noreply.old.example": "joel",
	} {
		if got, ok := GitStackNoreplyHandle(email); !ok || got != want {
			t.Errorf("GitStackNoreplyHandle(%q) = %q, %v; want %q", email, got, ok, want)
		}
	}
	for _, email := range []string{
		"joel@users.noreply.github.com", "4242+joel@users.noreply.github.com",
		"joel@example.com", "joel@users.noreply.", "@users.noreply.gitstack.sh", "joel@noreply.gitstack.sh", "",
	} {
		if got, ok := GitStackNoreplyHandle(email); ok {
			t.Errorf("GitStackNoreplyHandle(%q) = %q; want none", email, got)
		}
	}
}

func TestIsNoreply(t *testing.T) {
	for email, want := range map[string]bool{
		"4242+joel@users.noreply.github.com": true,
		"joel@users.noreply.github.com":      true,
		"joel@users.noreply.gitstack.sh":     true,
		"Joel@Users.Noreply.127.0.0.1":       true,
		"joel@example.com":                   false,
		"users.noreply.github.com":           false,
		"joel@noreply.github.com":            false,
		"":                                   false,
	} {
		if got := IsNoreply(email); got != want {
			t.Errorf("IsNoreply(%q) = %v; want %v", email, got, want)
		}
	}
}

// CommitEmails offers the user's verified emails but one a GitHub-verified
// user holds against an OIDC provider's claim, and never a noreply
// address: neither a GitHub noreply GitHub reported (offered only as the
// connected account's) nor one a provider vouched for.
func TestCommitEmails(t *testing.T) {
	ctx := context.Background()
	s := NewPostgresStore(dbtest.Open(t))
	ann, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 7, Login: "ann", VerifiedEmails: []string{
		"ann@shared.example", "ann@gh.example", "7+ann@users.noreply.github.com",
	}}, "ann", ""))
	if err != nil {
		t.Fatal(err)
	}
	bea := oidcUser(t, s, "bea", testIssuer, "sub-1")
	if err := s.SetOIDCEmails(ctx, bea.ULID, testIssuer, []string{
		"ann@shared.example", "bea@work.example", "ann@users.noreply.gitstack.sh", "7+ann@users.noreply.github.com",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := CommitEmails(ctx, s, ann.ULID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ann@gh.example", "ann@shared.example"}; !slices.Equal(got, want) {
		t.Errorf("ann's = %v; want %v", got, want)
	}
	if got, err = CommitEmails(ctx, s, bea.ULID); err != nil {
		t.Fatal(err)
	}
	if want := []string{"bea@work.example"}; !slices.Equal(got, want) {
		t.Errorf("bea's = %v; want %v (the shared one is ann's, the noreply addresses no one's to choose)", got, want)
	}

	// ResolveCommitIdentity reads them: bea's choice of the shared address
	// does not hold, her work one does.
	if err := s.SetCommitIdentity(ctx, bea.ULID, "", "ann@shared.example"); err != nil {
		t.Fatal(err)
	}
	u, _ := s.ByULID(ctx, bea.ULID)
	if _, email := ResolveCommitIdentity(ctx, s, u, "gitstack.sh"); email != "bea@users.noreply.gitstack.sh" {
		t.Errorf("bea choosing ann's address authors as %q; want her noreply", email)
	}
	if err := s.SetCommitIdentity(ctx, bea.ULID, "", "bea@work.example"); err != nil {
		t.Fatal(err)
	}
	u, _ = s.ByULID(ctx, bea.ULID)
	if _, email := ResolveCommitIdentity(ctx, s, u, "gitstack.sh"); email != "bea@work.example" {
		t.Errorf("bea choosing her work address authors as %q", email)
	}
}

func TestAuthorEmailOK(t *testing.T) {
	for email, want := range map[string]bool{
		"ann@work.example":     true,
		"":                     false,
		"ann x@work.example":   false,
		"ann<x>@work.example":  false,
		"ann\x00@work.example": false,
	} {
		if got := authorEmailOK(email); got != want {
			t.Errorf("authorEmailOK(%q) = %v; want %v", email, got, want)
		}
	}
}
