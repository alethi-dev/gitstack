package issues_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/httptracker"
	"github.com/alethi-dev/gitstack/internal/server/connect/httptracker/fakeadapter"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// outsideFixture is closesFixture with an HTTP tracker kind beside "num",
// calling a fake adapter on this machine.
type outsideFixture struct {
	*closesFixture
	fake *fakeadapter.Fake
	url  string
}

func newOutsideFixture(t *testing.T) *outsideFixture {
	t.Helper()
	f := &outsideFixture{closesFixture: newClosesFixture(t)}
	f.fake = fakeadapter.New("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.fake.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	f.url = srv.URL + "/gitstack"
	ht := httptracker.Tracker{PublicURL: "https://gitstack.test", Sender: webhook.Sender{AllowPrivate: true, AllowLoopback: true}}
	f.svc = issues.New(f.sqlDB, f.sqlDB, f.ints, connect.Trackers{"num": f.gh, httptracker.Kind: ht}).
		WithClock(func() time.Time { return f.now }).
		WithCloses(f.stack, func(_ context.Context, id string) (*registry.Repo, bool) { return &f.rec, id == f.rec.ID })
	return f
}

func (f *outsideFixture) connect(t *testing.T) issues.Connected {
	t.Helper()
	got, err := f.svc.Connect(context.Background(), f.rec, httptracker.Kind, map[string]string{
		issues.FieldPrefix: "ENG-", "name": "Linear", "url": f.url, "key_pattern": fakeadapter.KeyPattern,
	}, "01OWNER")
	if err != nil {
		t.Fatal(err)
	}
	f.fake.SetSecret(got.Secret)
	return got
}

func TestConnectRefusals(t *testing.T) {
	f := newOutsideFixture(t)
	ctx := context.Background()
	for name, c := range map[string]struct {
		values map[string]string
		field  string
	}{
		"no prefix":     {map[string]string{"name": "Linear", "url": f.url, "key_pattern": "[0-9]+"}, issues.FieldPrefix},
		"taken prefix":  {map[string]string{issues.FieldPrefix: "#", "name": "Linear", "url": f.url, "key_pattern": "[0-9]+"}, issues.FieldPrefix},
		"review prefix": {map[string]string{issues.FieldPrefix: "R", "name": "Linear", "url": f.url, "key_pattern": "[0-9]+"}, issues.FieldPrefix},
		"bad pattern":   {map[string]string{issues.FieldPrefix: "ENG-", "name": "Linear", "url": f.url, "key_pattern": "("}, "key_pattern"},
		"no name":       {map[string]string{issues.FieldPrefix: "ENG-", "url": f.url, "key_pattern": "[0-9]+"}, "name"},
	} {
		_, err := f.svc.Connect(ctx, f.rec, httptracker.Kind, c.values, "01OWNER")
		var ce *issues.ConfigError
		if !errors.As(err, &ce) || ce.Field != c.field {
			t.Errorf("%s: Connect = %v, want a refusal of %s", name, err, c.field)
		}
	}
	if _, err := f.svc.Connect(ctx, f.rec, "num", map[string]string{issues.FieldPrefix: "N"}, "01OWNER"); err == nil {
		t.Error("connected a kind with no connect form")
	}
	f.connect(t)
	_, err := f.svc.Connect(ctx, f.rec, httptracker.Kind, map[string]string{
		issues.FieldPrefix: "OPS-", "name": "Linear", "url": f.url, "key_pattern": "[0-9]+"}, "01OWNER")
	var ce *issues.ConfigError
	if !errors.As(err, &ce) || ce.Field != "url" {
		t.Errorf("a second connect to the same URL = %v", err)
	}
}

// A push naming an outside issue queues its Link, and a land that
// completes the stack its Close; both reach the adapter, signed.
func TestOutsideTrackerLinksAndCloses(t *testing.T) {
	f := newOutsideFixture(t)
	ctx := context.Background()
	got := f.connect(t)
	key := f.fake.Add("Refunds round the wrong way", "open")

	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"ENG-" + key, "#7"}, issues.Pusher{ULID: "01ALICE", ReviewID: "R2"})
	f.svc.DeliverDue(ctx)
	links := f.fake.Calls(httptracker.OpLink)
	if len(links) != 1 || links[0].Key != key || links[0].Stack.Branch != "feat" || links[0].Stack.Review != "R2" ||
		links[0].Integration != got.ID {
		t.Fatalf("link calls = %+v", links)
	}
	// Linking again (a later push naming it still) delivers nothing more.
	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"ENG-" + key}, issues.Pusher{})
	f.svc.DeliverDue(ctx)
	if n := len(f.fake.Calls(httptracker.OpLink)); n != 1 {
		t.Errorf("link calls after a second push = %d, want 1", n)
	}

	f.stack.rows = []string{"R1", "R2"}
	f.stack.reviews = []store.Review{review("R1", 1, store.StatusLanded), review("R2", 2, store.StatusLanded)}
	f.complete()
	closes := f.fake.Calls(httptracker.OpClose)
	if len(closes) != 1 || closes[0].Key != key || len(closes[0].Landed) != 2 {
		t.Fatalf("close calls = %+v", closes)
	}
	if iss, _, _ := f.fake.Issue(key); iss.State != "closed" {
		t.Errorf("issue after the land = %+v", iss)
	}
	var link, closed bool
	for _, c := range f.closes(t) {
		if c.IntegrationID != got.ID {
			continue
		}
		if (c.Op == issues.OpLink) != c.Link || (c.Link && c.Completion != "") || (!c.Link && (c.Op != issues.OpClose || c.Completion != "R1,R2")) {
			t.Errorf("queued call = %+v: a link has op link and no completion, a close op close and the landed reviews", c)
		}
		link = link || (c.Link && c.State == issues.CloseDone)
		closed = closed || (!c.Link && c.State == issues.CloseDone)
	}
	if !link || !closed {
		t.Errorf("queue = %+v, want a delivered link and close", f.closes(t))
	}
	if gh := f.gh.closes(); len(gh) != 1 {
		t.Errorf("the num tracker's closes = %q", gh)
	}
}

