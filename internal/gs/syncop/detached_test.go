package syncop

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// detachedStack builds a two-review stack on feat (R1 = one commit, R2 = two
// commits) that the server knows exactly as the clone does, then lands a
// commit on origin/main so the stack's base has moved. HEAD is left on feat.
func detachedStack(t *testing.T) (wd, first, newBase string, server *manifest.Manifest) {
	t.Helper()
	wd, first = initRepoWithBareOrigin(t)
	newBase = advanceOrigin(t, wd, first, "main moved\n")
	gittest.Git(t, wd, "checkout", "-q", "-b", "feat")
	commit := func(name string) string {
		writeF(t, wd, name, name+"\n")
		gittest.Git(t, wd, "add", name)
		gittest.Git(t, wd, "commit", "-q", "-m", name)
		return gittest.Git(t, wd, "rev-parse", "HEAD")
	}
	r1 := commit("a.txt")
	commit("b.txt")
	r2 := commit("c.txt")
	m := &manifest.Manifest{
		Branch: "feat", BranchTip: r2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r1}, {ReviewID: "R2", TipSHA: r2}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	server = &manifest.Manifest{
		Branch: m.Branch, BranchTip: m.BranchTip,
		Reviews: append([]manifest.ManifestRow(nil), m.Reviews...),
	}
	return wd, first, newBase, server
}

// checkoutDetached is what `gs checkout <ref>` leaves behind: HEAD detached
// at rev with the branch recorded as last-branch.
func checkoutDetached(t *testing.T, wd, branch, rev string) {
	t.Helper()
	if err := manifest.SaveLastBranch(wd, branch); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, wd, "checkout", "-q", "--detach", rev)
}

// syncOffline runs a full gs sync against a server that holds server and a
// push that only counts its calls.
func syncOffline(t *testing.T, wd string, server *manifest.Manifest, pushes *int) (string, error) {
	t.Helper()
	srv := func(string) (fetchFunc, branchReviewsFunc) {
		return fakeFetcherBM(&reviewclient.BranchManifest{Manifest: server}), nil
	}
	pushFn := func(context.Context, string) (*push.Result, error) { *pushes++; return nil, nil }
	var out strings.Builder
	err := runSync(context.Background(), wd, &out, Opts{}, srv, pushFn)
	return out.String(), err
}

func headDetached(wd string) bool {
	return exec.Command("git", "-C", wd, "symbolic-ref", "--quiet", "HEAD").Run() != nil
}

// TestSyncDetached rebases a stack whose HEAD is detached at one of its
// commits (after gs checkout R<n>) and returns HEAD to the same place on the
// rebased stack. It used to print "already in sync" and rebase nothing.
func TestSyncDetached(t *testing.T) {
	cases := []struct {
		name  string
		at    string // where gs checkout leaves HEAD, relative to the stack
		label string // what the sync output calls that position
		want  func(m *manifest.Manifest) string
	}{
		{"top review", "R2", "R2", func(m *manifest.Manifest) string { return m.Reviews[1].TipSHA }},
		{"mid-stack review", "R1", "R1", func(m *manifest.Manifest) string { return m.Reviews[0].TipSHA }},
		{"inside a review", "R2~1", "R2~1", func(m *manifest.Manifest) string { return m.Reviews[1].TipSHA + "~1" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wd, _, newBase, server := detachedStack(t)
			rev := map[string]string{"R1": server.Reviews[0].TipSHA, "R2": server.Reviews[1].TipSHA, "R2~1": server.Reviews[1].TipSHA + "~1"}[tc.at]
			checkoutDetached(t, wd, "feat", rev)

			pushes := 0
			out, err := syncOffline(t, wd, server, &pushes)
			if err != nil {
				t.Fatalf("sync: %v\n%s", err, out)
			}
			if strings.Contains(out, "already in sync") {
				t.Fatalf("sync said already in sync with main moved:\n%s", out)
			}
			if !strings.Contains(out, "rebased R1 R2 onto main") {
				t.Errorf("sync output does not report the rebase:\n%s", out)
			}
			if pushes != 1 {
				t.Errorf("restack pushed %d times; want 1", pushes)
			}
			if !isAncestorOf(wd, newBase, "refs/heads/feat") {
				t.Fatal("feat was not rebased onto the moved main")
			}
			m, err := manifest.LoadForBranch(wd, "feat")
			if err != nil {
				t.Fatal(err)
			}
			if !headDetached(wd) {
				t.Fatal("HEAD is attached after sync; want it back at the detached position")
			}
			if got, want := gittest.Git(t, wd, "rev-parse", "HEAD"), gittest.Git(t, wd, "rev-parse", tc.want(m)); got != want {
				t.Fatalf("HEAD = %s; want %s on the rebased stack", got, want)
			}
			if !strings.Contains(out, "back at "+tc.label) {
				t.Errorf("sync output does not say where HEAD is:\n%s", out)
			}
			if lb, _ := manifest.LoadLastBranch(wd); lb != "feat" {
				t.Errorf("last-branch = %q; want feat so gs top still returns", lb)
			}
		})
	}
}

