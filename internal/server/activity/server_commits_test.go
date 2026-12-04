package activity

import (
	"context"
	"maps"
	"testing"
)

// RecordServerCommits keeps each commit's first author, per repo, and
// skips incomplete entries.
func TestRecordServerCommits(t *testing.T) {
	ctx := context.Background()
	r, sqlDB := newTestRecorder(t)
	r.RecordServerCommits(ctx, "repo-1", []ServerCommit{{SHA: "aaa", UserULID: "A"}, {SHA: "bbb", UserULID: "B"}, {SHA: "", UserULID: "A"}, {SHA: "ccc"}})
	r.RecordServerCommits(ctx, "repo-1", []ServerCommit{{SHA: "aaa", UserULID: "B"}})
	r.RecordServerCommits(ctx, "repo-2", []ServerCommit{{SHA: "aaa", UserULID: "B"}})
	r.RecordServerCommits(ctx, "", []ServerCommit{{SHA: "ddd", UserULID: "A"}})
	var nilRecorder *Recorder
	nilRecorder.RecordServerCommits(ctx, "repo-1", []ServerCommit{{SHA: "eee", UserULID: "A"}})

	rows, err := sqlDB.QueryContext(ctx, `SELECT repo_id, sha, user_ulid FROM server_commits`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var repo, sha, user string
		if err := rows.Scan(&repo, &sha, &user); err != nil {
			t.Fatal(err)
		}
		got[repo+"/"+sha] = user
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"repo-1/aaa": "A", "repo-1/bbb": "B", "repo-2/aaa": "B"}
	if !maps.Equal(got, want) {
		t.Errorf("server_commits = %v; want %v", got, want)
	}
}
