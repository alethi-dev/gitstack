package httpapinode

import (
	"context"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// sizePublisher stands in for the gitserver node's own publisher, which
// takes only repo sizes, and counts what reaches it.
type sizePublisher struct {
	mu     sync.Mutex
	events []gitserver.Event
}

func (p *sizePublisher) Publish(_ context.Context, ev gitserver.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, ev)
	return nil
}

// The gitserver node's Server publishes through a callbacks with no bus
// (repo sizes only). routeCatchUps, as the HTTP node calls it, sends what
// its operations' catch-ups record to the stack operations' callbacks
// instead, so a review edit on a branch that owes a push gets the push's
// live updates on the bus, as the push's own post-receive would have, and
// the node's own publisher sees none of them.
func TestCatchUpEventsReachTheBus(t *testing.T) {
	onCore(t)
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "site"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "site")
	ctx := context.Background()
	tips := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: map[string]string{"m.txt": "m\n"}},
		gittest.Commit{Ref: "refs/heads/feat", Parent: ":1", Message: "one", Files: map[string]string{"a.txt": "a\n"}},
	)
	// A push of R1 that git committed and nobody recorded.
	body, err := manifest.MarshalBlob(&manifest.Manifest{Branch: "feat", BranchTip: tips[1],
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tips[1]}}})
	if err != nil {
		t.Fatal(err)
	}
	blob, err := refs.HashObject(ctx, bare, body)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := refs.ManifestRef("feat")
	if err := refs.ForceUpdateRef(ctx, bare, ref, blob); err != nil {
		t.Fatal(err)
	}
	if err := socket.RecordPusher(ctx, storetest.MustOpen(t, bare), "01HDDDDDDDDDDDDDDDDDDDDDDD", "feat", blob, "01HCCCCCCCCCCCCCCCCCCCCCCC", false); err != nil {
		t.Fatal(err)
	}
	storeOnCore(t, bare)

	own := &sizePublisher{}
	srv := local.New(root, local.WithPublisher(own))
	bus := events.New()
	var (
		mu  sync.Mutex
		got []string
	)
	bus.SetForward(func(ev events.Event, _ []string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, ev.Name)
	})
	routeCatchUps(gitcallbacks.New(&config.Config{RepoRoot: root}, gitcallbacks.Deps{Bus: bus}), srv, nil)

	title := "named"
	if _, err := srv.EditReview(ctx, gitserver.EditReviewRequest{Repo: repotest.RepoID("acme", "site"), ReviewID: "R1", Title: &title}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != "review.updated" || got[1] != "review.stack_changed" {
		t.Errorf("bus events %v; want the push's review.updated and review.stack_changed", got)
	}
	if len(own.events) != 0 {
		t.Errorf("the Server's own publisher got %d catch-up events", len(own.events))
	}
}
