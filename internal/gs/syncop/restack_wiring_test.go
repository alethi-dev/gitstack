package syncop

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func writeF(t *testing.T, wd, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wd, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func isAncestorOf(wd, ancestor, descendant string) bool {
	return exec.Command("git", "-C", wd, "merge-base", "--is-ancestor", ancestor, descendant).Run() == nil
}

// setupStackOnOrigin builds: origin/main advanced past a feature branch that
// carries one review (R1). Returns the workdir and the new origin/main tip.
func setupStackOnOrigin(t *testing.T) (wd, newBase string) {
	t.Helper()
	wd, _ = initRepoWithBareOrigin(t) // main + origin/main at first commit
	// Feature branch off main with one commit (touches a distinct file).
	gittest.Git(t, wd, "checkout", "-q", "-b", "feature")
	writeF(t, wd, "feature.txt", "feat\n")
	gittest.Git(t, wd, "add", "feature.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "c1")
	c1 := gittest.Git(t, wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch: "feature", BranchTip: c1,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
	}); err != nil {
		t.Fatal(err)
	}
	// Advance origin/main with an unrelated file so the rebase is clean.
	gittest.Git(t, wd, "checkout", "-q", "main")
	writeF(t, wd, "main2.txt", "m2\n")
	gittest.Git(t, wd, "add", "main2.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "main advance")
	newBase = gittest.Git(t, wd, "rev-parse", "HEAD")
	gittest.Git(t, wd, "push", "-q", "origin", "main")
	gittest.Git(t, wd, "checkout", "-q", "feature")
	return wd, newBase
}

func TestRestackStep_RebasesOntoMovedBaseAndPushes(t *testing.T) {
	wd, newBase := setupStackOnOrigin(t)
	pushed := false
	fake := func(context.Context, string) (*push.Result, error) { pushed = true; return nil, nil }

	msg, err := restackStep(context.Background(), wd, false, fake)
	if err != nil {
		t.Fatalf("restackStep: %v", err)
	}
	if !pushed {
		t.Fatal("expected push after a rebase")
	}
	if !strings.Contains(msg, "rebased R1") {
		t.Fatalf("msg = %q, want it to mention rebased R1", msg)
	}
	if !isAncestorOf(wd, newBase, "refs/heads/feature") {
		t.Fatal("feature was not rebased onto the new base")
	}
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatal(err)
	}
	tip := gittest.Git(t, wd, "rev-parse", "refs/heads/feature")
	if m.BranchTip != tip {
		t.Fatalf("manifest BranchTip %s != branch tip %s", m.BranchTip, tip)
	}
}

func TestRestackStep_SkippedWhenManifestOnly(t *testing.T) {
	wd, newBase := setupStackOnOrigin(t)
	pushed := false
	fake := func(context.Context, string) (*push.Result, error) { pushed = true; return nil, nil }

	msg, err := restackStep(context.Background(), wd, true, fake)
	if err != nil {
		t.Fatalf("restackStep: %v", err)
	}
	if msg != "" || pushed {
		t.Fatalf("manifest-only must not rebase or push; msg=%q pushed=%v", msg, pushed)
	}
	if isAncestorOf(wd, newBase, "refs/heads/feature") {
		t.Fatal("manifest-only unexpectedly rebased onto the new base")
	}
}

func TestRestackOnto_RefusesDirtyTree(t *testing.T) {
	wd, newBase := setupStackOnOrigin(t)
	writeF(t, wd, "feature.txt", "uncommitted edit\n") // dirty a tracked file
	fake := func(context.Context, string) (*push.Result, error) { return nil, nil }

	_, err := restackOnto(context.Background(), wd, newBase, "main", fake)
	if err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("want dirty-tree refusal, got %v", err)
	}
	if isAncestorOf(wd, newBase, "refs/heads/feature") {
		t.Fatal("refused sync must not have rebased")
	}
}

func TestRestackOnto_PushFailureSurfacesRecovery(t *testing.T) {
	wd, newBase := setupStackOnOrigin(t)
	failPush := func(context.Context, string) (*push.Result, error) { return nil, errors.New("server rejected") }

	_, err := restackOnto(context.Background(), wd, newBase, "main", failPush)
	if err == nil {
		t.Fatal("expected an error when the post-rebase push fails")
	}
	if !strings.Contains(err.Error(), "gs push") {
		t.Fatalf("push-fail error should point at `gs push`, got %v", err)
	}
	// The local rebase must have completed even though the push failed.
	if !isAncestorOf(wd, newBase, "refs/heads/feature") {
		t.Fatal("local rebase should have completed before the push")
	}
}