// A detached HEAD that is not on the stack (here, main's own commit) is not a
// position sync can return to: it refuses, changes nothing, and points at
// gs top.
func TestSyncDetachedOutsideStackRefuses(t *testing.T) {
	wd, first, _, server := detachedStack(t)
	checkoutDetached(t, wd, "feat", first)
	before := gittest.Git(t, wd, "rev-parse", "refs/heads/feat")

	pushes := 0
	out, err := syncOffline(t, wd, server, &pushes)
	if err == nil {
		t.Fatalf("sync from a detached HEAD off the stack succeeded:\n%s", out)
	}
	if strings.Contains(out, "already in sync") {
		t.Errorf("refused sync still printed already in sync:\n%s", out)
	}
	if code := clierr.Code(err); code != "detached_head" {
		t.Errorf("error code = %q; want detached_head (%v)", code, err)
	}
	if d := clierr.Describe(err); !strings.Contains(d.Hint, "gs top") {
		t.Errorf("hint = %q; want gs top", d.Hint)
	}
	if pushes != 0 {
		t.Error("refused sync pushed")
	}
	if got := gittest.Git(t, wd, "rev-parse", "refs/heads/feat"); got != before {
		t.Errorf("feat moved on refusal: %s -> %s", before, got)
	}
	if got := gittest.Git(t, wd, "rev-parse", "HEAD"); got != first || !headDetached(wd) {
		t.Errorf("HEAD moved on refusal: want detached at %s, got %s", first, got)
	}
}

// A detached HEAD on the default branch (gs checkout <sha> from main) is
// refused: sync fast-forwards main only when it is checked out, and it used
// to print "already in sync" while origin/main had moved. The manifest-only
// sync gs submit runs after a land keeps the old no-op.
func TestSyncDetachedOnTrunkRefuses(t *testing.T) {
	setup := func(t *testing.T) (wd, first, before string) {
		t.Helper()
		wd, first = initRepoWithBareOrigin(t)
		advanceOrigin(t, wd, first, "main moved\n")
		before = gittest.Git(t, wd, "rev-parse", "refs/heads/main")
		checkoutDetached(t, wd, "main", first)
		return wd, first, before
	}
	unmoved := func(t *testing.T, wd, first, before string, pushes int) {
		t.Helper()
		if pushes != 0 {
			t.Error("sync pushed")
		}
		if got := gittest.Git(t, wd, "rev-parse", "refs/heads/main"); got != before {
			t.Errorf("main moved: %s -> %s", before, got)
		}
		if got := gittest.Git(t, wd, "rev-parse", "HEAD"); got != first || !headDetached(wd) {
			t.Errorf("HEAD moved: want detached at %s, got %s", first, got)
		}
	}

	t.Run("sync", func(t *testing.T) {
		wd, first, before := setup(t)
		pushes := 0
		out, err := syncOffline(t, wd, nil, &pushes)
		if err == nil {
			t.Fatalf("sync from a detached HEAD on main succeeded:\n%s", out)
		}
		if code := clierr.Code(err); code != "detached_head" {
			t.Errorf("error code = %q; want detached_head (%v)", code, err)
		}
		if d := clierr.Describe(err); !strings.Contains(d.Hint, "gs top") {
			t.Errorf("hint = %q; want gs top", d.Hint)
		}
		if strings.Contains(out, "already in sync") {
			t.Errorf("refused sync still printed already in sync:\n%s", out)
		}
		unmoved(t, wd, first, before, pushes)
	})

	t.Run("manifest-only", func(t *testing.T) {
		wd, first, before := setup(t)
		srv := func(string) (fetchFunc, branchReviewsFunc) {
			return fakeFetcherBM(&reviewclient.BranchManifest{Manifest: nil}), nil
		}
		pushes := 0
		pushFn := func(context.Context, string) (*push.Result, error) { pushes++; return nil, nil }
		var out strings.Builder
		if err := runSync(context.Background(), wd, &out, Opts{ManifestOnly: true}, srv, pushFn); err != nil {
			t.Fatalf("manifest-only sync from a detached HEAD on main failed: %v\n%s", err, out.String())
		}
		unmoved(t, wd, first, before, pushes)
	})
}

