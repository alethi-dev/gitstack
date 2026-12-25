package aggregate

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestResolveIdentitySurfacesAvatarURL(t *testing.T) {
	store := users.NewPostgresStore(dbtest.Open(t))
	uid, _ := ulid.New()
	if err := store.Add(context.Background(), users.User{
		ULID:            uid,
		Handle:          "alice",
		DisplayName:     "Alice",
		CreatedAt:       "2026-06-12T00:00:00Z",
		GitHubAvatarURL: "https://avatars.githubusercontent.com/u/7?v=4",
	}); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	id := resolveIdentity(context.Background(), Deps{Users: store}, uid)

	if id.Handle != "alice" {
		t.Errorf("Handle = %q; want alice", id.Handle)
	}
	if id.AvatarURL != "https://avatars.githubusercontent.com/u/7?v=4" {
		t.Errorf("AvatarURL = %q; want the user's GitHub avatar surfaced", id.AvatarURL)
	}
}

// TestResolveIdentitySystemULIDIsGitstack: reviews materialized by the server
// (e.g. the repo-settings owners proposal flow) are authored as
// refs.SystemULID, which has no users-store row. They must display as
// "gitstack", never as an empty author.
func TestResolveIdentitySystemULIDIsGitstack(t *testing.T) {
	id := resolveIdentity(context.Background(), Deps{}, refs.SystemULID)
	if id.Handle != "gitstack" {
		t.Errorf("Handle = %q; want gitstack", id.Handle)
	}
	if id.Name != "gitstack" {
		t.Errorf("Name = %q; want gitstack", id.Name)
	}
	if id.ULID != refs.SystemULID {
		t.Errorf("ULID = %q; want %q", id.ULID, refs.SystemULID)
	}
}

func TestResolveIdentityEmptyAvatarForUnknownULID(t *testing.T) {
	store := users.NewPostgresStore(dbtest.Open(t))
	id := resolveIdentity(context.Background(), Deps{Users: store}, "01HZZZZZZZZZZZZZZZZZZZZZZZ")
	if id.AvatarURL != "" {
		t.Errorf("AvatarURL = %q; want empty for unknown ULID", id.AvatarURL)
	}
}
