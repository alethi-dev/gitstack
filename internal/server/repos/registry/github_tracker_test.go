package registry

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// githubTrackers reads the repo's GitHub issue trackers as id, status and
// settings.
func githubTrackers(t *testing.T, s *PostgresStore, repoID string) [][3]string {
	t.Helper()
	rows, err := s.sqlDB.Query(`SELECT id, status, settings_json FROM integrations
		WHERE repo_id = $1 AND kind = 'github' AND job = 'issues'`, repoID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][3]string
	for rows.Next() {
		var r [3]string
		if err := rows.Scan(&r[0], &r[1], &r[2]); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// Linking a repo to GitHub gives it one GitHub issue tracker answering to
// "#"; linking again keeps that row, an unlink leaves it, and a link
// after a break turns it back on.
func TestGitHubLinkAddsTheIssueTracker(t *testing.T) {
	ctx := context.Background()
	s := newGrantsTestStore(t)
	id := repotest.ID("olivia", "app")
	if got := githubTrackers(t, s, id); len(got) != 0 {
		t.Fatalf("unlinked repo has trackers %v", got)
	}
	// A link still waiting on the App installation is not a link yet.
	if err := s.SetGitHubLink(ctx, "olivia", "app", GitHubLink{Owner: "octo", Repo: "app"}); err != nil {
		t.Fatal(err)
	}
	if got := githubTrackers(t, s, id); len(got) != 0 {
		t.Fatalf("an unconfigured link added %v", got)
	}
	link := GitHubLink{Owner: "octo", Repo: "app", RepoID: 7, InstallationID: 1, MirrorEnabled: true}
	if err := s.SetGitHubLink(ctx, "olivia", "app", link); err != nil {
		t.Fatal(err)
	}
	first := githubTrackers(t, s, id)
	if len(first) != 1 || first[0][1] != "active" || first[0][2] != `{"prefixes":"#"}` {
		t.Fatalf("after linking: %v", first)
	}
	if err := s.SetGitHubLink(ctx, "olivia", "app", link); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGitHubLink(ctx, "olivia", "app", GitHubLink{}); err != nil {
		t.Fatal(err)
	}
	if got := githubTrackers(t, s, id); len(got) != 1 || got[0][0] != first[0][0] {
		t.Fatalf("relink or unlink changed the tracker: %v, was %v", got, first)
	}
	if _, err := s.sqlDB.Exec(`UPDATE integrations SET status = 'broken', status_detail = 'unlinked' WHERE id = $1`, first[0][0]); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGitHubLink(ctx, "olivia", "app", link); err != nil {
		t.Fatal(err)
	}
	if got := githubTrackers(t, s, id); len(got) != 1 || got[0][0] != first[0][0] || got[0][1] != "active" {
		t.Fatalf("relinking a broken tracker: %v", got)
	}
}

// A repo created already linked (an import) gets its tracker at creation.
func TestCreateLinkedRepoAddsTheIssueTracker(t *testing.T) {
	s := newGrantsTestStore(t)
	id := repotest.ID("olivia", "imported")
	if err := s.Create(context.Background(), Repo{ID: id, Namespace: "olivia", Name: "imported", OwnerULID: "O1",
		GitHubLink: GitHubLink{Owner: "octo", Repo: "imported", RepoID: 8, InstallationID: 1}}); err != nil {
		t.Fatal(err)
	}
	if got := githubTrackers(t, s, id); len(got) != 1 {
		t.Fatalf("imported repo's trackers = %v, want one", got)
	}
}

// Every new repo gets GitStack's own issue tracker, answering to "I".
func TestCreateAddsTheGitStackTracker(t *testing.T) {
	s := newGrantsTestStore(t)
	id := repotest.ID("olivia", "app")
	rows, err := s.sqlDB.Query(`SELECT settings_json FROM integrations WHERE repo_id = $1 AND kind = 'gitstack' AND job = 'issues'`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var settings string
		if err := rows.Scan(&settings); err != nil {
			t.Fatal(err)
		}
		got = append(got, settings)
	}
	if len(got) != 1 || got[0] != `{"prefixes":"I"}` {
		t.Fatalf("gitstack trackers = %v, want one answering to I", got)
	}
}