// A link the adapter refuses is retried; one it has no issue for fails at
// once; a refused signature marks the tracker broken.
func TestOutsideLinkFailures(t *testing.T) {
	f := newOutsideFixture(t)
	ctx := context.Background()
	got := f.connect(t)
	key := f.fake.Add("one", "open")

	f.fake.Fail(http.StatusBadGateway)
	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"ENG-" + key}, issues.Pusher{})
	f.svc.DeliverDue(ctx)
	if c := f.closes(t)[0]; !c.Link || c.State != issues.ClosePending || c.LastError == "" {
		t.Fatalf("after a 502: %+v", c)
	}
	f.fake.Fail(0)
	f.now = f.now.Add(time.Hour)
	f.svc.DeliverDue(ctx)
	if c := f.closes(t)[0]; c.State != issues.CloseDone {
		t.Fatalf("after the retry: %+v", c)
	}

	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"ENG-999"}, issues.Pusher{})
	f.svc.DeliverDue(ctx)
	for _, c := range f.closes(t) {
		if c.Key == "999" && c.State != issues.CloseFailed {
			t.Errorf("a link to a missing issue: %+v, want failed", c)
		}
	}

	f.fake.Fail(http.StatusUnauthorized)
	f.svc.LinkFixes(ctx, f.rec, "other", []string{"ENG-" + key}, issues.Pusher{})
	f.svc.DeliverDue(ctx)
	in, _, _ := f.ints.Get(ctx, got.ID)
	if in.Status != integrations.StatusBroken {
		t.Errorf("status after a 401 = %q, want broken", in.Status)
	}
	// A check that passes once the adapter has the secret mends it.
	f.fake.Fail(0)
	if err := f.svc.Check(ctx, f.rec, got.ID); err != nil {
		t.Fatal(err)
	}
	if in, _, _ = f.ints.Get(ctx, got.ID); in.Status != integrations.StatusActive {
		t.Errorf("status after a passing check = %q, want active", in.Status)
	}
}

