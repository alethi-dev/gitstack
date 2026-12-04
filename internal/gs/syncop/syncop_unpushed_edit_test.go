package syncop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// unpushedEditRepos holds one unpushedEditRepo template per branch name.
var unpushedEditRepos sync.Map // branch -> *gittest.Template[[3]string]

// unpushedEditRepo builds branch with three commits and returns the workdir,
// the three tips, and the pushed manifest R1 = {t1}, R2 = {t2, t3}. The
// clone's mirror ref records that manifest (the last one it pushed); the
// local manifest is left for the caller to write.
func unpushedEditRepo(t *testing.T, branch string) (wd string, tips [3]string, pushed *manifest.Manifest) {
	t.Helper()
	tmpl, _ := unpushedEditRepos.LoadOrStore(branch, gittest.NewTemplate(func(t *testing.T, wd string) (tips [3]string) {
		buildRealRepo(t, wd, branch)
		for i := range tips {
			tips[i] = newCommit(t, wd, strings.Repeat("y", i+2)+"\n")
		}
		return tips
	}))
	wd, tips = tmpl.(*gittest.Template[[3]string]).Copy(t)
	pushed = &manifest.Manifest{
		Branch:    branch,
		BranchTip: tips[2],
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: tips[0]},
			{ReviewID: "R2", TipSHA: tips[2]},
		},
	}
	blob, err := manifest.MarshalBlob(pushed)
	if err != nil {
		t.Fatal(err)
	}
	if err := repostate.UpdateManifestMirrorRef(context.Background(), wd, branch, blob); err != nil {
		t.Fatal(err)
	}
	return wd, tips, pushed
}

// A split the server never saw (`gs review split` whose push did not happen)
// is the whole difference between the clone and an unchanged server: sync
// keeps it, so the restack carries it and pushes it, instead of folding the
// new review's commits back into the old one.
func TestSync_KeepsUnpushedSplitWhenServerUnchanged(t *testing.T) {
	const branch = "feat"
	wd, tips, pushed := unpushedEditRepo(t, branch)
	split := saveLocal(t, wd, branch, tips[2],
		manifest.ManifestRow{ReviewID: "R1", TipSHA: tips[0]},
		manifest.ManifestRow{ReviewID: "R2", TipSHA: tips[1]},
		manifest.ManifestRow{ReviewID: "R9", TipSHA: tips[2]},
	)

	out, err := run(context.Background(), wd, fakeFetcherBM(serverBM(pushed)))
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !strings.Contains(out, "adds R9") || !strings.Contains(out, "keeping local manifest") || !strings.Contains(out, "next: gs push") {
		t.Fatalf("output should name the kept change and point at gs push; got %q", out)
	}
	got := mustLoadLocal(t, wd)
	if !slices.Equal(got.Reviews, split.Reviews) || got.BranchTip != split.BranchTip {
		t.Fatalf("local manifest = %v; want the split kept %v", got.Reviews, split.Reviews)
	}
	if mirror := repostate.LoadManifestMirror(context.Background(), wd, branch); mirror == nil || !slices.Equal(repostate.RowIDs(mirror), []string{"R1", "R2"}) {
		t.Fatalf("mirror ref must still record the server's manifest; got %+v", mirror)
	}
	if head := git(t, wd, "rev-parse", "refs/heads/"+branch); head != tips[2] {
		t.Fatalf("branch moved to %s", head)
	}
}

