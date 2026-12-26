package socket

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// A push resolves threads of the reviews its manifest lists, never a
// thread on another review of the repo: a lane contributor's push naming
// a thread on the owner's review reports it as a failed resolve and leaves
// it open, while a thread of its own stack resolves.
func TestPushResolvesOnlyItsOwnStacksThreads(t *testing.T) {
	tr := newTestRepo(t)
	tr.git("checkout", "-b", "b")
	b1 := tr.commit("b.txt", "b")
	tr.pushBranch("b", "refs/heads/b")
	pushStack(t, tr, "b", "R1", b1)
	tr.git("checkout", "main")
	tr.git("checkout", "-b", "a")
	a1 := tr.commit("a.txt", "a")
	tr.pushBranch("a", "refs/heads/a")
	blob := pushStack(t, tr, "a", "R2", a1)

	const author = "01HPABCDEFGHJKMNPQRSTVWXYZ"
	other, own := "01HV0000000000000000000TH1", "01HV0000000000000000000TH2"
	for review, thread := range map[string]string{"R1": other, "R2": own} {
		appendTestOps(t, tr.bare, review, author, fmt.Sprintf(
			`{"op":"comment_created","op_id":"01HV00000000000000000000%s","author":"%s","created_at":"2026-05-17T10:00:00Z","comment_id":"%s","body":"needs fix","anchor":{"kind":"change"}}`,
			review, author, thread))
	}

	m := &manifest.Manifest{Branch: "a", BranchTip: a1,
		Reviews:  []manifest.ManifestRow{{ReviewID: "R2", TipSHA: a1}},
		Resolves: []string{other, own}}
	result, err := runReviewPush(t, tr.bare, Batch{
		Manifest: &Update{Old: blob, New: tr.hashManifestBlob(m), Ref: "refs/gitstack/branches/a/manifest"},
		BranchOf: "a",
	}, "", "01HPZZZZZZZZZZZZZZZZZZZZZZ")
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if want := "remote: gs-resolve-failed " + other + " "; !strings.Contains(result.Stdout, want) || !strings.Contains(result.Stdout, "not on a review in this stack") {
		t.Errorf("stdout = %q, want %q saying the thread is not in this stack", result.Stdout, want)
	}
	if want := "remote: gs-resolved " + own + "\n"; !strings.Contains(result.Stdout, want) {
		t.Errorf("stdout = %q, want %q", result.Stdout, want)
	}
	for review, thread := range map[string]string{"R1": other, "R2": own} {
		state, err := projection.ResolutionState(context.Background(), storetest.MustOpen(t, tr.bare), review)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := state[thread].Resolved, thread == own; got != want {
			t.Errorf("thread %s on %s resolved = %v, want %v", thread, review, got, want)
		}
	}
}
