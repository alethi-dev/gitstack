package socket

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// A scoped token's manifest may not carry resolves, nor name a review
// whose record has no branch to hold it to; the same manifest from any
// other pusher passes these checks.
func TestScopedManifestRefusals(t *testing.T) {
	tr := newTestRepo(t)
	tr.git("checkout", "-b", "b")
	b1 := tr.commit("b.txt", "b")
	tr.pushBranch("b", "refs/heads/b")
	blob := pushStack(t, tr, "b", "R1", b1)
	ctx := context.Background()
	token := map[string]string{PusherTokenEnv: "01TOKEN"}
	validate := func(m *manifest.Manifest, env map[string]string) error {
		t.Helper()
		return ValidateReviewPush(ctx, storetest.MustOpen(t, tr.bare), tr.bare, Batch{
			Manifest: &Update{Old: blob, New: tr.hashManifestBlob(m), Ref: "refs/gitstack/branches/b/manifest"},
			BranchOf: "b",
		}, "", env)
	}
	var scoped *tokenScopeError

	resolves := &manifest.Manifest{Branch: "b", BranchTip: b1,
		Reviews:  []manifest.ManifestRow{{ReviewID: "R1", TipSHA: b1}},
		Resolves: []string{"01HV0000000000000000000THD"}}
	if err := validate(resolves, token); !errors.As(err, &scoped) {
		t.Errorf("a scoped push with resolves = %v, want a token scope refusal", err)
	}
	if err := validate(resolves, nil); err != nil {
		t.Errorf("the same push by a signed-in user = %v, want it to pass", err)
	}

	if err := storetest.Mutate(ctx, tr.bare, "R1", func(r *store.Review) error {
		r.BranchName = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	plain := &manifest.Manifest{Branch: "b", BranchTip: b1,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: b1}}}
	if err := validate(plain, token); !errors.As(err, &scoped) {
		t.Errorf("a scoped push of a review with no recorded branch = %v, want a token scope refusal", err)
	}
	if err := validate(plain, nil); err != nil {
		t.Errorf("the same push by a signed-in user = %v, want it to pass", err)
	}
}

// A scoped token's stack lands only into the repo's default branch: a
// manifest naming another base is refused for it and passes for anyone
// else.
func TestScopedManifestRefusesAnotherBase(t *testing.T) {
	tr := newTestRepo(t)
	_, feat := releaseStack(t, tr)
	m := &manifest.Manifest{Branch: "feature", BranchTip: feat, Base: "release/1.x",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: feat}}}
	validate := func(env map[string]string) error {
		t.Helper()
		return ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare,
			featureBatch(tr, feat, m), "main", env)
	}
	var scoped *tokenScopeError
	err := validate(map[string]string{PusherTokenEnv: "01TOKEN"})
	if !errors.As(err, &scoped) || !strings.Contains(err.Error(), "not release/1.x") {
		t.Errorf("a scoped push onto release/1.x = %v, want a token scope refusal naming the base", err)
	}
	if err := validate(nil); err != nil {
		t.Errorf("the same push by a signed-in user = %v, want it to pass", err)
	}
}
