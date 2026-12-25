package local

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestReviewAuditDrift: the audit reports each way the records and git can
// fall out of step, as drift, and the prune leaves drift alone.
func TestReviewAuditDrift(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	audit := func() *store.AuditReport {
		t.Helper()
		rep, err := s.Repair(ctx, gitserver.RepairRequest{Repo: fixtureRepo, Kind: gitserver.RepairAudit})
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Audit.Invalid) != 0 || len(rep.Audit.ForeignRefs) != 0 {
			t.Errorf("invalid %+v, foreign %v; want none", rep.Audit.Invalid, rep.Audit.ForeignRefs)
		}
		return rep.Audit
	}
	drift := func(rep *store.AuditReport) string {
		var lines []string
		for _, f := range rep.Drift {
			lines = append(lines, fmt.Sprintf("%s %s %s %d", f.Kind, f.Branch, f.ReviewID, f.Patchset))
		}
		return strings.Join(lines, "\n")
	}

	// The fixture is as its pushes would have left it (reviewfixture pins
	// every patchset and records every manifest it writes): no drift.
	if rep := audit(); len(rep.Drift) != 0 || rep.HasFindings() || rep.Walked != 5 {
		t.Fatalf("the fixture as built: %+v; want no findings", rep)
	}

	// Healthy states that read as drift without care, and one stray. A
	// carve waiting for its first push is an open review with no patchset,
	// which no manifest lists yet: on stack, and on a new branch with no
	// manifest at all. The stray (a create that died between its
	// record and its manifest) is an open review with a patchset that the
	// manifest of stack does not list; it is reported, but nothing in it
	// is data at risk.
	stray, _, err := storetest.LoadReview(ctx, fx.Bare, "R2")
	if err != nil {
		t.Fatal(err)
	}
	stray.ReviewID, stray.PositionInStack, stray.Title = "R6", 3, "stray"
	if _, err := storetest.SaveReview(ctx, fx.Bare, stray, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.WritePatchsetPin(ctx, fx.Bare, "R6", 1, stray.Patchsets[0].TipSHA); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, fx.Bare, "update-ref", "refs/heads/fresh", fx.Commits["main"])
	sendToCore(t, fx.Bare, "refs/gitstack/reviews/R6/patchsets/1", "refs/heads/fresh")
	for id, branch := range map[string]string{"R7": "stack", "R8": "fresh"} {
		carved := *stray
		carved.ReviewID, carved.BranchName, carved.Title, carved.Patchsets = id, branch, "carved, not pushed", nil
		if _, err := storetest.SaveReview(ctx, fx.Bare, &carved, ""); err != nil {
			t.Fatal(err)
		}
	}
	rep := audit()
	want := "manifest stack R6 0"
	if got := drift(rep); got != want || rep.DriftAtRisk() {
		t.Errorf("drift with a stray and two carves not yet pushed (at risk %v):\n%s\nwant:\n%s", rep.DriftAtRisk(), got, want)
	}

	// A patchset's pin is gone.
	onCore(t).Git(t, repoIDOf(fx.Bare), nil, "update-ref", "-d", "refs/gitstack/reviews/R2/patchsets/1")
	// Pins with no record: R40's names nothing; R41's is a review the owed
	// manifest of landed-top lists, whose catch-up writes its record.
	gittest.Git(t, fx.Bare, "update-ref", "refs/gitstack/reviews/R40/patchsets/1", fx.Commits["c0"])
	gittest.Git(t, fx.Bare, "update-ref", "refs/gitstack/reviews/R41/patchsets/1", fx.Commits["c5"])
	sendToCore(t, fx.Bare, "refs/gitstack/reviews/R40/patchsets/1", "refs/gitstack/reviews/R41/patchsets/1")
	// stack's manifest lists a review nobody has a record of, and is
	// recorded; solo's lists R3 at a tip its records never had, and is
	// recorded; landed-top's moved and is not recorded.
	writeTestManifest(t, fx.Bare, &manifest.Manifest{Branch: "stack", BranchTip: fx.Commits["c3"], Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: fx.Commits["c1"]}, {ReviewID: "R2", TipSHA: fx.Commits["c2"]}, {ReviewID: "R50", TipSHA: fx.Commits["c3"]},
	}})
	storetest.RecordManifest(t, fx.Bare, "stack")
	writeTestManifest(t, fx.Bare, &manifest.Manifest{Branch: "solo", BranchTip: fx.Commits["c3"], Reviews: []manifest.ManifestRow{{ReviewID: "R3", TipSHA: fx.Commits["c3"]}}})
	storetest.RecordManifest(t, fx.Bare, "solo")
	writeTestManifest(t, fx.Bare, &manifest.Manifest{Branch: "landed-top", BranchTip: fx.Commits["c5"],
		Reviews: []manifest.ManifestRow{{ReviewID: "R4", TipSHA: fx.Commits["c5"]}, {ReviewID: "R41", TipSHA: fx.Commits["c5"]}}})
	sendToCore(t, fx.Bare, "refs/gitstack/branches/stack/manifest", "refs/gitstack/branches/solo/manifest", "refs/gitstack/branches/landed-top/manifest")

	rep = audit()
	want = strings.Join([]string{
		"catch_up landed-top  0",
		"counter  R50 0",
		"manifest solo R3 0",
		"manifest stack R50 0",
		"manifest stack R6 0",
		"orphan_pin  R40 1",
		"unpinned  R2 1",
	}, "\n")
	if got := drift(rep); got != want || !rep.DriftAtRisk() {
		t.Errorf("drift (at risk %v):\n%s\nwant:\n%s", rep.DriftAtRisk(), got, want)
	}
	for _, f := range rep.Drift {
		if f.Error == "" || strings.Contains(f.Error, "—") {
			t.Errorf("finding %+v: want a plain sentence", f)
		}
	}

	// The prune acts on none of it.
	prune, err := s.Repair(ctx, gitserver.RepairRequest{Repo: fixtureRepo, Kind: gitserver.RepairPruneInvalid})
	if err != nil {
		t.Fatal(err)
	}
	if prune.Changed || len(prune.Prune.Findings) != 0 || len(prune.Prune.Refs) != 0 || len(prune.Prune.Rows) != 0 || len(prune.Prune.Records) != 0 {
		t.Errorf("prune = %+v; want nothing to do", prune.Prune)
	}
	if again := audit(); drift(again) != want {
		t.Errorf("drift after the prune:\n%s\nwant:\n%s", drift(again), want)
	}
}

