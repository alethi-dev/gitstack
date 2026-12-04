package db_test

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// TestIdentitiesFill runs the identities migration (00002) over users as
// production has them: GitHub accounts, including one that signed up with a
// picked handle; a dev-auth user; and the demo personas (demoseed's people),
// who have no sign-in and github_id 0. Each GitHub account gets its github
// identity, the rest none, and the migration goes down again.
func TestIdentitiesFill(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	if err := db.MigrateDownTo(ctx, sqlDB, 1); err != nil {
		t.Fatalf("down to the baseline: %v", err)
	}
	q := db.New(sqlDB)
	type fixture struct {
		ulid, handle, login, created string
		githubID                     int64
	}
	github := []fixture{
		{"01HGITHUB00000000000000001", "grindlemire", "grindlemire", "2026-05-01T00:00:00Z", 1234567},
		{"01HGITHUB00000000000000002", "picked", "Octo-Cat", "2026-11-02T10:00:00Z", 9007199254740993},
	}
	noSignIn := []fixture{
		{ulid: "01HDEVAUTH0000000000000001", handle: "dev", created: "2026-06-01T00:00:00Z"},
		// demoseed's people, as ensureUsers writes them.
		{ulid: "01HACMEACMEACMEACMEACME000", handle: "demo", created: "2026-01-01T00:00:00Z"},
		{ulid: "01HREV00000000000000000000", handle: "robin-acme", created: "2026-01-01T00:00:00Z"},
		{ulid: "01HTEAMMATE000000000000001", handle: "maya-acme", created: "2026-01-01T00:00:00Z"},
		{ulid: "01HTEAMMATE000000000000002", handle: "jun-acme", created: "2026-01-01T00:00:00Z"},
		{ulid: "01HTEAMMATE000000000000003", handle: "priya-acme", created: "2026-01-01T00:00:00Z"},
		{ulid: "01HTEAMMATE000000000000004", handle: "theo-acme", created: "2026-01-01T00:00:00Z"},
	}
	for _, f := range slices.Concat(github, noSignIn) {
		p := insertUserParams(f.ulid, f.handle)
		p.GitHubID, p.GitHubLogin, p.CreatedAt = f.githubID, f.login, f.created
		if err := q.InsertUser(ctx, p); err != nil {
			t.Fatalf("insert %s: %v", f.handle, err)
		}
	}

	if err := db.Migrate(ctx, sqlDB); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, f := range github {
		ids, err := q.ListIdentitiesByUser(ctx, f.ulid)
		if err != nil {
			t.Fatal(err)
		}
		want := db.Identity{
			UserULID: f.ulid, Method: "github", Subject: strconv.FormatInt(f.githubID, 10),
			Name: f.login, CreatedAt: f.created,
		}
		if len(ids) != 1 || ids[0] != want {
			t.Errorf("%s: identities %+v, want %+v", f.handle, ids, want)
		}
		u, err := q.GetUserByIdentity(ctx, db.GetUserByIdentityParams{Method: "github", Subject: want.Subject})
		if err != nil || u.ULID != f.ulid {
			t.Errorf("%s: GetUserByIdentity = %s, %v", f.handle, u.ULID, err)
		}
	}
	for _, f := range noSignIn {
		if ids, err := q.ListIdentitiesByUser(ctx, f.ulid); err != nil || len(ids) != 0 {
			t.Errorf("%s: identities %+v, %v; want none", f.handle, ids, err)
		}
	}

	if err := db.MigrateDownTo(ctx, sqlDB, 1); err != nil {
		t.Fatalf("down: %v", err)
	}
	var exists bool
	if err := sqlDB.QueryRowContext(ctx, `SELECT to_regclass('identities') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Errorf("identities after down: %v, %v", exists, err)
	}
	if n, err := q.CountUsers(ctx); err != nil || n != int64(len(github)+len(noSignIn)) {
		t.Errorf("users after down = %d, %v", n, err)
	}
}