// The same for a fold, which the server sees half of: it closed the upper
// review, so its manifest lists only R1 at R1's old tip. Adopting that would
// reset the branch down to it and take R2's commits off the branch (they
// are recorded versions of R2, so the orphan guard lets them go).
func TestSync_KeepsUnpushedFoldWhenServerUnchanged(t *testing.T) {
	const branch = "feat"
	wd, tips, _ := unpushedEditRepo(t, branch)
	saveLocal(t, wd, branch, tips[2], manifest.ManifestRow{ReviewID: "R1", TipSHA: tips[2]})
	bm := &reviewclient.BranchManifest{
		Manifest: &manifest.Manifest{
			Branch:    branch,
			BranchTip: tips[0],
			Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tips[0]}},
		},
		Reviews: []reviewclient.ReviewSummary{
			{ReviewID: "R1", Status: "open", Patchsets: []reviewclient.Patchset{{Num: 1, TipSHA: tips[0], CommitSHAs: []string{tips[0]}}}},
			{ReviewID: "R2", Status: "abandoned", Patchsets: []reviewclient.Patchset{{Num: 1, TipSHA: tips[2], CommitSHAs: []string{tips[1], tips[2]}}}},
		},
	}
	recorded := func(context.Context) ([]reviewclient.ReviewSummary, error) { return bm.Reviews, nil }

	out, err := runWith(context.Background(), wd, fakeFetcherBM(bm), recorded, Opts{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !strings.Contains(out, "drops R2") || !strings.Contains(out, "keeping local manifest") {
		t.Fatalf("output should name the kept fold; got %q", out)
	}
	if got := mustLoadLocal(t, wd); !slices.Equal(repostate.RowIDs(got), []string{"R1"}) || got.BranchTip != tips[2] {
		t.Fatalf("local manifest = %v tip %s; want the fold kept [R1] at %s", got.Reviews, got.BranchTip, tips[2])
	}
	if head := git(t, wd, "rev-parse", "refs/heads/"+branch); head != tips[2] {
		t.Fatalf("branch reset to %s; the folded commits must stay on it (%s)", head, tips[2])
	}
}

// When the server's stack moved too (here R1 landed elsewhere), the local
// change cannot be carried over safely. Sync refuses, names the change, and
// changes nothing; it must not silently adopt the server's stack.
func TestSync_RefusesUnpushedSplitWhenServerMoved(t *testing.T) {
	const branch = "feat"
	wd, tips, _ := unpushedEditRepo(t, branch)
	split := saveLocal(t, wd, branch, tips[2],
		manifest.ManifestRow{ReviewID: "R1", TipSHA: tips[0]},
		manifest.ManifestRow{ReviewID: "R2", TipSHA: tips[1]},
		manifest.ManifestRow{ReviewID: "R9", TipSHA: tips[2]},
	)
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: tips[2],
		Reviews:   []manifest.ManifestRow{{ReviewID: "R2", TipSHA: tips[2]}},
	}

	_, err := run(context.Background(), wd, fakeFetcherBM(serverBM(server)))
	var rec *repostate.Recovery
	if !errors.As(err, &rec) {
		t.Fatalf("want a recovery refusal; got %v", err)
	}
	if !strings.Contains(rec.Msg, "adds R9") || !strings.Contains(rec.Next, "gs sync --discard-local-edits") {
		t.Fatalf("refusal should name the change and the way out; got %q / %q", rec.Msg, rec.Next)
	}
	got := mustLoadLocal(t, wd)
	if !slices.Equal(got.Reviews, split.Reviews) {
		t.Fatalf("refusal changed the local manifest: %v", got.Reviews)
	}
}

// --discard-local-edits adopts the server's stack and says what it dropped,
// including the review the server still holds open with no commits.
func TestSync_DiscardLocalEditsAdoptsServer(t *testing.T) {
	const branch = "feat"
	wd, tips, _ := unpushedEditRepo(t, branch)
	saveLocal(t, wd, branch, tips[2],
		manifest.ManifestRow{ReviewID: "R1", TipSHA: tips[0]},
		manifest.ManifestRow{ReviewID: "R2", TipSHA: tips[1]},
		manifest.ManifestRow{ReviewID: "R9", TipSHA: tips[2]},
	)
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: tips[2],
		Reviews:   []manifest.ManifestRow{{ReviewID: "R2", TipSHA: tips[2]}},
	}

	// Run names the dropped edit from the pre-sync state.
	edit := repostate.UnpushedStackEdit(context.Background(), wd, branch, mustLoadLocal(t, wd), serverBM(server), nil)
	note := editDiscardNote(edit, retireDroppedCarves(context.Background(), edit, server, nil, nil, nil))
	if !strings.Contains(note, "dropped") || !strings.Contains(note, "adds R9") || !strings.Contains(note, "gs review abandon R9") {
		t.Fatalf("note should say what was dropped and how to retire R9; got %q", note)
	}
	if _, err := runWith(context.Background(), wd, fakeFetcherBM(serverBM(server)), nil, Opts{DiscardLocalEdits: true}); err != nil {
		t.Fatalf("sync --discard-local-edits: %v", err)
	}
	if ids := repostate.RowIDs(mustLoadLocal(t, wd)); !slices.Equal(ids, []string{"R2"}) {
		t.Fatalf("local manifest = %v; want the server's [R2]", ids)
	}
}