// writeTestManifest points m's branch's manifest ref at m.
func writeTestManifest(t *testing.T, bare string, m *manifest.Manifest) {
	t.Helper()
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := refs.HashObject(context.Background(), bare, body)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := refs.ManifestRef(m.Branch)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, bare, "update-ref", ref, blob)
}

// TestPruneInvalidDeletesPinsPastTheDeleteCap: the prune deletes every pin
// of an invalid review in one update-ref, all or nothing, under the lease;
// more pins than the commit step's cap (repocache.DefaultDeleteCap) still
// go, because the prune declares a bulk delete.
func TestPruneInvalidDeletesPinsPastTheDeleteCap(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	bad, _, err := storetest.LoadReview(ctx, fx.Bare, "R2")
	if err != nil {
		t.Fatal(err)
	}
	bad.ReviewID, bad.Patchsets[0].BaseSHA = "R9", "--exec=true"
	body, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	reviewdbtest.PlantRecord(t, fx.Bare, "R9", body)
	const pins = 60
	var pinRefs []string
	for n := 1; n <= pins; n++ {
		ref := fmt.Sprintf("refs/gitstack/reviews/R9/patchsets/%d", n)
		gittest.Git(t, fx.Bare, "update-ref", ref, fx.Commits["c1"])
		pinRefs = append(pinRefs, ref)
	}
	sendToCore(t, fx.Bare, pinRefs...)

	rep, err := s.Repair(ctx, gitserver.RepairRequest{Repo: fixtureRepo, Kind: gitserver.RepairPruneInvalid})
	if err != nil {
		t.Fatalf("prune of %d pins: %v", pins, err)
	}
	if !rep.Changed || len(rep.Prune.Refs) != pins || strings.Join(rep.Prune.Records, ",") != "R9" {
		t.Fatalf("prune = %+v; want R9 and its %d pins", rep.Prune, pins)
	}
	if left := gittest.Git(t, coreDir(t, fx.Bare), "for-each-ref", "refs/gitstack/reviews/R9/"); left != "" {
		t.Errorf("pins left after the prune:\n%s", left)
	}
}