// TestRestackOnto_SurfacesResolveOutcomes pins that a restack's push result is
// not discarded: --resolves outcomes drained by that push are appended to the
// "rebased ..." message.
func TestRestackOnto_SurfacesResolveOutcomes(t *testing.T) {
	wd, newBase := setupStackOnOrigin(t)
	fake := func(context.Context, string) (*push.Result, error) {
		return &push.Result{Resolved: []string{"01HV0000000000000000000THD"}}, nil
	}

	msg, err := restackOnto(context.Background(), wd, newBase, "main", fake)
	if err != nil {
		t.Fatalf("restackOnto: %v", err)
	}
	if !strings.Contains(msg, "rebased") {
		t.Errorf("msg = %q, want it to mention the rebase", msg)
	}
	if !strings.Contains(msg, "resolved thread 01HV0000000000000000000THD") {
		t.Errorf("msg = %q, want the resolve outcome line", msg)
	}
}

func TestSyncRun_RefusesDuringForeignRebase(t *testing.T) {
	wd, _ := initRealRepo(t, "feature")
	if err := gsstate.Write(wd, &gsstate.State{
		Kind:       gsstate.KindRebaseInProgress,
		Operation:  gsstate.OpAmendReplace,
		BranchName: "feature",
	}); err != nil {
		t.Fatal(err)
	}
	// Guard returns before any config/network use, so nil cfg is fine.
	err := Run(context.Background(), nil, "repo", wd, io.Discard, Opts{})
	if err == nil || !strings.Contains(err.Error(), "amend --continue") {
		t.Fatalf("want refusal pointing at the amend flow, got %v", err)
	}
}

// TestComposeSyncOutput pins how Run merges the manifest-reconcile output
// with the restack output: a successful restack supersedes the reconcile
// advisories ("already in sync" + "rebased ... onto main" must never print
// together), while a no-restack sync passes the reconcile output through
// untouched.
func TestComposeSyncOutput(t *testing.T) {
	cases := []struct {
		name       string
		out        string
		restackMsg string
		want       string
	}{
		{
			name: "nothing to do",
			out:  "already in sync\n",
			want: "already in sync\n",
		},
		{
			name: "manifest-only reconcile",
			out:  "synced 2 review(s); reset add-auth to 222222222222\n",
			want: "synced 2 review(s); reset add-auth to 222222222222\n",
		},
		{
			name:       "rebase supersedes already-in-sync",
			out:        "already in sync\n",
			restackMsg: "rebased R150 R151 onto main\n",
			want:       "rebased R150 R151 onto main\n",
		},
		{
			name:       "rebase supersedes manual-rebase advisory",
			out:        "synced manifest; 1 review(s) need a manual rebase (branch not reset):\n  R1 needs rebase onto 222222222222; rebase locally then gs push\n",
			restackMsg: "rebased R1 onto main\n",
			want:       "rebased R1 onto main\n",
		},
		{
			name:       "rebase supersedes next-gs-push advisory",
			out:        "local stack has changes the server has not seen; keeping local manifest\nnext: gs push\n",
			restackMsg: "rebased R1 onto main\n",
			want:       "rebased R1 onto main\n",
		},
		{
			name:       "rebase keeps non-superseded reconcile output",
			out:        "synced 2 review(s); reset add-auth to 222222222222\n",
			restackMsg: "rebased R1 onto main\n",
			want:       "synced 2 review(s); reset add-auth to 222222222222\nrebased R1 onto main\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := composeSyncOutput(tc.out, tc.restackMsg); got != tc.want {
				t.Fatalf("composeSyncOutput(%q, %q) = %q, want %q", tc.out, tc.restackMsg, got, tc.want)
			}
		})
	}
}

func TestSyncContinue_RefusesWhenNoSyncInProgress(t *testing.T) {
	wd, _ := initRealRepo(t, "feature")
	err := Continue(context.Background(), wd, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no sync rebase") {
		t.Fatalf("want 'no sync rebase to continue' guard, got %v", err)
	}
}
