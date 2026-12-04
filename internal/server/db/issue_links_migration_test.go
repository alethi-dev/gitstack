package db_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// TestIssueLinksGivesLinkedReposATracker runs the issue tracker migration
// (00024) over repos as a build before it left them: each repo linked to
// GitHub gets one GitHub issue tracker answering to "#", with a ULID-shaped
// id and no secrets, and the others none. Down removes the trackers.
func TestIssueLinksGivesLinkedReposATracker(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	if err := db.MigrateDownTo(ctx, sqlDB, 23); err != nil {
		t.Fatalf("down to 00023: %v", err)
	}
	q := db.New(sqlDB)
	for _, r := range []db.InsertRepoParams{
		{ID: "01LINKED00000000000000000A", Namespace: "acme", Name: "linked", OwnerULID: "O", CreatedAt: "t", Visibility: "public",
			DefaultBranch: "main", GHOwner: "acme", GHRepo: "linked", GHRepoID: 1, GHInstallationID: 2},
		{ID: "01PENDING0000000000000000A", Namespace: "acme", Name: "pending", OwnerULID: "O", CreatedAt: "t", Visibility: "public",
			DefaultBranch: "main", GHOwner: "acme", GHRepo: "pending"},
		{ID: "01PLAIN000000000000000000A", Namespace: "acme", Name: "plain", OwnerULID: "O", CreatedAt: "t", Visibility: "public",
			DefaultBranch: "main"},
	} {
		if err := q.InsertRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(ctx, sqlDB); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rows, err := sqlDB.Query(`SELECT id, repo_id, kind, job, settings_json, length(secrets_sealed), status FROM integrations WHERE kind = 'github'`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		id, repo, kind, job, settings, status string
		box                                   int
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.repo, &r.kind, &r.job, &r.settings, &r.box, &r.status); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	rows.Close()
	if len(got) != 1 {
		t.Fatalf("trackers = %+v, want one for acme/linked", got)
	}
	r := got[0]
	if r.repo != "01LINKED00000000000000000A" || r.kind != "github" || r.job != "issues" || r.settings != `{"prefixes":"#"}` ||
		r.box != 0 || r.status != "active" || !ulid.Valid(r.id) {
		t.Fatalf("tracker = %+v", r)
	}

	if err := db.MigrateDownTo(ctx, sqlDB, 23); err != nil {
		t.Fatalf("down: %v", err)
	}
	var n int
	if err := sqlDB.QueryRow(`SELECT count(*) FROM integrations`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("integrations after down = %d, %v; want none", n, err)
	}
}
