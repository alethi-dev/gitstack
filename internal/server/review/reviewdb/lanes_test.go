package reviewdb

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
)

// LaneRepos are the repos where a user's lane has a review they would
// still look for: open, or landed since the cutoff. Abandoned ones, old
// lands, other users' lanes and owner branches are left out.
func TestLaneRepos(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	eve, mallory := ulid.Make().String(), ulid.Make().String()
	now := time.Now().UTC()
	repo := func(branch, status, landedAt string) string {
		t.Helper()
		id := ulid.Make().String()
		body := `{"review_id":"R1","status":"` + status + `","branch_name":"` + branch + `","patchsets":[]`
		if landedAt != "" {
			body += `,"landed_at":"` + landedAt + `"`
		}
		plantRecord(t, db, id, "R1", []byte(body+"}"))
		return id
	}
	open := repo("@"+eve+"/fix", "open", "")
	recent := repo("@"+eve+"/docs", "landed", now.Add(-10*24*time.Hour).Format(time.RFC3339))
	repo("@"+eve+"/old", "landed", now.Add(-40*24*time.Hour).Format(time.RFC3339))
	repo("@"+eve+"/gone", "abandoned", "")
	repo("@"+mallory+"/fix", "open", "")
	repo("fix", "open", "")

	got, err := db.LaneRepos(ctx, eve, now.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{open, recent}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("LaneRepos = %v; want %v (the open lane and the recent land)", got, want)
	}
}
