package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/entitycache/entitycachetest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

const meEventsPath = "/api/v1/me/events"

// meFixture is a server for /api/v1/me/events with alice and bob, alice's
// private repo alice/mine, and a short recheck.
type meFixture struct {
	srv        *Server
	ts         *httptest.Server
	alice, bob users.User

	mu      sync.Mutex
	viewers []string // ULIDs the dashboard fn was called with
}

func newMeFixture(t *testing.T) *meFixture {
	t.Helper()
	alice, bob := aliceUser(), bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob}, []registry.Repo{{
		ID: repotest.ID("alice", "mine"), Namespace: "alice", Name: "mine", OwnerULID: alice.ULID,
		CreatedAt: "2026-05-19T00:00:00Z", Visibility: registry.VisibilityPrivate,
	}})
	srv.eventsRecheck = streamTestRecheck
	return &meFixture{srv: srv, ts: ts, alice: alice, bob: bob}
}

// create makes bob's repo ns/name with vis and returns its id.
func (f *meFixture) create(t *testing.T, ns, name string, vis registry.Visibility) string {
	t.Helper()
	id := repotest.ID(ns, name)
	if err := f.srv.repos.Create(context.Background(), registry.Repo{
		ID: id, Namespace: ns, Name: name, OwnerULID: f.bob.ULID,
		CreatedAt: "2026-05-19T00:00:00Z", Visibility: vis,
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// get reads ns/name from the registry, with its grants.
func (f *meFixture) get(t *testing.T, full string) registry.Repo {
	t.Helper()
	ns, name, _ := strings.Cut(full, "/")
	r, ok := f.srv.repos.Get(context.Background(), ns, name)
	if !ok {
		t.Fatalf("repo %s not found", full)
	}
	return *r
}

// show installs a dashboard fn that returns rs, in order, on every call.
func (f *meFixture) show(rs ...registry.Repo) {
	list := slices.Clone(rs)
	f.srv.WithDashboardRepos(func(_ context.Context, viewer *users.User) []registry.Repo {
		f.mu.Lock()
		if viewer != nil {
			f.viewers = append(f.viewers, viewer.ULID)
		} else {
			f.viewers = append(f.viewers, "")
		}
		f.mu.Unlock()
		return slices.Clone(list)
	})
}

func (f *meFixture) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.viewers)
}

// publish sends a repo event carrying marker on repo id's topic.
func (f *meFixture) publish(id, marker string) {
	f.srv.bus.Publish(events.Event{Name: "review.updated", Payload: []byte(`{"marker":"` + marker + `"}`)}, events.RepoTopic(id))
}

type sseEvent struct{ name, data string }

type meHello struct {
	Topics []string `json:"topics"`
	Capped *bool    `json:"capped"`
}

type mePayload struct {
	Marker string   `json:"marker"`
	Topics []string `json:"topics"`
}

// readSSE parses an event stream into events, closing the channel when
// the stream ends. Comment lines (heartbeats) are skipped.
func readSSE(ctx context.Context, body io.ReadCloser) <-chan sseEvent {
	ch := make(chan sseEvent, 64)
	go func() {
		defer body.Close()
		defer close(ch)
		sc := bufio.NewScanner(body)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		name, data := "", []string(nil)
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if name != "" || len(data) > 0 {
					if name == "" {
						name = "message"
					}
					select {
					case ch <- sseEvent{name: name, data: strings.Join(data, "\n")}:
					case <-ctx.Done():
						return
					}
				}
				name, data = "", nil
			case strings.HasPrefix(line, ":"):
			case strings.HasPrefix(line, "event:"):
				name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
	}()
	return ch
}

// open opens alice's (or whoever set signs in as) me stream, reads its
// hello, and returns the events that follow.
func (f *meFixture) open(t *testing.T, set func(*http.Request)) (<-chan sseEvent, meHello) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, "GET", f.ts.URL+meEventsPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	set(req)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		t.Fatalf("open me stream: status %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		res.Body.Close()
		t.Fatalf("open me stream: Content-Type %q; want text/event-stream", ct)
	}
	ch := readSSE(ctx, res.Body)
	ev := nextEvent(t, ch, "hello")
	if ev.name != "hello" {
		t.Fatalf("first event = %q; want hello", ev.name)
	}
	var h meHello
	if err := json.Unmarshal([]byte(ev.data), &h); err != nil {
		t.Fatalf("hello data %q: %v", ev.data, err)
	}
	return ch, h
}

