package reviewdb

import (
	"context"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
)

// ReviewActivity counts, across repos, the reviews created since the
// cutoff and those landed since it, whenever they were created.
func TestReviewActivity(t *testing.T) {
	db := testDB(t)
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	day := 24 * time.Hour
	plant := func(repo, id, status, created, landed string) {
		t.Helper()
		body := `{"review_id":"` + id + `","status":"` + status + `","branch_name":"b","patchsets":[],"created_at":"` + created + `"`
		if landed != "" {
			body += `,"landed_at":"` + landed + `"`
		}
		plantRecord(t, db, repo, id, []byte(body+"}"))
	}
	a, b := ulid.Make().String(), ulid.Make().String()
	plant(a, "R1", "open", at(day), "")              // created
	plant(a, "R2", "landed", at(2*day), at(day))     // created and landed
	plant(a, "R3", "landed", at(30*day), at(3*day))  // landed, created long ago
	plant(b, "R1", "landed", at(30*day), at(20*day)) // neither
	plant(b, "R2", "abandoned", at(6*day), "")       // created
	got, err := db.ReviewActivity(context.Background(), now.Add(-7*day))
	if err != nil {
		t.Fatal(err)
	}
	if want := (ReviewActivity{Created: 3, Landed: 2}); got != want {
		t.Errorf("ReviewActivity = %+v, want %+v", got, want)
	}
}
