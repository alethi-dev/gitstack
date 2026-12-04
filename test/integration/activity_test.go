//go:build integration

package integration_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// activityTotals sums user's contribution chart rows for repoQual on the
// suite server, keyed by day.
type activityTotals struct {
	pushes, lands, approvals, stacks, deepStacks int
	days                                         map[string]bool
}

func suiteActivity(t *testing.T, userULID, repoQual string) activityTotals {
	t.Helper()
	sqlDB := openServerDB(t, suiteDataDir())
	ns, name, _ := strings.Cut(repoQual, "/")
	rows, err := sqlDB.Query(`
		SELECT a.day, a.pushes, a.lands, a.approvals, a.stacks, a.deep_stacks
		FROM user_activity_days AS a JOIN repos AS r ON r.id = a.repo_id
		WHERE a.user_ulid = $1 AND r.namespace = $2 AND r.name = $3`, userULID, ns, name)
	if err != nil {
		t.Fatalf("read activity: %v", err)
	}
	defer rows.Close()
	out := activityTotals{days: map[string]bool{}}
	for rows.Next() {
		var day string
		var p, l, a, s, d int
		if err := rows.Scan(&day, &p, &l, &a, &s, &d); err != nil {
			t.Fatal(err)
		}
		out.days[day] = true
		out.pushes += p
		out.lands += l
		out.approvals += a
		out.stacks += s
		out.deepStacks += d
	}
	return out
}

// The contribution chart's live writes: a push counts once for the
// pusher, a land credits the reviews' author (not the lander) with one
// stack, deep at six reviews, an LGTM counts for the approver, and the
// server's own restack of the review above the land counts for nobody.
// Each lands on the user's local day (alice has no zone, so UTC).
func TestActivityRecordsPushLandAndApproval(t *testing.T) {
	s := NewScenario(t)
	repo, clone := s.Repo(), s.Clone()
	before := time.Now().UTC().Format(time.DateOnly)
	buildNReviewStack(t, clone, 7)
	ids := make([]string, 0, 7)
	for _, row := range loadManifest(t, clone).Reviews {
		ids = append(ids, row.ReviewID)
	}
	if len(ids) != 7 {
		t.Fatalf("manifest reviews = %v; want 7", ids)
	}

	// One more push of alice's: exactly one more on her chart.
	p0 := suiteActivity(t, aliceULID, repo).pushes
	if p0 == 0 {
		t.Fatalf("alice pushes after building the stack = 0; want her pushes counted")
	}
	commitNewFile(t, clone, "extra.txt", "extra\n", "extra commit")
	mustGS(t, clone, "push")
	if got := suiteActivity(t, aliceULID, repo).pushes; got != p0+1 {
		t.Fatalf("alice pushes after one more push = %d; want %d", got, p0+1)
	}

	// Bob approves the bottom review.
	lgtmAs(t, bobToken, repo, ids[0])
	if got := suiteActivity(t, bobULID, repo); got.approvals != 1 || got.pushes != 0 {
		t.Fatalf("bob after one LGTM = %+v; want 1 approval and no pushes", got)
	}

	// Carol, an owner of the repo, lands the bottom six of alice's reviews;
	// the server restacks the seventh onto the new main.
	grantCollab(t, repo, carolULID, "owner")
	ps0 := len(serverPatchsets(t, repo, ids[6]))
	apiPost(t, carolToken, repoBase(repo)+"/reviews/"+ids[5]+"/land", map[string]any{}, nil)
	if got := len(serverPatchsets(t, repo, ids[6])); got <= ps0 {
		t.Fatalf("%s patchsets after the land = %d; want the server's restack patchset (was %d)", ids[6], got, ps0)
	}
	// The land's bookkeeping runs after the response, so wait for it.
	var alice activityTotals
	waitForLands(t, aliceULID, repo, 6, &alice)
	if alice.lands != 6 || alice.stacks != 1 || alice.deepStacks != 1 {
		t.Errorf("alice after the land = %+v; want 6 lands, 1 stack, 1 deep stack", alice)
	}
	if alice.pushes != p0+1 {
		t.Errorf("alice pushes after the land = %d; want %d (the server's restack is not her push)", alice.pushes, p0+1)
	}
	if carol := suiteActivity(t, carolULID, repo); carol.lands != 0 || carol.stacks != 0 {
		t.Errorf("carol after landing alice's reviews = %+v; want no lands credited to the lander", carol)
	}

	// Another land, of the last review, is a second (shallow) stack.
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/"+ids[6]+"/land", map[string]any{}, nil)
	waitForLands(t, aliceULID, repo, 7, &alice)
	if alice.lands != 7 || alice.stacks != 2 || alice.deepStacks != 1 {
		t.Errorf("alice after the second land = %+v; want 7 lands, 2 stacks, 1 deep stack", alice)
	}

	after := time.Now().UTC().Format(time.DateOnly)
	for day := range alice.days {
		if day != before && day != after {
			t.Errorf("alice has a row on %s; want only today in UTC (%s or %s)", day, before, after)
		}
	}
}

// waitForLands polls userULID's activity in repoQual until it counts at
// least want lands, and leaves the last reading in got. A land writes its
// activity after it responds, so a read right after the land can miss it.
func waitForLands(t *testing.T, userULID, repoQual string, want int, got *activityTotals) {
	t.Helper()
	waitForCondition(t, 10*time.Second, fmt.Sprintf("%d lands on the activity chart", want), func() bool {
		*got = suiteActivity(t, userULID, repoQual)
		return got.lands >= want
	})
}
