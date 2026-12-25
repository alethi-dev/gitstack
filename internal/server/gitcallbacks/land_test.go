package gitcallbacks

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// The commits the server writes for a user are authored by them, post as
// self or not: their display name (else handle) at their GitHub noreply
// address when GitHub is connected, else GitStack's noreply address on
// the public URL's host.
func TestResolveIdentityCommitAuthor(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	for _, u := range []users.User{
		{ULID: "01HAAAAAAAAAAAAAAAAAAAAAA1", Handle: "joel", DisplayName: "Joel Holsteen", GitHubID: 4242, GitHubLogin: "grindlemire", PostAsSelf: true, CreatedAt: "t"},
		{ULID: "01HAAAAAAAAAAAAAAAAAAAAAA2", Handle: "nodisplay", GitHubID: 7, GitHubLogin: "octo", PostAsSelf: true, CreatedAt: "t"},
		{ULID: "01HAAAAAAAAAAAAAAAAAAAAAA3", Handle: "quiet", DisplayName: "Q", GitHubID: 8, GitHubLogin: "q", CreatedAt: "t"},
		{ULID: "01HAAAAAAAAAAAAAAAAAAAAAA4", Handle: "nogh", DisplayName: "N", PostAsSelf: true, CreatedAt: "t", IsAdmin: true},
	} {
		if err := us.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	c := New(&config.Config{PublicURL: "https://git.example.com:8443"}, Deps{Users: us})
	for ulid, want := range map[string]gitserver.Identity{
		"01HAAAAAAAAAAAAAAAAAAAAAA1": {Handle: "joel", Name: "Joel Holsteen", Email: "4242+grindlemire@users.noreply.github.com"},
		"01HAAAAAAAAAAAAAAAAAAAAAA2": {Handle: "nodisplay", Name: "nodisplay", Email: "7+octo@users.noreply.github.com"},
		"01HAAAAAAAAAAAAAAAAAAAAAA3": {Handle: "quiet", Name: "Q", Email: "8+q@users.noreply.github.com"},
		"01HAAAAAAAAAAAAAAAAAAAAAA4": {Handle: "nogh", Name: "N", Email: "nogh@users.noreply.git.example.com", IsAdmin: true},
	} {
		got, err := c.ResolveIdentity(context.Background(), ulid)
		if err != nil || got != want {
			t.Errorf("%s: got %+v, %v; want %+v", ulid, got, err, want)
		}
	}
	if _, err := c.ResolveIdentity(context.Background(), "01HAAAAAAAAAAAAAAAAAAAAAA9"); err == nil {
		t.Error("an unknown user must be an error")
	}
}

type gateFunc func(context.Context, gitserver.LandPlan) (gitserver.Verdict, error)

func (f gateFunc) ApproveLand(ctx context.Context, plan gitserver.LandPlan) (gitserver.Verdict, error) {
	return f(ctx, plan)
}

// ApproveLand is the land gate's answer; with no gate wired, an error, so
// the land fails closed.
func TestApproveLandDelegatesAndFailsClosed(t *testing.T) {
	ctx := context.Background()
	if _, err := New(&config.Config{}, Deps{}).ApproveLand(ctx, gitserver.LandPlan{}); !errors.Is(err, errNotWired) {
		t.Fatalf("no gate: err = %v; want errNotWired", err)
	}
	want := gitserver.Verdict{Status: 409, Code: "no_lgtm", Message: "m"}
	c := New(&config.Config{}, Deps{Lands: gateFunc(func(_ context.Context, p gitserver.LandPlan) (gitserver.Verdict, error) {
		if p.Stage != gitserver.LandPlanned {
			t.Errorf("stage = %q", p.Stage)
		}
		return want, nil
	})})
	if got, err := c.ApproveLand(ctx, gitserver.LandPlan{Stage: gitserver.LandPlanned}); err != nil || got.Code != want.Code || got.Status != 409 {
		t.Fatalf("got %+v, %v", got, err)
	}
}