// nextEvent waits for the stream's next event, failing if it ends or
// stays quiet for 5s.
func nextEvent(t *testing.T, ch <-chan sseEvent, what string) sseEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatalf("%s: stream ended", what)
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no event in 5s", what)
	}
	return sseEvent{}
}

// expectMarker reads the next event and checks it is the repo event with
// marker, tagged with the one topic repo:<full>.
func expectMarker(t *testing.T, ch <-chan sseEvent, marker, full string) {
	t.Helper()
	ev := nextEvent(t, ch, marker)
	var p mePayload
	if err := json.Unmarshal([]byte(ev.data), &p); err != nil {
		t.Fatalf("%s: data %q: %v", marker, ev.data, err)
	}
	if ev.name != "review.updated" || p.Marker != marker {
		t.Fatalf("next event = %s %s; want review.updated with marker %q", ev.name, ev.data, marker)
	}
	if want := []string{"repo:" + full}; !slices.Equal(p.Topics, want) {
		t.Fatalf("%s: topics = %v; want %v", marker, p.Topics, want)
	}
}

// awaitMeEnd waits for the stream to end, failing if it delivers an event
// first or stays open for 5s.
func awaitMeEnd(t *testing.T, ch <-chan sseEvent) {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if ok {
			t.Fatalf("stream delivered %s %s; want it closed", ev.name, ev.data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream still open after the caller's credential stopped signing in")
	}
}

// awaitDropped publishes on each of lostIDs and then on keepID, round
// after round, until a round's first event is keepID's. Three clean rounds
// in a row must follow: once dropped, a lost repo's events never come back,
// and the stream stays open.
func (f *meFixture) awaitDropped(t *testing.T, ch <-chan sseEvent, lostIDs []string, keepID, keepFull string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	clean := 0
	for i := 0; clean < 3; i++ {
		if time.Now().After(deadline) {
			t.Fatal("events on the lost repo still delivered 5s after the change")
		}
		for _, id := range lostIDs {
			f.publish(id, fmt.Sprintf("lost-%d", i))
		}
		keep := fmt.Sprintf("keep-%d", i)
		f.publish(keepID, keep)
		leaked := false
		for {
			ev := nextEvent(t, ch, keep)
			var p mePayload
			_ = json.Unmarshal([]byte(ev.data), &p)
			if p.Marker == keep {
				if want := []string{"repo:" + keepFull}; !slices.Equal(p.Topics, want) {
					t.Fatalf("%s: topics = %v; want %v", keep, p.Topics, want)
				}
				break
			}
			if clean > 0 {
				t.Fatalf("lost repo delivered %s %s after a clean round", ev.name, ev.data)
			}
			leaked = true
		}
		if leaked {
			clean = 0
		} else {
			clean++
		}
		time.Sleep(2 * streamTestRecheck)
	}
}

func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// An anonymous caller gets no stream, and the dashboard fn is not asked.
func TestMeEventsAnonymous(t *testing.T) {
	t.Parallel()
	f := newMeFixture(t)
	f.show(f.get(t, "alice/mine"))
	res, err := http.Get(f.ts.URL + meEventsPath)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous: status %d; want 401", res.StatusCode)
	}
	if got := f.calls(); len(got) != 0 {
		t.Fatalf("dashboard fn called %d times for an anonymous caller", len(got))
	}
}

// Without a dashboard fn the endpoint is not there.
func TestMeEventsNoDashboardFn(t *testing.T) {
	t.Parallel()
	f := newMeFixture(t)
	res := doAuthGET(t, f.ts, meEventsPath, aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("no dashboard fn: status %d; want 404", res.StatusCode)
	}
}

