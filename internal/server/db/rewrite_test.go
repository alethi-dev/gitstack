package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func TestCommitRewrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlDB, url := dbtest.OpenURL(t)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := sqlDB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO repos (namespace, name, id, created_at) VALUES ('acme', 'web', 'repo1', '2026-01-01T00:00:00Z')`)
	exec(`INSERT INTO land_reds (namespace, name, top_sha, state, created_at, updated_at) VALUES ('acme', 'web', 'aa', 'reverting', '', '')`)

	apply := func(commit, recovered bool) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := db.CommitRewrite(ctx, tx, "repo1", db.InsertAdminAuditParams{ID: "a1", Action: "repo.rewrite_history", TargetID: "repo1"}, recovered); err != nil {
			return err
		}
		if commit {
			return tx.Commit(ctx)
		}
		return nil
	}
	rows := func() (n int) {
		if err := sqlDB.QueryRow(`SELECT count(*) FROM admin_audit WHERE action = 'repo.rewrite_history'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := apply(true, false); !errors.Is(err, db.ErrRevertUnfinished) {
		t.Fatalf("with a revert under way: %v", err)
	}
	if err := apply(false, true); err != nil {
		t.Fatalf("a recovery with a revert under way: %v", err)
	}
	exec(`UPDATE land_reds SET state = 'reverted'`)
	if err := apply(false, false); err != nil || rows() != 0 {
		t.Fatalf("rolled back: %v, %d rows", err, rows())
	}
	if err := apply(true, false); err != nil || rows() != 1 {
		t.Fatalf("committed: %v, %d rows", err, rows())
	}
}

func TestUpdateRewritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := sqlDB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const findings = `[{"key":"1","path":"config","message":"m"},{"key":"2","path":"main.go","message":"m"},{"key":"3","message":"m"}]`
	for _, id := range []string{"repo1", "repo2"} {
		exec(`INSERT INTO repos (namespace, name, id, created_at) VALUES ('acme', $1, $1, '')`, id)
		exec(`INSERT INTO server_commits (repo_id, sha, user_ulid) VALUES ($1, 'old1', 'u'), ($1, 'same', 'u')`, id)
		exec(`INSERT INTO push_evaluations (id, repo_id, ref, kind, sha, error, error_line, next_at, created_at, updated_at)
			VALUES ($1 || 'a', $1, 'r', 'base', 'old1', 'bad', 'line', now(), now(), now()), ($1 || 'b', $1, 'r', 'base', 'same', 'bad', 'line', now(), now(), now())`, id)
		exec(`INSERT INTO integrations (id, repo_id, kind, job, secrets_sealed, created_at, updated_at) VALUES ($1 || 'i', $1, 'webhook', 'ci', '', '', '')`, id)
		exec(`INSERT INTO check_requests (id, repo_id, integration_id, target, ref, sha, deadline, delivery, next_at, expires_at, created_at, updated_at)
			SELECT $1 || x, $1, $1 || 'i', x, 'r', x, now(), 'd', now(), now(), now(), now() FROM unnest(ARRAY['old1', 'old2', 'same']) x`, id)
		exec(`INSERT INTO check_results (request_id, check_name, repo_id, integration_id, commit_sha, outcome, findings_json)
			SELECT $1 || x, 'c', $1, $1 || 'i', x, 'failure', CASE x WHEN 'old2' THEN 'null' ELSE $2 END FROM unnest(ARRAY['old1', 'old2', 'same']) x`, id, findings)
		exec(`INSERT INTO gh_pr_review_comments (namespace, name, github_id, pr_number, diff_hunk) VALUES ('acme', $1, 1, 1, '@@')`, id)
	}
	one := func(q string, args ...any) (s string) {
		t.Helper()
		if err := sqlDB.QueryRow(q, args...).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	state := func(id string) [6]string {
		return [6]string{
			one(`SELECT string_agg(sha, ',' ORDER BY sha) FROM server_commits WHERE repo_id = $1`, id),
			one(`SELECT string_agg(error || error_line, ',' ORDER BY id) FROM push_evaluations WHERE repo_id = $1`, id),
			one(`SELECT coalesce(string_agg(f->>'key', ',' ORDER BY f->>'key'), '') FROM check_results, json_array_elements(findings_json::json) f WHERE request_id = $1 || 'old1'`, id),
			one(`SELECT findings_json FROM check_results WHERE request_id = $1 || 'old2'`, id),
			one(`SELECT findings_json FROM check_results WHERE request_id = $1 || 'same'`, id),
			one(`SELECT diff_hunk FROM gh_pr_review_comments WHERE name = $1`, id),
		}
	}
	untouched := state("repo2")
	commits := map[string]string{"old1": "new1", "old2": "new2"}
	want := [6]string{"new1,same", "bad,badline", "2", "null", findings, ""}
	for range 2 { // the step may run again
		if err := db.UpdateRewritten(ctx, sqlDB, "repo1", commits, []string{"config"}); err != nil {
			t.Fatal(err)
		}
		if got := state("repo1"); got != want {
			t.Fatalf("got %q\nwant %q", got, want)
		}
	}
	if err := db.UpdateRewritten(ctx, sqlDB, "repo1", commits, nil); err != nil {
		t.Fatal(err)
	}
	want[2] = ""
	if got := state("repo1"); got != want {
		t.Errorf("with every path counted: %q", got)
	}
	if got := state("repo2"); got != untouched {
		t.Errorf("another repo changed: %q", got)
	}
}
