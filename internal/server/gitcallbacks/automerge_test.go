package gitcallbacks

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

const (
	pinTip1 = "1111111111111111111111111111111111111111"
	pinTip2 = "2222222222222222222222222222222222222222"
	pinTip3 = "3333333333333333333333333333333333333333"
)

func openReviewAt(id, tip string) gitserver.ReviewRecord {
	return gitserver.ReviewRecord{Review: store.Review{ReviewID: id, BranchName: "feat", Status: store.StatusOpen,
		Patchsets: []store.Patchset{{Num: 1, TipSHA: tip}}}}
}

// A pinned automerge goes off when an operation writes an open review at a
// tip its pin does not name, and its pages hear why; writes that keep every
// named tip, closed reviews, and an unpinned flag leave it on.
func TestReviewsChangedDisarmsStalePin(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	reg := registry.NewPostgresStore(sqlDB)
	if err := reg.Create(ctx, registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo",
		OwnerULID: "01J000000000000000000000A0", CreatedAt: "2026-11-01T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	am := automerge.NewStore(sqlDB)
	bus := events.New()
	sub := bus.Subscribe(events.BranchTopic(repotest.ID("dev", "repo"), "feat"))
	defer sub.Close()
	c := New(&config.Config{}, Deps{Repos: reg, Automerge: am, Bus: bus})
	repo := repotest.RepoID("dev", "repo")
	pin := map[string]string{"R1": pinTip1, "R2": pinTip2}
	publish := func(cause gitserver.Cause, reviews ...gitserver.ReviewRecord) {
		t.Helper()
		if err := c.Publish(ctx, gitserver.ReviewsChanged{EventHeader: gitserver.EventHeader{Repo: repo}, Cause: cause, Branch: "feat", Reviews: reviews}); err != nil {
			t.Fatal(err)
		}
	}
	state := func() automerge.State {
		t.Helper()
		st, err := am.State(ctx, "dev", "repo", "feat")
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	drain := func() {
		for {
			select {
			case <-sub.Ch():
			default:
				return
			}
		}
	}

	if err := am.Set(ctx, "dev", "repo", "feat", true, pin, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Same tips, and a review that left the stack: still on.
	landed := openReviewAt("R1", pinTip3)
	landed.Review.Status = store.StatusLanded
	publish(gitserver.CausePush, openReviewAt("R2", pinTip2), landed)
	if st := state(); !st.Enabled || st.Disarm != nil {
		t.Fatalf("matching tips disarmed it: %+v", st)
	}

	// A push that moves R2.
	drain()
	publish(gitserver.CausePush, openReviewAt("R2", pinTip3))
	st := state()
	if st.Enabled || st.Disarm == nil || st.Disarm.Code != automerge.DisarmTipMoved || st.Disarm.ReviewID != "R2" ||
		st.Disarm.ExpectedTip != pinTip2 || st.Disarm.Tip != pinTip3 || st.Disarm.Cause != "push" || st.Disarm.At == "" {
		t.Fatalf("after a push moved R2: %+v (%+v)", st, st.Disarm)
	}
	select {
	case ev := <-sub.Ch():
		var body struct {
			Enabled  bool              `json:"enabled"`
			Disarmed *automerge.Disarm `json:"disarmed"`
		}
		if ev.Name != "automerge.changed" || json.Unmarshal(ev.Payload, &body) != nil || body.Enabled || body.Disarmed == nil || body.Disarmed.ReviewID != "R2" {
			t.Fatalf("event = %s %s", ev.Name, ev.Payload)
		}
	case <-time.After(time.Second):
		t.Fatal("no automerge.changed event")
	}

	// Re-armed, a review added on top disarms it too.
	if err := am.Set(ctx, "dev", "repo", "feat", true, map[string]string{"R1": pinTip1, "R2": pinTip3}, time.Now()); err != nil {
		t.Fatal(err)
	}
	publish(gitserver.CausePush, openReviewAt("R3", pinTip1))
	if st := state(); st.Enabled || st.Disarm == nil || st.Disarm.Code != automerge.DisarmReviewAdded || st.Disarm.ReviewID != "R3" {
		t.Fatalf("after a push added R3: %+v (%+v)", st, st.Disarm)
	}

	// An unpinned flag lands whatever the tips are: never disarmed.
	if err := am.SetEnabled(ctx, "dev", "repo", "feat", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	publish(gitserver.CausePush, openReviewAt("R4", pinTip1))
	if st := state(); !st.Enabled || st.Disarm != nil {
		t.Fatalf("unpinned flag disarmed: %+v", st)
	}
}