// A normal caller's hello lists their repos and says capped:false, and the
// dashboard fn is asked about that caller.
func TestMeEventsHelloNotCapped(t *testing.T) {
	t.Parallel()
	f := newMeFixture(t)
	f.create(t, "bob", "open", registry.VisibilityPublic)
	f.show(f.get(t, "alice/mine"), f.get(t, "bob/open"))
	_, h := f.open(t, bearer(aliceToken))
	if want := []string{"repo:alice/mine", "repo:bob/open"}; !sameSet(h.Topics, want) || len(h.Topics) != 2 {
		t.Fatalf("hello topics = %v; want %v", h.Topics, want)
	}
	if h.Capped == nil || *h.Capped {
		t.Fatalf("hello capped = %v; want present and false", h.Capped)
	}
	calls := f.calls()
	if len(calls) == 0 {
		t.Fatal("dashboard fn never called")
	}
	for _, u := range calls {
		if u != f.alice.ULID {
			t.Fatalf("dashboard fn called with viewer %q; want alice %q", u, f.alice.ULID)
		}
	}
}

// Repos the caller cannot read, repos with no id, and duplicates are left
// out of the stream, and events on a left-out repo are never delivered.
func TestMeEventsLeavesOutUnreadable(t *testing.T) {
	t.Parallel()
	f := newMeFixture(t)
	secretID := f.create(t, "bob", "secret", registry.VisibilityPrivate)
	openID := f.create(t, "bob", "open", registry.VisibilityPublic)
	open := f.get(t, "bob/open")
	noID := registry.Repo{Namespace: "bob", Name: "ghost", CreatedAt: "2026-05-19T00:00:00Z",
		Visibility: registry.VisibilityPublic}
	f.show(f.get(t, "bob/secret"), open, noID, open)
	ch, h := f.open(t, bearer(aliceToken))
	if want := []string{"repo:bob/open"}; !slices.Equal(h.Topics, want) {
		t.Fatalf("hello topics = %v; want %v", h.Topics, want)
	}
	if h.Capped == nil || *h.Capped {
		t.Fatalf("hello capped = %v; want false", h.Capped)
	}
	time.Sleep(5 * streamTestRecheck)
	f.publish(secretID, "hidden")
	f.publish("", "no-id")
	f.publish(openID, "shown")
	expectMarker(t, ch, "shown", "bob/open")
	// A sentinel on the readable repo comes next: nothing from the
	// unreadable one arrived late.
	f.publish(openID, "sentinel")
	expectMarker(t, ch, "sentinel", "bob/open")
}

