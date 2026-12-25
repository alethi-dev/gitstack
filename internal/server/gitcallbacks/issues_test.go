package gitcallbacks

import (
	"context"
	"errors"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

type recordedLinks struct {
	calls []string
	check error
}

func (r *recordedLinks) CheckRefs(context.Context, registry.Repo, []string) error { return r.check }

func (r *recordedLinks) LinkFixes(_ context.Context, rec registry.Repo, branch string, fixes []string, _ issues.Pusher) {
	for _, n := range fixes {
		r.calls = append(r.calls, rec.QualifiedName()+" "+branch+" "+n)
	}
}

func (r *recordedLinks) UnlinkFixes(_ context.Context, rec registry.Repo, branch string, dropped, kept []string, _ issues.Pusher) {
	for _, n := range dropped {
		r.calls = append(r.calls, rec.QualifiedName()+" "+branch+" -"+n+" keeping "+strings.Join(kept, ","))
	}
}

// A recorded push's fixes become issue links of its stack, and the ones it
// took out are unlinked (even when none are left); an event with neither,
// or for a repo the registry does not know, links nothing.
func TestReviewsChangedLinksFixes(t *testing.T) {
	ctx := context.Background()
	reg := registry.NewPostgresStore(dbtest.Open(t))
	if err := reg.Create(ctx, registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo",
		OwnerULID: "01J000000000000000000000A0", CreatedAt: "2026-11-24T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	links := &recordedLinks{}
	c := New(&config.Config{}, Deps{Repos: reg, Issues: links})
	for _, ev := range []gitserver.ReviewsChanged{
		{EventHeader: gitserver.EventHeader{Repo: repotest.RepoID("dev", "repo")}, Cause: gitserver.CausePush, Branch: "feat", Fixes: manifest.Refs{"#3", "#4"}},
		{EventHeader: gitserver.EventHeader{Repo: repotest.RepoID("dev", "repo")}, Cause: gitserver.CausePush, Branch: "other"},
		{EventHeader: gitserver.EventHeader{Repo: repotest.RepoID("dev", "repo")}, Cause: gitserver.CausePush, Branch: "feat", Fixes: manifest.Refs{"#3"}, Unfixed: manifest.Refs{"#4"}},
		{EventHeader: gitserver.EventHeader{Repo: repotest.RepoID("dev", "repo")}, Cause: gitserver.CausePush, Branch: "last", Unfixed: manifest.Refs{"I1"}},
		{EventHeader: gitserver.EventHeader{Repo: repotest.RepoID("dev", "gone")}, Cause: gitserver.CausePush, Branch: "feat", Fixes: manifest.Refs{"#5"}},
	} {
		if err := c.Publish(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"dev/repo feat #3", "dev/repo feat #4", "dev/repo feat #3", "dev/repo feat -#4 keeping #3", "dev/repo last -I1 keeping "}; !slices.Equal(links.calls, want) {
		t.Fatalf("links = %v, want %v", links.calls, want)
	}
}

// A push whose manifest adds a reference the repo can't resolve is
// refused with the tracker's words; one that adds none, or whose lookup
// fails, goes on.
func TestPushRefusesUnknownIssuePrefix(t *testing.T) {
	ctx := context.Background()
	reg := registry.NewPostgresStore(dbtest.Open(t))
	if err := reg.Create(ctx, registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo",
		OwnerULID: "01J000000000000000000000A0", CreatedAt: "2026-11-24T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	links := &recordedLinks{}
	c := New(&config.Config{}, Deps{Repos: reg, Issues: links})
	req := gitserver.PushAuthorization{Repo: repotest.RepoID("dev", "repo"), Fixes: []string{"ENG-12"}}
	links.check = &issues.UnknownPrefixError{Ref: "ENG-12", Prefixes: []string{"#", "I"}}
	v := c.checkFixes(ctx, req)
	if v == nil || v.Code != "issue_prefix_unknown" || !strings.Contains(v.Message, "ENG-12: no issue tracker of this repo uses that prefix (its prefixes: #, I)") {
		t.Fatalf("unknown prefix = %+v", v)
	}
	links.check = &issues.BadKeyError{Ref: "I0", Label: "GitStack"}
	if v := c.checkFixes(ctx, req); v == nil || v.Code != "issue_ref_invalid" {
		t.Fatalf("bad key = %+v", v)
	}
	links.check = errors.New("db down")
	if v := c.checkFixes(ctx, req); v != nil {
		t.Fatalf("a failed lookup refused: %+v", v)
	}
	links.check = &issues.UnknownPrefixError{Ref: "ENG-12"}
	if v := c.checkFixes(ctx, gitserver.PushAuthorization{Repo: req.Repo}); v != nil {
		t.Fatalf("a push adding no references refused: %+v", v)
	}
}
