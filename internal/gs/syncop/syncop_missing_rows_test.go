package syncop

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// missingRowsRepos holds one missingRowsRepo template per branch name.
var missingRowsRepos sync.Map // branch -> *gittest.Template[[4]string]

// missingRowsRepo builds branch with three pushed review tips (the server's
// R1..R3) and one more commit carved as R4 in a checkout that never held the
// server's rows. It returns the workdir, the four tips, and the server's
// manifest. The local manifest is left for the caller to write.
func missingRowsRepo(t *testing.T, branch string) (wd string, tips [4]string, server *manifest.Manifest) {
	t.Helper()
	tmpl, _ := missingRowsRepos.LoadOrStore(branch, gittest.NewTemplate(func(t *testing.T, wd string) (tips [4]string) {
		buildRealRepo(t, wd, branch)
		for i := range tips {
			tips[i] = newCommit(t, wd, strings.Repeat("x", i+2)+"\n")
		}
		return tips
	}))
	wd, tips = tmpl.(*gittest.Template[[4]string]).Copy(t)
	server = &manifest.Manifest{
		Branch:    branch,
		BranchTip: tips[2],
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: tips[0]},
			{ReviewID: "R2", TipSHA: tips[1]},
			{ReviewID: "R3", TipSHA: tips[2]},
		},
		Fixes: manifest.Refs{"#301"},
	}
	return wd, tips, server
}

func saveLocal(t *testing.T, wd, branch, tip string, rows ...manifest.ManifestRow) *manifest.Manifest {
	t.Helper()
	m := &manifest.Manifest{Branch: branch, BranchTip: tip, Reviews: rows, Fixes: manifest.Refs{"I77"}}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "leaves out open review(s)"}); err != nil {
		t.Fatal(err)
	}
	return mustLoadLocal(t, wd)
}

func reviewsWithStatus(status map[string]string) branchReviewsFunc {
	var list []reviewclient.ReviewSummary
	for id, st := range status {
		list = append(list, reviewclient.ReviewSummary{ReviewID: id, Status: st})
	}
	return func(context.Context) ([]reviewclient.ReviewSummary, error) { return list, nil }
}

func openReviews(ids ...string) branchReviewsFunc {
	m := map[string]string{}
	for _, id := range ids {
		m[id] = "open"
	}
	return reviewsWithStatus(m)
}

func serverBM(server *manifest.Manifest) *reviewclient.BranchManifest {
	bm := &reviewclient.BranchManifest{Manifest: server}
	for _, r := range server.Reviews {
		bm.Reviews = append(bm.Reviews, reviewclient.ReviewSummary{ReviewID: r.ReviewID, Status: "open", Patchsets: []reviewclient.Patchset{{Num: 1}}})
	}
	return bm
}

