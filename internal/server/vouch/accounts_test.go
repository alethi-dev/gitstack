package vouch

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	trustdown "github.com/alethi-dev/gitstack/internal/vouch"
)

// Entries resolve to accounts by GitHub login, compared lowercased, and by
// this server's handle; a login two accounts hold resolves to neither, and
// the gate reads it as shared.
func TestResolveAndSharedLogins(t *testing.T) {
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	for _, u := range []users.User{
		{ULID: "01J000000000000000000000A1", Handle: "alice", GitHubID: 1, GitHubLogin: "Alice-GH", CreatedAt: "t"},
		{ULID: "01J000000000000000000000B2", Handle: "bob", CreatedAt: "t"},
		{ULID: "01J000000000000000000000C3", Handle: "carol", GitHubID: 3, GitHubLogin: "twin", CreatedAt: "t"},
		{ULID: "01J000000000000000000000D4", Handle: "dave", GitHubID: 4, GitHubLogin: "Twin", CreatedAt: "t"},
	} {
		if err := us.Add(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	g := New(Config{Accounts: NewAccounts(sqlDB), PublicURL: "https://gitstack.sh"})
	lines := trustdown.Parse([]byte("# c\nalice-gh\ngithub:ALICE-gh\ngitstack:bob\n-twin\ncodeberg:alice\ngit.acme.com:bob\nnobody\n"))
	matches, err := g.Resolve(context.Background(), lines)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alice", "alice", "bob", "", "", "", ""}
	if len(matches) != len(want) {
		t.Fatalf("matches = %+v", matches)
	}
	for i, m := range matches {
		got := ""
		if m.Account != nil {
			got = m.Account.Handle
		}
		if got != want[i] {
			t.Errorf("%s: account %q, want %q", m.Line, got, want[i])
		}
	}
	shared, err := g.loginShared(context.Background(), "twin")
	if err != nil || !shared {
		t.Errorf("twin shared = %v, %v; want true", shared, err)
	}
	if shared, err := g.loginShared(context.Background(), "alice-gh"); err != nil || shared {
		t.Errorf("alice-gh shared = %v, %v; want false", shared, err)
	}
}
