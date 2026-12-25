package syncop

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// listing returns a branch-reviews lister reporting each id's status.
func listing(statuses map[string]string) branchReviewsFunc {
	return func(context.Context) ([]reviewclient.ReviewSummary, error) {
		var out []reviewclient.ReviewSummary
		for id, s := range statuses {
			out = append(out, reviewclient.ReviewSummary{ReviewID: id, Status: s})
		}
		return out, nil
	}
}

// A local manifest the server never saw whose reviews all landed is not an
// unpushed carve: pushing it is refused ("review R1 is landed"), and the
// refusal points back at gs sync. Sync clears it like a mirrored one.
func TestSync_UnmirroredLandedManifestIsCleared(t *testing.T) {
	wd, squashed, _ := setupLandedStackRepo(t)
	repostate.ClearManifestMirrorRef(context.Background(), wd, "add-auth")

	out, err := runWith(context.Background(), wd, emptyManifestFetcher, listing(map[string]string{"R1": "landed"}), Opts{})
	if err != nil {
		t.Fatalf("runWith: %v", err)
	}
	if strings.Contains(out, "next: gs push") || !strings.Contains(out, "cleared local manifest") {
		t.Fatalf("want the landed manifest cleared, not kept for a push; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/add-auth"); tip != squashed {
		t.Fatalf("want add-auth reset to %s; got %s", squashed, tip)
	}

	// Without the server's answer the manifest may be the only copy of a
	// carve, so it is kept.
	wd, _, _ = setupLandedStackRepo(t)
	repostate.ClearManifestMirrorRef(context.Background(), wd, "add-auth")
	out, err = runWith(context.Background(), wd, emptyManifestFetcher, nil, Opts{})
	if err != nil {
		t.Fatalf("runWith: %v", err)
	}
	if !strings.Contains(out, "keeping local manifest") {
		t.Fatalf("want the unmirrored manifest kept without a review list; got %q", out)
	}
}

// A pending force does not make a stack with a landed review "ahead of the
// server": the push it points at is refused. Sync must refuse instead of
// healing, so gs sync and gs push stop pointing at each other.
func TestSync_HealDeclinesLandedRows(t *testing.T) {
	branch := "add-auth"
	wd, first := initRealRepo(t, branch)
	gittest.Git(t, wd, "checkout", "-q", "-b", "server-side")
	serverTip := newCommit(t, wd, "r2 as the server rebased it\n")
	gittest.Git(t, wd, "checkout", "-q", branch)
	r1 := newCommit(t, wd, "r1\n")
	r2 := newCommit(t, wd, "r2 amended locally\n")
	if first == r1 {
		t.Fatal("setup: no new commit")
	}
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch: branch, BranchTip: r2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r1}, {ReviewID: "R2", TipSHA: r2}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := manifest.AddPendingForce(wd, branch); err != nil {
		t.Fatal(err)
	}
	bm := &reviewclient.BranchManifest{
		Manifest: &manifest.Manifest{
			Branch: branch, BranchTip: serverTip,
			Reviews: []manifest.ManifestRow{{ReviewID: "R2", TipSHA: serverTip}},
		},
		Reviews: []reviewclient.ReviewSummary{{ReviewID: "R2", Status: "open", Patchsets: []reviewclient.Patchset{{Num: 2, TipSHA: serverTip}}}},
	}

	out, err := runWith(context.Background(), wd, fakeFetcherBM(bm), listing(map[string]string{"R1": "landed", "R2": "open"}), Opts{})
	if err == nil {
		t.Fatalf("want a refusal, not a heal; got %q", out)
	}
	if strings.Contains(out, "ahead of the server") {
		t.Fatalf("healed a stack whose R1 landed; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); tip != r2 {
		t.Fatalf("branch must be untouched on refusal: want %s, got %s", r2, tip)
	}
}

// detectLandedRows takes only a landed bottom prefix with live reviews above
// it, and leaves every other shape to the ordinary reconcile.
func TestDetectLandedRowsShapes(t *testing.T) {
	branch := "add-auth"
	wd, _ := initRealRepo(t, branch)
	r1 := newCommit(t, wd, "r1\n")
	r2 := newCommit(t, wd, "r2\n")
	r3 := newCommit(t, wd, "r3\n")
	m := &manifest.Manifest{
		Branch: branch, BranchTip: r3,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r1}, {ReviewID: "R2", TipSHA: r2}, {ReviewID: "R3", TipSHA: r3}},
	}
	server := func(ids ...string) *reviewclient.BranchManifest {
		sm := &manifest.Manifest{Branch: branch}
		for _, id := range ids {
			sm.Reviews = append(sm.Reviews, manifest.ManifestRow{ReviewID: id})
		}
		return &reviewclient.BranchManifest{Manifest: sm}
	}
	summaries := func(statuses ...string) []reviewclient.ReviewSummary {
		var out []reviewclient.ReviewSummary
		for i, s := range statuses {
			if s != "" {
				out = append(out, reviewclient.ReviewSummary{ReviewID: m.Reviews[i].ReviewID, Status: s})
			}
		}
		return out
	}
	cases := []struct {
		name   string
		bm     *reviewclient.BranchManifest
		list   []reviewclient.ReviewSummary
		wantK  int
		wantOK bool
	}{
		{"whole stack landed, server keeps none", &reviewclient.BranchManifest{}, summaries("landed", "landed", ""), 2, true},
		{"partial land", server("R3"), summaries("landed", "open", "open"), 1, true},
		{"nothing landed", server("R1", "R2", "R3"), summaries("open", "open", "open"), 0, false},
		{"every row landed", &reviewclient.BranchManifest{}, summaries("landed", "landed", "landed"), 0, false},
		{"landed row above an open one", server("R1"), summaries("open", "landed", "open"), 0, false},
		{"abandoned row above the landed ones", server("R3"), summaries("landed", "abandoned", "open"), 0, false},
		{"server row this clone never saw", server("R3", "R9"), summaries("landed", "open", "open"), 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lr, ok := detectLandedRows(context.Background(), wd, branch, m, tc.bm, tc.list)
			if ok != tc.wantOK || (ok && lr.k != tc.wantK) {
				t.Fatalf("detectLandedRows = (k=%d, %v); want (k=%d, %v)", lr.k, ok, tc.wantK, tc.wantOK)
			}
			if ok && lr.tip != m.Reviews[lr.k-1].TipSHA {
				t.Fatalf("tip = %s; want row %d's tip", lr.tip, lr.k-1)
			}
		})
	}
}

