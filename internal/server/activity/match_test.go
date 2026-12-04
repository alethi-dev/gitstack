package activity

import (
	"testing"
	"time"
)

func TestDirectoryMatch(t *testing.T) {
	dir := NewDirectory([]CommitUser{
		{ULID: "A", Handle: "alice", Email: "Alice@Example.com", GitHubID: 101, GitHubLogin: "alice-gh", TimeZone: "America/New_York"},
		{ULID: "B", Handle: "bob", GitHubID: 202}, // no login stored: the handle stands in
		{ULID: "C", Handle: "cy", Email: "cy@example.com"},
		{ULID: "D", Handle: "dee", Email: "cy@example.com"}, // claims cy's email too
		{ULID: "E", Handle: "eve", Email: "", TimeZone: "Not/AZone"},
		{ULID: "F", Handle: "fay", Email: "fay@home.example", Emails: []string{"fay@work.example", "fay@home.example"}},
		{ULID: "G", Handle: "gus", Emails: []string{"shared@work.example", "gus@work.example"}},
		{ULID: "H", Handle: "hal", Emails: []string{"Shared@Work.example", "ivy@example.com"}}, // gus's and ivy's emails too
		{ULID: "I", Handle: "ivy", Email: "ivy@example.com"},
	})
	for _, tc := range []struct {
		email string
		want  string
	}{
		{"alice@example.com", "A"},
		{"  ALICE@EXAMPLE.COM ", "A"},
		{"101+alice-gh@users.noreply.github.com", "A"},
		{"101+old-login@users.noreply.github.com", "A"}, // renamed on GitHub: the id decides
		{"alice-gh@users.noreply.github.com", "A"},
		{"alice@users.noreply.github.com", ""}, // the handle only stands in when no login is stored
		{"202+bob@users.noreply.github.com", "B"},
		{"bob@users.noreply.github.com", "B"},
		{"bob@example.com", ""},
		{"cy@example.com", ""},    // two users claim it
		{"FAY@work.example", "F"}, // a verified email beyond the account email
		{"fay@home.example", "F"},
		{"shared@work.example", ""}, // two users verified it
		{"gus@work.example", "G"},
		{"ivy@example.com", ""}, // ivy's account email, verified by hal too
		{"", ""},
		{"303+alice-gh@users.noreply.github.com", ""},
		{"x+alice-gh@users.noreply.github.com", ""},
	} {
		got, _, ok := dir.Match(tc.email)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("Match(%q) = %q %v, want %q", tc.email, got, ok, tc.want)
		}
	}
	_, loc, _ := dir.Match("alice@example.com")
	if loc.String() != "America/New_York" {
		t.Errorf("alice's zone = %s", loc)
	}
	if _, loc, _ := dir.Match("bob@users.noreply.github.com"); loc != time.UTC {
		t.Errorf("bob's zone = %s, want UTC", loc)
	}
}

func TestCommitKeysWithoutGitHub(t *testing.T) {
	if got := commitKeys(CommitUser{ULID: "C", Handle: "cy"}); len(got) != 0 {
		t.Errorf("keys = %v, want none for a user with no email and no GitHub", got)
	}
	got := commitKeys(CommitUser{ULID: "A", Handle: "a", Email: "7+a@users.noreply.github.com", GitHubID: 7})
	if len(got) != 2 || got[0] != "github:7" || got[1] != "a@users.noreply.github.com" {
		t.Errorf("keys = %v, want the id key once and the login form", got)
	}
}

// MatchServerWritten counts a GitStack noreply address, on any host, for
// the user the server wrote the commit for, when the address names them.
func TestDirectoryMatchServerWritten(t *testing.T) {
	d := NewDirectory([]CommitUser{
		{ULID: "A", Handle: "Alice", TimeZone: "America/New_York"},
		{ULID: "B", Handle: "bob", Email: "bob@users.noreply.gitstack.sh"},
	})
	for _, tc := range []struct {
		email, writtenFor, want string
	}{
		{"alice@users.noreply.gitstack.sh", "A", "A"},
		{"ALICE@users.noreply.old.example", "A", "A"},
		{"alice@users.noreply.gitstack.sh", "", ""},
		{"alice@users.noreply.gitstack.sh", "B", ""},
		{"alice@users.noreply.gitstack.sh", "Z", ""},
		{"alice@users.noreply.github.com", "A", ""},
		{"alice@example.com", "A", ""},
	} {
		got, loc, ok := d.MatchServerWritten(tc.email, tc.writtenFor)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("MatchServerWritten(%q, %q) = %q, %v; want %q", tc.email, tc.writtenFor, got, ok, tc.want)
		}
		if ok && tc.want == "A" && loc.String() != "America/New_York" {
			t.Errorf("alice's zone = %v", loc)
		}
	}
	// Never by email alone, even when it is the user's account email.
	if _, _, ok := d.Match("bob@users.noreply.gitstack.sh"); ok {
		t.Error("a GitStack noreply address matched by email")
	}
}