// wireAcme makes the org acme, owned by bob with alice a member, and
// returns its member store.
func wireAcme(t *testing.T, f *meFixture) registry.OrgMemberStore {
	t.Helper()
	ctx := context.Background()
	orgNS := registry.NewOrgNamespacePostgresStore(f.srv.sqlDB)
	if err := orgNS.Add(ctx, registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", CreatedByULID: f.bob.ULID, CreatedAt: "2026-05-19T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	members := registry.NewOrgMemberPostgresStore(f.srv.sqlDB)
	for _, m := range []registry.OrgMember{
		{OrgHandle: "acme", UserULID: f.bob.ULID, Role: registry.OrgRoleOwner, CreatedAt: "2026-05-19T00:00:00Z"},
		{OrgHandle: "acme", UserULID: f.alice.ULID, Role: registry.OrgRoleMember, CreatedAt: "2026-05-19T00:00:00Z"},
	} {
		if err := members.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	f.srv.WithOrgNamespaces(orgNS)
	f.srv.WithOrgMembers(registry.MemoizedOrgMembers(registry.CachedOrgMembers(members, entitycachetest.Start(t, f.srv.sqlDB))))
	return members
}

// A repo the caller stops being able to follow mid-stream is dropped:
// its events stop and the stream stays open for the rest.
func TestMeEventsDropsLostRepo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		ns    string
		repo  string
		vis   registry.Visibility
		grant bool // alice holds a read grant
		org   bool // ns is the org acme, alice a member
		admin bool // alice is a site admin, her only access
		// change takes the repo away and returns any other repo ids whose
		// events must not be delivered either.
		change func(t *testing.T, f *meFixture, members registry.OrgMemberStore) []string
	}{
		{name: "grant removed", ns: "bob", repo: "secret", vis: registry.VisibilityPrivate, grant: true,
			change: func(t *testing.T, f *meFixture, _ registry.OrgMemberStore) []string {
				if _, err := f.srv.repos.RemoveGrant(ctx, "bob", "secret", f.alice.ULID); err != nil {
					t.Fatal(err)
				}
				return nil
			}},
		{name: "made private", ns: "bob", repo: "open", vis: registry.VisibilityPublic,
			change: func(t *testing.T, f *meFixture, _ registry.OrgMemberStore) []string {
				if err := f.srv.repos.SetVisibility(ctx, "bob", "open", registry.VisibilityPrivate); err != nil {
					t.Fatal(err)
				}
				return nil
			}},
		{name: "org membership removed", ns: "acme", repo: "app", vis: registry.VisibilityPrivate, org: true,
			change: func(t *testing.T, f *meFixture, members registry.OrgMemberStore) []string {
				if err := members.Remove(ctx, "acme", f.alice.ULID); err != nil {
					t.Fatal(err)
				}
				return nil
			}},
		{name: "admin rights removed", ns: "bob", repo: "private", vis: registry.VisibilityPrivate, admin: true,
			change: func(t *testing.T, f *meFixture, _ registry.OrgMemberStore) []string {
				no := false
				if _, err := f.srv.users.SetAccess(ctx, f.alice.ULID, users.AccessChange{Admin: &no}); err != nil {
					t.Fatal(err)
				}
				return nil
			}},
		{name: "renamed", ns: "bob", repo: "moving", vis: registry.VisibilityPrivate, grant: true,
			change: func(t *testing.T, f *meFixture, _ registry.OrgMemberStore) []string {
				if err := f.srv.repos.Rename(ctx, repotest.ID("bob", "moving"), "moved", time.Now().UTC().Format(time.RFC3339)); err != nil {
					t.Fatal(err)
				}
				return nil
			}},
		{name: "deleted", ns: "bob", repo: "gone", vis: registry.VisibilityPrivate, grant: true,
			change: func(t *testing.T, f *meFixture, _ registry.OrgMemberStore) []string {
				if err := f.srv.repos.Delete(ctx, "bob", "gone"); err != nil {
					t.Fatal(err)
				}
				return nil
			}},
		{name: "deleted and created again", ns: "bob", repo: "again", vis: registry.VisibilityPrivate, grant: true,
			change: func(t *testing.T, f *meFixture, _ registry.OrgMemberStore) []string {
				if err := f.srv.repos.Delete(ctx, "bob", "again"); err != nil {
					t.Fatal(err)
				}
				// The new repo under the name is public, so alice reads
				// it: it is still another repo.
				newID := repotest.ID("bob", "again-new")
				if err := f.srv.repos.Create(ctx, registry.Repo{
					ID: newID, Namespace: "bob", Name: "again", OwnerULID: f.bob.ULID,
					CreatedAt: "2026-05-20T00:00:00Z", Visibility: registry.VisibilityPublic,
				}); err != nil {
					t.Fatal(err)
				}
				return []string{newID}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newMeFixture(t)
			var members registry.OrgMemberStore
			if tc.org {
				members = wireAcme(t, f)
			}
			if tc.admin {
				// bob stays an admin, so alice is never the last one.
				yes := true
				for _, u := range []users.User{f.bob, f.alice} {
					if _, err := f.srv.users.SetAccess(ctx, u.ULID, users.AccessChange{Admin: &yes}); err != nil {
						t.Fatal(err)
					}
				}
			}
			id := f.create(t, tc.ns, tc.repo, tc.vis)
			if tc.grant {
				if err := f.srv.repos.SetGrant(ctx, tc.ns, tc.repo, f.alice.ULID, registry.RoleRead, f.bob.ULID); err != nil {
					t.Fatal(err)
				}
			}
			full := tc.ns + "/" + tc.repo
			f.show(f.get(t, full), f.get(t, "alice/mine"))
			ch, h := f.open(t, bearer(aliceToken))
			if want := []string{"repo:" + full, "repo:alice/mine"}; !sameSet(h.Topics, want) || len(h.Topics) != 2 {
				t.Fatalf("hello topics = %v; want %v", h.Topics, want)
			}
			// A few rechecks pass while access holds.
			time.Sleep(5 * streamTestRecheck)
			f.publish(id, "before")
			expectMarker(t, ch, "before", full)
			lost := append([]string{id}, tc.change(t, f, members)...)
			f.awaitDropped(t, ch, lost, repotest.ID("alice", "mine"), "alice/mine")
		})
	}
}