// A failing or slow adapter shows as unavailable, by its name, and the
// repo's other trackers still list.
func TestOutsideTrackerUnavailable(t *testing.T) {
	f := newOutsideFixture(t)
	ctx := context.Background()
	f.connect(t)
	f.fake.Add("one", "open")
	page, err := f.svc.List(ctx, f.rec, issues.ListQuery{CanWrite: true})
	if err != nil || len(page.Items) != 1 || page.Items[0].Source.Label() != "Linear" || len(page.Unavailable) != 0 {
		t.Fatalf("list = %+v, %v", page, err)
	}
	f.fake.Slow(issues.SourceTimeout + time.Second)
	start := time.Now()
	page, err = f.svc.List(ctx, f.rec, issues.ListQuery{CanWrite: true})
	if err != nil || len(page.Unavailable) != 1 || page.Unavailable[0] != "Linear" || len(page.Items) != 0 {
		t.Fatalf("slow list = %+v, %v", page, err)
	}
	if d := time.Since(start); d > issues.SourceTimeout+time.Second {
		t.Errorf("a slow adapter held the list %v", d)
	}
	f.fake.Slow(0)
	f.fake.Fail(http.StatusInternalServerError)
	if page, err := f.svc.List(ctx, f.rec, issues.ListQuery{CanWrite: true}); err != nil || len(page.Unavailable) != 1 {
		t.Fatalf("failing list = %+v, %v", page, err)
	}
	src, _, _ := f.svc.Source(ctx, f.rec, httptracker.Kind)
	if err := f.svc.Check(ctx, f.rec, src.In.ID); err == nil {
		t.Error("Check of a failing adapter passed")
	}
	f.fake.Fail(0)
	if err := f.svc.Check(ctx, f.rec, src.In.ID); err != nil {
		t.Errorf("Check = %v", err)
	}
}

// Outside issues show only to writers on a public repo unless the row
// says public.
func TestOutsideTrackerVisibility(t *testing.T) {
	f := newOutsideFixture(t)
	ctx := context.Background()
	got := f.connect(t)
	pub := f.rec
	pub.Visibility = registry.VisibilityPublic
	srcs, _ := f.svc.VisibleSources(ctx, pub, false)
	for _, s := range srcs {
		if s.In.ID == got.ID {
			t.Fatal("a reader sees the outside tracker by default")
		}
	}
	if err := f.svc.Configure(ctx, f.rec, got.ID, issues.Config{Prefixes: []string{"ENG-"}, Public: "true"}); err != nil {
		t.Fatal(err)
	}
	srcs, _ = f.svc.VisibleSources(ctx, pub, false)
	seen := false
	for _, s := range srcs {
		seen = seen || s.In.ID == got.ID
	}
	if !seen {
		t.Error("public: true did not show it")
	}
}

func TestRemoveOutsideTracker(t *testing.T) {
	f := newOutsideFixture(t)
	ctx := context.Background()
	got := f.connect(t)
	if err := f.svc.Remove(ctx, f.rec, f.tracker.ID); !errors.Is(err, issues.ErrNotConnectable) {
		t.Errorf("Remove of a tracker with no connect form = %v", err)
	}
	f.svc.LinkFixes(ctx, f.rec, "feat", []string{"ENG-5"}, issues.Pusher{})
	if err := f.svc.Remove(ctx, f.rec, got.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.ints.Get(ctx, got.ID); ok {
		t.Error("the row is still there")
	}
	if refs, _ := f.svc.BranchRefs(ctx, f.rec, "feat"); len(refs) != 0 {
		t.Errorf("links after Remove = %v", refs)
	}
}
