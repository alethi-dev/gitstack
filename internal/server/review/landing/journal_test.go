package landing

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestJournalRecordsUppersAtLand pins that a land records the open reviews
// above the landed batch on each landed review (the stack-fixes autoclose
// reads them once the landed rows leave the manifest), and that the journal
// carries them through its JSON form so a crash-recovered replay records the
// same set.
func TestJournalRecordsUppersAtLand(t *testing.T) {
	plan := &Plan{
		Landing:  []*store.Review{{ReviewID: "R1"}},
		Uppers:   []*store.Review{{ReviewID: "R2"}, {ReviewID: "R3"}},
		Versions: map[string]string{},
	}
	j := BuildJournal("01JOURNAL", plan, "newmain", []LandedRec{{ReviewID: "R1", CommitSHA: "abc"}}, nil, nil)
	if want := []string{"R2", "R3"}; !slices.Equal(j.Uppers, want) {
		t.Fatalf("journal uppers = %v, want %v", j.Uppers, want)
	}

	body, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	var replayed Journal
	if err := json.Unmarshal(body, &replayed); err != nil {
		t.Fatal(err)
	}
	cur := &store.Review{ReviewID: "R1", Status: store.StatusOpen}
	applyRecord(cur, &replayed, replayed.Records[0], "2026-09-26T00:00:00Z")
	if cur.Status != store.StatusLanded || !slices.Equal(cur.UppersAtLand, []string{"R2", "R3"}) {
		t.Fatalf("landed record: status %q uppers %v", cur.Status, cur.UppersAtLand)
	}
	// The record owns its copy: mutating the journal must not alias into it.
	replayed.Uppers[0] = "RX"
	if cur.UppersAtLand[0] != "R2" {
		t.Errorf("UppersAtLand aliases the journal slice: %v", cur.UppersAtLand)
	}
}

// TestJournalWithoutUppersRecordsNothing pins that replaying a journal written
// before the uppers field existed leaves UppersAtLand empty.
func TestJournalWithoutUppersRecordsNothing(t *testing.T) {
	old := `{"ulid":"01OLD","base_branch":"main","base_snapshot":"base","new_main":"newmain",` +
		`"records":[{"review_id":"R1","action":"landed","landed_commit":"abc"}]}`
	var j Journal
	if err := json.Unmarshal([]byte(old), &j); err != nil {
		t.Fatal(err)
	}
	cur := &store.Review{ReviewID: "R1", Status: store.StatusOpen}
	applyRecord(cur, &j, j.Records[0], "2026-09-26T00:00:00Z")
	if cur.Status != store.StatusLanded || cur.LandedCommitSHA != "abc" {
		t.Fatalf("landed record: status %q commit %q", cur.Status, cur.LandedCommitSHA)
	}
	if len(cur.UppersAtLand) != 0 {
		t.Errorf("old journal recorded uppers %v, want none", cur.UppersAtLand)
	}
}

// TestJournalRecordsLandedChecks pins that the checks a policy.star land
// was held to (Plan.Checks) reach every landed review through the journal's
// JSON, and that a land with none writes no key (a policy.toml land's
// journal and records are as before).
func TestJournalRecordsLandedChecks(t *testing.T) {
	plan := &Plan{Landing: []*store.Review{{ReviewID: "R1"}, {ReviewID: "R2"}}, Versions: map[string]string{}, Checks: []string{"test", "lint"}}
	j := BuildJournal("01JOURNAL", plan, "newmain", []LandedRec{{ReviewID: "R1", CommitSHA: "a"}, {ReviewID: "R2", CommitSHA: "b"}}, nil, nil)
	body, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	var replayed Journal
	if err := json.Unmarshal(body, &replayed); err != nil {
		t.Fatal(err)
	}
	for _, rec := range replayed.Records {
		cur := &store.Review{ReviewID: rec.ReviewID, Status: store.StatusOpen}
		applyRecord(cur, &replayed, rec, "2026-12-04T00:00:00Z")
		if !slices.Equal(cur.LandedChecks, []string{"test", "lint"}) {
			t.Errorf("%s LandedChecks = %v", rec.ReviewID, cur.LandedChecks)
		}
	}

	plan.Checks = nil
	body, err = json.Marshal(BuildJournal("01JOURNAL", plan, "newmain", []LandedRec{{ReviewID: "R1", CommitSHA: "a"}}, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `"checks"`) {
		t.Errorf("a land with no checks wrote them: %s", body)
	}
	cur := &store.Review{ReviewID: "R1", Status: store.StatusOpen}
	applyRecord(cur, &Journal{}, journalRec{ReviewID: "R1", Action: "landed"}, "2026-12-04T00:00:00Z")
	if rec, _ := json.Marshal(cur); cur.LandedChecks != nil || strings.Contains(string(rec), "landed_checks") {
		t.Errorf("a land with no checks recorded %v", cur.LandedChecks)
	}
}