// The server's restack covers the clone only when the server keeps exactly
// the reviews above the landed ones and every local tip is a version of
// its review the server recorded: an amend, a new carve or an uncovered
// commit is local work the replay must still push.
func TestServerRestackCoversShapes(t *testing.T) {
	m := &manifest.Manifest{
		BranchTip: "c3",
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: "c1"}, {ReviewID: "R2", TipSHA: "c2"}, {ReviewID: "R3", TipSHA: "c3"}},
	}
	server := func(ids ...string) *reviewclient.BranchManifest {
		sm := &manifest.Manifest{}
		for _, id := range ids {
			sm.Reviews = append(sm.Reviews, manifest.ManifestRow{ReviewID: id, TipSHA: "new-" + id})
		}
		return &reviewclient.BranchManifest{Manifest: sm}
	}
	recorded := func(tips map[string][]string) []reviewclient.ReviewSummary {
		var out []reviewclient.ReviewSummary
		for _, id := range []string{"R1", "R2", "R3"} {
			s := reviewclient.ReviewSummary{ReviewID: id}
			for i, tip := range tips[id] {
				s.Patchsets = append(s.Patchsets, reviewclient.Patchset{Num: i + 1, TipSHA: tip})
			}
			out = append(out, s)
		}
		return out
	}
	pushed := recorded(map[string][]string{"R1": {"c1"}, "R2": {"c2", "new-R2"}, "R3": {"c3", "new-R3"}})
	uncovered := *m
	uncovered.BranchTip = "c4"
	for _, tc := range []struct {
		name string
		m    *manifest.Manifest
		bm   *reviewclient.BranchManifest
		list []reviewclient.ReviewSummary
		want bool
	}{
		{"nothing local", m, server("R2", "R3"), pushed, true},
		{"unpushed amend", m, server("R2", "R3"), recorded(map[string][]string{"R2": {"c0", "new-R2"}, "R3": {"c3", "new-R3"}}), false},
		{"new local review", m, server("R2"), pushed, false},
		{"uncovered commit on top", &uncovered, server("R2", "R3"), pushed, false},
		{"server reordered", m, server("R3", "R2"), pushed, false},
		{"no server manifest", m, &reviewclient.BranchManifest{}, pushed, false},
	} {
		if got := serverRestackCovers(tc.m, 1, tc.bm, tc.list); got != tc.want {
			t.Errorf("%s: serverRestackCovers = %v; want %v", tc.name, got, tc.want)
		}
	}
}
