package local

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// ProposeSettings commits on the base tip, refuses an edit rendered from a
// state that moved, accumulates on the open proposal and reports no-ops;
// PendingProposal and ReadConfig see what it wrote.
func TestProposeSettings(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	const branch = "settings/test"
	p, err := f.srv.PendingProposal(ctx, devRepo, branch, "main")
	if err != nil || p.Review != nil || p.Base != f.base || p.Source != f.base {
		t.Fatalf("pending before = %+v, %v", p, err)
	}
	req := gitserver.ProposeSettingsRequest{
		Repo: devRepo, Branch: branch, BaseBranch: "main", ExpectBase: f.base, ExpectSource: f.base,
		Files: gitserver.ConfigFiles{".gitstack/x.toml": []byte("x = 1\n"), "a": nil}, Message: "settings: x\n\nbody",
	}
	stale := req
	stale.ExpectSource = f.c1
	if _, err := f.srv.ProposeSettings(ctx, stale); !errors.Is(err, gitserver.ErrStale) {
		t.Fatalf("stale source = %v; want ErrStale", err)
	}
	res, err := f.srv.ProposeSettings(ctx, req)
	if err != nil || !res.Created || res.Move.Old != "" || res.Move.Branch != branch || tipOf(t, coreDir(t, f.bare), "refs/heads/"+branch) != res.Move.New {
		t.Fatalf("propose = %+v, %v", res, err)
	}
	files, err := f.srv.ReadConfig(ctx, devRepo, res.Move.New, []string{".gitstack/x.toml", "a", "missing"})
	if err != nil || string(files[".gitstack/x.toml"]) != "x = 1\n" || len(files) != 1 {
		t.Fatalf("config at tip = %v, %v", files, err)
	}
	p, err = f.srv.PendingProposal(ctx, devRepo, branch, "main")
	if err != nil || p.Review == nil || p.Review.ReviewID != res.ReviewID || p.Review.Title != "settings: x" || p.Source != res.Move.New {
		t.Fatalf("pending after = %+v, %v", p, err)
	}
	// The same files again, from the open proposal: nothing to change.
	again := req
	again.ExpectSource = p.Source
	if _, err := f.srv.ProposeSettings(ctx, again); !errors.Is(err, gitserver.ErrNoChange) {
		t.Fatalf("repeat = %v; want ErrNoChange", err)
	}
	again.Files = gitserver.ConfigFiles{".gitstack/x.toml": []byte("x = 2\n")}
	again.Message, again.Retitle = "settings: x two", true
	second, err := f.srv.ProposeSettings(ctx, again)
	if err != nil || second.Created || second.ReviewID != res.ReviewID || second.Move.Old != res.Move.New {
		t.Fatalf("update = %+v, %v", second, err)
	}
	if p, _ := f.srv.PendingProposal(ctx, devRepo, branch, "main"); p.Review.Title != "settings: x two" || len(p.Review.Patchsets) != 2 {
		t.Fatalf("updated review = %+v", p.Review)
	}

	if _, err := f.srv.ProposeSettings(ctx, gitserver.ProposeSettingsRequest{Repo: devRepo, Branch: branch, BaseBranch: "nope"}); !errors.Is(err, gitserver.ErrNoBaseCommit) {
		t.Fatalf("no base = %v; want ErrNoBaseCommit", err)
	}
}

// A proposal after the last one closed (it landed, so the reserved branch
// still holds its commit) opens a new review and moves the branch from that
// commit, instead of failing to create a branch that already exists.
func TestProposeSettingsAfterTheLastProposalClosed(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	const branch = "settings/test"
	first, err := f.srv.ProposeSettings(ctx, gitserver.ProposeSettingsRequest{
		Repo: devRepo, Branch: branch, BaseBranch: "main", ExpectBase: f.base, ExpectSource: f.base,
		Files: gitserver.ConfigFiles{".gitstack/x.toml": []byte("x = 1\n")}, Message: "settings: x",
	})
	if err != nil {
		t.Fatal(err)
	}
	bare := f.bare
	if err := storetest.Mutate(ctx, bare, first.ReviewID, func(r *store.Review) error {
		r.Status = store.StatusLanded
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p, err := f.srv.PendingProposal(ctx, devRepo, branch, "main")
	if err != nil || p.Review != nil {
		t.Fatalf("pending after the land = %+v, %v; want none", p, err)
	}
	second, err := f.srv.ProposeSettings(ctx, gitserver.ProposeSettingsRequest{
		Repo: devRepo, Branch: branch, BaseBranch: "main", ExpectBase: p.Base, ExpectSource: p.Source,
		Files: gitserver.ConfigFiles{".gitstack/x.toml": []byte("x = 2\n")}, Message: "settings: x two",
	})
	if err != nil {
		t.Fatalf("second proposal: %v", err)
	}
	if !second.Created || second.ReviewID == first.ReviewID || second.Move.Old != first.Move.New ||
		tipOf(t, coreDir(t, bare), "refs/heads/"+branch) != second.Move.New {
		t.Fatalf("second proposal = %+v; want a new review moving the branch from %s", second, first.Move.New)
	}
	if p, _ := f.srv.PendingProposal(ctx, devRepo, branch, "main"); p.Review == nil || p.Review.ReviewID != second.ReviewID {
		t.Fatalf("pending = %+v; want %s", p.Review, second.ReviewID)
	}
}

// A proposal that changes the open proposal's files records a force_push
// patchset, which withdraws the LGTMs given on it, as a push's does: an
// owner's approval of one settings change never carries over to another.
func TestProposeSettingsWithdrawsLGTMs(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	const branch = "settings/test"
	first, err := f.srv.ProposeSettings(ctx, gitserver.ProposeSettingsRequest{
		Repo: devRepo, Branch: branch, BaseBranch: "main", ExpectBase: f.base, ExpectSource: f.base,
		Files: gitserver.ConfigFiles{".gitstack/x.toml": []byte("x = 1\n")}, Message: "settings: x",
	})
	if err != nil {
		t.Fatal(err)
	}
	giveLGTM(t, f.bare, first.ReviewID, 1)
	if !hasActiveLGTM(t, f.bare, first.ReviewID) {
		t.Fatal("the LGTM on the proposal is not active")
	}
	p, err := f.srv.PendingProposal(ctx, devRepo, branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.ProposeSettings(ctx, gitserver.ProposeSettingsRequest{
		Repo: devRepo, Branch: branch, BaseBranch: "main", ExpectBase: p.Base, ExpectSource: p.Source,
		Files: gitserver.ConfigFiles{".gitstack/x.toml": []byte("x = 2\n")}, Message: "settings: x two",
	}); err != nil {
		t.Fatal(err)
	}
	if hasActiveLGTM(t, f.bare, first.ReviewID) {
		t.Error("an LGTM survived the proposal's new content")
	}
}

// giveLGTM records an LGTM on reviewID's patchset from a reviewer.
func giveLGTM(t *testing.T, bare, reviewID string, patchset int) {
	t.Helper()
	const reviewer = "01HEEEEEEEEEEEEEEEEEEEEEEE"
	ctx := context.Background()
	if err := store.Apply(ctx, storetest.MustOpen(t, bare), func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{ReviewID: reviewID, AuthorULID: reviewer, At: time.Now(), Ops: []json.RawMessage{json.RawMessage(
			`{"op":"lgtm_given","op_id":"01HV0000000000000000000L01","author":"` + reviewer + `","created_at":"2026-11-29T00:00:00Z","patchset":` + strconv.Itoa(patchset) + `}`)}})
	}); err != nil {
		t.Fatal(err)
	}
}