// The stream ends once the caller's credential stops signing in as them.
func TestMeEventsEndsWhenCredentialEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		cookie bool
		revoke func(t *testing.T, f *meFixture, sid string)
	}{
		{name: "device token revoked",
			revoke: func(t *testing.T, f *meFixture, _ string) {
				d, ok := f.srv.devices.ByTokenHash(ctx, auth.HashToken(aliceToken))
				if !ok {
					t.Fatal("alice's device not found")
				}
				if err := f.srv.devices.Delete(ctx, d.ULID); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "signed out", cookie: true,
			revoke: func(t *testing.T, f *meFixture, sid string) {
				if err := f.srv.sessions.Delete(ctx, sid); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "user disabled",
			revoke: func(t *testing.T, f *meFixture, _ string) {
				disabled := true
				if _, err := f.srv.users.SetAccess(ctx, f.alice.ULID, users.AccessChange{Disabled: &disabled}); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newMeFixture(t)
			f.show(f.get(t, "alice/mine"))
			set := bearer(aliceToken)
			sid := "me-stream-session-" + f.alice.ULID
			if tc.cookie {
				f.srv.sessions.Put(ctx, sid, sessions.Session{UserULID: f.alice.ULID, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now()})
				set = func(r *http.Request) {
					r.Header.Set("Accept", "text/event-stream")
					r.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
				}
			}
			ch, _ := f.open(t, set)
			time.Sleep(5 * streamTestRecheck)
			f.publish(repotest.ID("alice", "mine"), "before")
			expectMarker(t, ch, "before", "alice/mine")
			tc.revoke(t, f, sid)
			awaitMeEnd(t, ch)
		})
	}
}

// At most maxUserEventRepos repos are followed, in the dashboard fn's
// order; hello says capped, and the rest get no events.
func TestMeEventsCap(t *testing.T) {
	t.Parallel()
	const n = 105
	f := newMeFixture(t)
	var names []string
	var shown []registry.Repo
	for i := range n {
		name := fmt.Sprintf("r%03d", i)
		f.create(t, "bob", name, registry.VisibilityPublic)
		names = append(names, "bob/"+name)
		shown = append(shown, f.get(t, "bob/"+name))
	}
	f.show(shown...)
	ch, h := f.open(t, bearer(aliceToken))
	if maxUserEventRepos != 100 {
		t.Fatalf("maxUserEventRepos = %d; this test assumes 100", maxUserEventRepos)
	}
	var want []string
	for _, full := range names[:100] {
		want = append(want, "repo:"+full)
	}
	if len(h.Topics) != 100 || !sameSet(h.Topics, want) {
		t.Fatalf("hello lists %d topics; want the first 100 of the fn's order (got %v)", len(h.Topics), h.Topics)
	}
	if h.Capped == nil || !*h.Capped {
		t.Fatalf("hello capped = %v; want true", h.Capped)
	}
	time.Sleep(5 * streamTestRecheck)
	for _, full := range names[100:] {
		f.publish(repotest.ID("bob", strings.TrimPrefix(full, "bob/")), "over-cap")
	}
	f.publish(repotest.ID("bob", "r000"), "first")
	expectMarker(t, ch, "first", "bob/r000")
	f.publish(repotest.ID("bob", "r099"), "hundredth")
	expectMarker(t, ch, "hundredth", "bob/r099")
}