func TestSync_HealMissingServerRows(t *testing.T) {
	const branch = "feat"

	assertHealed := func(t *testing.T, wd string, out string, server *manifest.Manifest, head string, wantMsg string, wantRows []manifest.ManifestRow) {
		t.Helper()
		if out != wantMsg {
			t.Fatalf("output = %q; want %q", out, wantMsg)
		}
		if got := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); got != head {
			t.Fatalf("branch moved to %s; want it left at %s", got, head)
		}
		m := mustLoadLocal(t, wd)
		if m.BranchTip != head || !slices.Equal(m.Reviews, wantRows) {
			t.Fatalf("merged manifest = tip %s rows %v; want tip %s rows %v", m.BranchTip, m.Reviews, head, wantRows)
		}
		if !slices.Equal(m.Fixes, manifest.Refs{"#301", "I77"}) {
			t.Fatalf("fixes = %v; want the union [#301 I77]", m.Fixes)
		}
		blob, err := manifest.MarshalBlob(server)
		if err != nil {
			t.Fatal(err)
		}
		hash := exec.Command("git", "-C", wd, "hash-object", "--stdin")
		hash.Stdin = strings.NewReader(string(blob))
		want, err := hash.Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := gittest.Git(t, wd, "rev-parse", "refs/gitstack/branches/"+branch+"/manifest"); got != strings.TrimSpace(string(want)) {
			t.Fatalf("mirror ref = %s; want the server manifest blob %s", got, strings.TrimSpace(string(want)))
		}
		if pr, _ := manifest.LoadPushRejected(wd); pr != nil {
			t.Fatal("push-rejected latch should be cleared so gs push can retry")
		}
	}

	assertDeclined := func(t *testing.T, wd string, err error, local *manifest.Manifest) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "refusing to reset") {
			t.Fatalf("want the orphan refusal; got %v", err)
		}
		m := mustLoadLocal(t, wd)
		if m.BranchTip != local.BranchTip || !slices.Equal(m.Reviews, local.Reviews) {
			t.Fatalf("local manifest changed on decline: %+v", m)
		}
		if pr, _ := manifest.LoadPushRejected(wd); pr == nil {
			t.Fatal("push-rejected latch cleared on decline")
		}
	}

	t.Run("adds R1..R3 under R4", func(t *testing.T) {
		wd, tips, server := missingRowsRepo(t, branch)
		r4 := manifest.ManifestRow{ReviewID: "R4", TipSHA: tips[3]}
		local := saveLocal(t, wd, branch, tips[3], r4)
		out, err := reconcile(context.Background(), wd, branch, local, serverBM(server), openReviews("R1", "R2", "R3", "R4"))
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		assertHealed(t, wd, out, server, tips[3],
			"your stack was missing the server's R1, R2, R3; added them under R4 (branch left as-is)\nnext: gs push\n",
			append(slices.Clone(server.Reviews), r4))
	})

	t.Run("adds a middle drop", func(t *testing.T) {
		wd, tips, server := missingRowsRepo(t, branch)
		r4 := manifest.ManifestRow{ReviewID: "R4", TipSHA: tips[3]}
		local := saveLocal(t, wd, branch, tips[3], server.Reviews[0], r4)
		out, err := reconcile(context.Background(), wd, branch, local, serverBM(server), openReviews("R1", "R2", "R3", "R4"))
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		assertHealed(t, wd, out, server, tips[3],
			"your stack was missing the server's R2, R3; added them under R4 (branch left as-is)\nnext: gs push\n",
			append(slices.Clone(server.Reviews), r4))
	})

	t.Run("declines when the server tip is not an ancestor of HEAD", func(t *testing.T) {
		wd, tips, server := missingRowsRepo(t, branch)
		gittest.Git(t, wd, "checkout", "-q", "-b", "side", tips[1])
		side := newCommit(t, wd, "side\n")
		gittest.Git(t, wd, "checkout", "-q", branch)
		server.Reviews[2].TipSHA = side
		server.BranchTip = side
		local := saveLocal(t, wd, branch, tips[3], manifest.ManifestRow{ReviewID: "R4", TipSHA: tips[3]})
		_, err := reconcile(context.Background(), wd, branch, local, serverBM(server), openReviews("R1", "R2", "R3", "R4"))
		assertDeclined(t, wd, err, local)
	})

	t.Run("declines when an extra tip is at the server tip", func(t *testing.T) {
		wd, tips, server := missingRowsRepo(t, branch)
		local := saveLocal(t, wd, branch, tips[3],
			manifest.ManifestRow{ReviewID: "R4", TipSHA: tips[2]},
			manifest.ManifestRow{ReviewID: "R5", TipSHA: tips[3]})
		_, err := reconcile(context.Background(), wd, branch, local, serverBM(server), openReviews("R1", "R2", "R3", "R4", "R5"))
		assertDeclined(t, wd, err, local)
	})

	t.Run("declines when an extra tip is below the server tip", func(t *testing.T) {
		wd, tips, server := missingRowsRepo(t, branch)
		local := saveLocal(t, wd, branch, tips[3],
			manifest.ManifestRow{ReviewID: "R4", TipSHA: tips[1]},
			manifest.ManifestRow{ReviewID: "R5", TipSHA: tips[3]})
		_, err := reconcile(context.Background(), wd, branch, local, serverBM(server), openReviews("R1", "R2", "R3", "R4", "R5"))
		assertDeclined(t, wd, err, local)
	})

	t.Run("declines when an extra review is not open", func(t *testing.T) {
		wd, tips, server := missingRowsRepo(t, branch)
		local := saveLocal(t, wd, branch, tips[3], manifest.ManifestRow{ReviewID: "R4", TipSHA: tips[3]})
		reviews := reviewsWithStatus(map[string]string{"R1": "open", "R2": "open", "R3": "open", "R4": "abandoned"})
		_, err := reconcile(context.Background(), wd, branch, local, serverBM(server), reviews)
		assertDeclined(t, wd, err, local)
	})

	t.Run("declines when an extra review reuses a server review's id under a different tip", func(t *testing.T) {
		wd, tips, server := missingRowsRepo(t, branch)
		local := saveLocal(t, wd, branch, tips[3], manifest.ManifestRow{ReviewID: "R3", TipSHA: tips[3]})
		_, err := reconcile(context.Background(), wd, branch, local, serverBM(server), openReviews("R1", "R2", "R3"))
		assertDeclined(t, wd, err, local)
	})

	t.Run("declines when HEAD is not the local tip", func(t *testing.T) {
		wd, tips, server := missingRowsRepo(t, branch)
		local := saveLocal(t, wd, branch, tips[3], manifest.ManifestRow{ReviewID: "R4", TipSHA: tips[3]})
		newCommit(t, wd, "uncovered after the carve\n")
		_, err := reconcile(context.Background(), wd, branch, local, serverBM(server), openReviews("R1", "R2", "R3", "R4"))
		assertDeclined(t, wd, err, local)
	})
}
