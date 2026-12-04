package registry

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// A GitHub repository links to one GitStack repo: GitHub's webhooks name it
// by id, so a second link would hand one repo's events to another. Create
// and SetGitHubLink both refuse it; relinking a repo to its own GitHub
// repository, and repos with no GitHub id, are unaffected. Before the fix
// both links were stored.
func TestGitHubRepoLinksOnce(t *testing.T) {
	ctx := context.Background()
	s := newGrantsTestStore(t) // olivia/app, unlinked
	link := GitHubLink{Owner: "octo", Repo: "app", RepoID: 41, InstallationID: 1, MirrorEnabled: true}
	if err := s.SetGitHubLink(ctx, "olivia", "app", link); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGitHubLink(ctx, "olivia", "app", link); err != nil {
		t.Fatalf("relinking a repo to its own GitHub repository: %v", err)
	}

	err := s.Create(ctx, Repo{ID: repotest.ID("alice", "copy"), Namespace: "alice", Name: "copy", OwnerULID: "A1",
		GitHubLink: GitHubLink{Owner: "octo", Repo: "app", RepoID: 41}})
	if !errors.Is(err, ErrGitHubRepoLinked) {
		t.Fatalf("create with a linked GitHub id: err = %v; want ErrGitHubRepoLinked", err)
	}
	if _, ok := s.Get(ctx, "alice", "copy"); ok {
		t.Fatal("the refused repo was stored")
	}

	if err := s.Create(ctx, Repo{ID: repotest.ID("bob", "other"), Namespace: "bob", Name: "other", OwnerULID: "B1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGitHubLink(ctx, "bob", "other", GitHubLink{Owner: "octo", Repo: "app", RepoID: 41}); !errors.Is(err, ErrGitHubRepoLinked) {
		t.Fatalf("link to a linked GitHub id: err = %v; want ErrGitHubRepoLinked", err)
	}
	if got, _ := s.Get(ctx, "bob", "other"); got.GitHubLink.RepoID != 0 {
		t.Fatalf("bob/other link = %+v; want it unchanged", got.GitHubLink)
	}
	// No id (a link still waiting for the app's install) never conflicts.
	if err := s.SetGitHubLink(ctx, "bob", "other", GitHubLink{Owner: "octo", Repo: "pending"}); err != nil {
		t.Fatalf("link without an id: %v", err)
	}
	// Once olivia/app lets go, the id is free.
	if err := s.SetGitHubLink(ctx, "olivia", "app", GitHubLink{}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGitHubLink(ctx, "bob", "other", GitHubLink{Owner: "octo", Repo: "app", RepoID: 41}); err != nil {
		t.Fatalf("link to a freed id: %v", err)
	}
}

// Two links racing to one GitHub id: exactly one wins.
func TestGitHubRepoLinksOnceUnderRace(t *testing.T) {
	ctx := context.Background()
	s := newGrantsTestStore(t)
	const n = 6
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := string(rune('a' + i))
			errs[i] = s.Create(ctx, Repo{ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: "A1",
				GitHubLink: GitHubLink{Owner: "octo", Repo: "race", RepoID: 99}})
		}(i)
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrGitHubRepoLinked):
			t.Errorf("racing create: %v; want success or ErrGitHubRepoLinked", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d creates linked GitHub id 99; want exactly 1", won)
	}
}