// The review a dropped edit carved is abandoned when the server holds it
// open with no patchset (issue #302); one with a patchset, or one the
// server has in its stack, is left alone, and a failed abandon falls back
// to naming the way to retire it.
func TestRetireDroppedCarves(t *testing.T) {
	edit := repostate.StackEdit{Change: "adds R8, R9", Added: []string{"R8", "R9"}}
	server := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{{ReviewID: "R2"}}}
	list := func(r9 reviewclient.ReviewSummary) branchReviewsFunc {
		return func(context.Context) ([]reviewclient.ReviewSummary, error) {
			return []reviewclient.ReviewSummary{
				{ReviewID: "R2", Status: "open", Patchsets: []reviewclient.Patchset{{Num: 1}}},
				{ReviewID: "R8", Status: "open", Patchsets: []reviewclient.Patchset{{Num: 1}}},
				r9,
			}, nil
		}
	}
	var abandoned []string
	ok := func(_ context.Context, id, _ string) error { abandoned = append(abandoned, id); return nil }

	lines := retireDroppedCarves(context.Background(), edit, server, nil, list(reviewclient.ReviewSummary{ReviewID: "R9", Status: "open"}), ok)
	if !slices.Equal(abandoned, []string{"R9"}) || len(lines) != 1 || !strings.Contains(lines[0], "abandoned R9") {
		t.Fatalf("abandoned %v, lines %q; want R9 alone abandoned", abandoned, lines)
	}

	abandoned = nil
	failing := func(context.Context, string, string) error { return errors.New("forbidden") }
	lines = retireDroppedCarves(context.Background(), edit, server, nil, list(reviewclient.ReviewSummary{ReviewID: "R9", Status: "open"}), failing)
	if len(lines) != 1 || !strings.Contains(lines[0], "gs review abandon R9") {
		t.Fatalf("failed abandon lines = %q; want the hint for R9", lines)
	}

	lines = retireDroppedCarves(context.Background(), edit, server, nil, list(reviewclient.ReviewSummary{ReviewID: "R9", Status: "abandoned"}), ok)
	if len(abandoned) != 0 || len(lines) != 0 {
		t.Fatalf("a closed R9: abandoned %v, lines %q; want nothing", abandoned, lines)
	}

	// The sync kept the local stack (a heal): R9 is still the clone's, for
	// its next push.
	kept := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{{ReviewID: "R2"}, {ReviewID: "R9"}}}
	lines = retireDroppedCarves(context.Background(), edit, server, kept, list(reviewclient.ReviewSummary{ReviewID: "R9", Status: "open"}), ok)
	if len(abandoned) != 0 || len(lines) != 0 {
		t.Fatalf("a kept R9: abandoned %v, lines %q; want nothing", abandoned, lines)
	}
}

// A server-side rebase that flagged a review needs_rebase is a server move
// too: the conflict path must not overwrite an unpushed split either.
func TestSync_NeedsRebaseRefusesOverUnpushedSplit(t *testing.T) {
	const branch = "feat"
	wd, tips, pushed := unpushedEditRepo(t, branch)
	split := saveLocal(t, wd, branch, tips[2],
		manifest.ManifestRow{ReviewID: "R1", TipSHA: tips[0]},
		manifest.ManifestRow{ReviewID: "R2", TipSHA: tips[1]},
		manifest.ManifestRow{ReviewID: "R9", TipSHA: tips[2]},
	)
	bm := serverBM(pushed)
	bm.Manifest = &manifest.Manifest{Branch: branch, BranchTip: tips[2], Reviews: slices.Clone(pushed.Reviews), Fixes: manifest.Refs{"#5"}}
	bm.Reviews[1].NeedsRebase = true

	if _, err := run(context.Background(), wd, fakeFetcherBM(bm)); err == nil || !strings.Contains(err.Error(), "adds R9") {
		t.Fatalf("want a refusal naming the split; got %v", err)
	}
	if got := mustLoadLocal(t, wd); !slices.Equal(got.Reviews, split.Reviews) {
		t.Fatalf("needs_rebase path changed the local manifest: %v", got.Reviews)
	}
}

// An abandon the server already applied leaves the local and server stacks
// with the same rows: nothing is pending, so sync adopts the server's
// manifest as before.
func TestSync_AdoptsServerWhenItHasTheLocalRows(t *testing.T) {
	const branch = "feat"
	wd, tips, _ := unpushedEditRepo(t, branch)
	// gs review abandon R2 (the top) dropped its row and moved the branch
	// down, here and on the server.
	git(t, wd, "reset", "-q", "--hard", tips[0])
	saveLocal(t, wd, branch, tips[0], manifest.ManifestRow{ReviewID: "R1", TipSHA: tips[0]})
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: tips[0],
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tips[0]}},
	}
	if _, err := run(context.Background(), wd, fakeFetcherBM(serverBM(server))); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got := mustLoadLocal(t, wd); len(got.Fixes) != 0 {
		t.Fatalf("local manifest fixes = %v; want the server's manifest adopted", got.Fixes)
	}
}

// A local manifest missing a review the server still holds open was not
// made by a gs verb (they close a review on the server before dropping its
// row): it is a lost row, and sync restores the server's rows (issue #301's
// way out).
func TestSync_RestoresRowDroppedWhileStillOpen(t *testing.T) {
	const branch = "feat"
	wd, tips, pushed := unpushedEditRepo(t, branch)
	saveLocal(t, wd, branch, tips[2], manifest.ManifestRow{ReviewID: "R2", TipSHA: tips[2]})

	if _, err := run(context.Background(), wd, fakeFetcherBM(serverBM(pushed))); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if ids := repostate.RowIDs(mustLoadLocal(t, wd)); !slices.Equal(ids, []string{"R1", "R2"}) {
		t.Fatalf("local manifest = %v; want the server's rows restored [R1 R2]", ids)
	}
}