// Uncommitted edits block the sync before it leaves the detached checkout.
func TestSyncDetachedDirtyRefuses(t *testing.T) {
	wd, _, _, server := detachedStack(t)
	top := server.Reviews[1].TipSHA
	checkoutDetached(t, wd, "feat", top)
	writeF(t, wd, "c.txt", "edited\n")

	pushes := 0
	_, err := syncOffline(t, wd, server, &pushes)
	if err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("want the uncommitted-changes refusal; got %v", err)
	}
	if gittest.Git(t, wd, "rev-parse", "HEAD") != top || !headDetached(wd) {
		t.Error("HEAD moved on the dirty-tree refusal")
	}
}

// With the base unchanged, a detached sync really is a no-op: it says so and
// leaves HEAD where it was.
func TestSyncDetachedAlreadyInSync(t *testing.T) {
	wd, _, _, server := detachedStack(t)
	gittest.Git(t, wd, "fetch", "-q", "origin")
	// Rebuild the stack on the moved main so there is nothing to rebase.
	gittest.Git(t, wd, "rebase", "-q", "origin/main")
	server.BranchTip = gittest.Git(t, wd, "rev-parse", "HEAD")
	server.Reviews[0].TipSHA = gittest.Git(t, wd, "rev-parse", "HEAD~2")
	server.Reviews[1].TipSHA = server.BranchTip
	if err := manifest.Save(wd, server); err != nil {
		t.Fatal(err)
	}
	checkoutDetached(t, wd, "feat", server.Reviews[0].TipSHA)

	pushes := 0
	out, err := syncOffline(t, wd, server, &pushes)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if out != "already in sync\n" {
		t.Errorf("out = %q; want only already in sync", out)
	}
	if pushes != 0 {
		t.Error("no-op sync pushed")
	}
	if gittest.Git(t, wd, "rev-parse", "HEAD") != server.Reviews[0].TipSHA || !headDetached(wd) {
		t.Error("no-op sync moved HEAD")
	}
}

// When the server already rebased the stack (gs review rebase, a land),
// sync resets the branch to the server's tips; from a detached HEAD that
// used to refuse ("HEAD is not on feat"). HEAD follows its review to the
// server's copy.
func TestSyncDetachedAdoptsServerRestack(t *testing.T) {
	wd, _, newBase, local := detachedStack(t)
	// The server's rebased copy of the stack: the same three changes on the
	// moved main.
	gittest.Git(t, wd, "checkout", "-q", "--detach", newBase)
	gittest.Git(t, wd, "cherry-pick", local.Reviews[0].TipSHA, local.Reviews[1].TipSHA+"~1", local.Reviews[1].TipSHA)
	server := &manifest.Manifest{
		Branch: "feat", BranchTip: gittest.Git(t, wd, "rev-parse", "HEAD"),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: gittest.Git(t, wd, "rev-parse", "HEAD~2")},
			{ReviewID: "R2", TipSHA: gittest.Git(t, wd, "rev-parse", "HEAD")},
		},
	}
	gittest.Git(t, wd, "checkout", "-q", "feat")
	checkoutDetached(t, wd, "feat", local.Reviews[0].TipSHA)

	pushes := 0
	out, err := syncOffline(t, wd, server, &pushes)
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, out)
	}
	if !strings.Contains(out, "reset feat to") {
		t.Errorf("sync did not adopt the server's stack:\n%s", out)
	}
	if got := gittest.Git(t, wd, "rev-parse", "refs/heads/feat"); got != server.BranchTip {
		t.Errorf("feat = %s; want the server tip %s", got, server.BranchTip)
	}
	if got := gittest.Git(t, wd, "rev-parse", "HEAD"); got != server.Reviews[0].TipSHA || !headDetached(wd) {
		t.Errorf("HEAD = %s; want detached at the server's R1 %s", got, server.Reviews[0].TipSHA)
	}
}
