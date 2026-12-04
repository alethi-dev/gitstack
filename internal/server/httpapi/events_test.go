package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// sseFrame is one parsed text/event-stream frame.
type sseFrame struct {
	name string
	data map[string]any
}

// eventsTestServer serves handleEvents for joel/demo (id demoID) over a
// real HTTP server, so the tests read the stream the way a browser would.
func eventsTestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	srv := &Server{bus: events.New(), shutdown: make(chan struct{})}
	return srv, eventsTestServerFor(t, srv, demoID)
}

// eventsTestServerFor serves srv's handleEvents for a repo named joel/demo
// whose id is id.
func eventsTestServerFor(t *testing.T, srv *Server, id string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), ctxKeyRepo, &registry.Repo{
			ID:        id,
			Namespace: "joel",
			Name:      "demo",
		}))
		srv.handleEvents(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

// openEvents GETs the stream with query q. On a 200 it returns a channel
// of frames; otherwise it returns the status and body.
func openEvents(t *testing.T, ts *httptest.Server, q string) (<-chan sseFrame, int, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, "GET", ts.URL+"/events?"+q, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return nil, res.StatusCode, string(b)
	}
	out := make(chan sseFrame, 16)
	go func() {
		defer res.Body.Close()
		defer close(out)
		sc := bufio.NewScanner(res.Body)
		var f sseFrame
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if f.name != "" {
					out <- f
				}
				f = sseFrame{}
			case strings.HasPrefix(line, "event: "):
				f.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &f.data)
			}
		}
	}()
	return out, http.StatusOK, ""
}

func nextFrame(t *testing.T, ch <-chan sseFrame) sseFrame {
	t.Helper()
	select {
	case f, ok := <-ch:
		if !ok {
			t.Fatal("stream closed")
		}
		return f
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for an SSE frame")
	}
	return sseFrame{}
}

func frameTopics(f sseFrame) []string {
	raw, _ := f.data["topics"].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

func publish(srv *Server, name, payload string, topics ...string) {
	srv.bus.Publish(events.Event{Name: name, Payload: []byte(payload)}, topics...)
}

// The client's names for joel/demo's topics, which tag the events a
// stream delivers, and the bus topics they subscribe to, keyed by the
// repo's id.
const (
	reviewR1   = "review:joel/demo:R1"
	branchFeat = "branch:joel/demo:feat"
)

var (
	demoID        = repotest.ID("joel", "demo")
	busReviewR1   = events.ReviewTopic(demoID, "R1")
	busBranchFeat = events.BranchTopic(demoID, "feat")
)

func TestEventsCombinedStreamDeliversEachTopic(t *testing.T) {
	t.Parallel()
	srv, ts := eventsTestServer(t)
	ch, status, body := openEvents(t, ts, "review=R1&branch=feat")
	if status != http.StatusOK {
		t.Fatalf("status = %d; body %s", status, body)
	}

	hello := nextFrame(t, ch)
	if hello.name != "hello" {
		t.Fatalf("first frame = %q; want hello", hello.name)
	}
	if got := frameTopics(hello); !slices.Equal(got, []string{reviewR1, branchFeat}) {
		t.Errorf("hello topics = %v", got)
	}

	// A review-only event, a branch-only event (a sibling review), an
	// unrelated review, and an event on both: each subscribed event arrives
	// once, in order, tagged with the topics it matched, payload fields
	// intact; the unrelated one never arrives.
	publish(srv, "comment.created", `{"review_id":"R1"}`, busReviewR1)
	publish(srv, "lgtm.given", `{"review_id":"R2"}`, events.ReviewTopic(demoID, "R2"), busBranchFeat)
	publish(srv, "lgtm.given", `{"review_id":"R3"}`, events.ReviewTopic(demoID, "R3"))
	publish(srv, "review.updated", `{"review_id":"R1","patchset":2}`, busReviewR1, busBranchFeat)

	want := []struct {
		name   string
		review string
		topics []string
	}{
		{"comment.created", "R1", []string{reviewR1}},
		{"lgtm.given", "R2", []string{branchFeat}},
		{"review.updated", "R1", []string{reviewR1, branchFeat}},
	}
	for _, w := range want {
		f := nextFrame(t, ch)
		if f.name != w.name || f.data["review_id"] != w.review {
			t.Fatalf("frame = %s %v; want %s for %s", f.name, f.data, w.name, w.review)
		}
		if got := frameTopics(f); !slices.Equal(got, w.topics) {
			t.Errorf("%s topics = %v; want %v", w.name, got, w.topics)
		}
	}
}

// repo=1 subscribes to the repo topic: events published there arrive
// whatever review or branch they concern, and another repo's never do.
func TestEventsRepoTopic(t *testing.T) {
	t.Parallel()
	srv, ts := eventsTestServer(t)
	ch, status, body := openEvents(t, ts, "repo=1")
	if status != http.StatusOK {
		t.Fatalf("status = %d; body %s", status, body)
	}
	repoTopic := "repo:joel/demo"
	if got := frameTopics(nextFrame(t, ch)); !slices.Equal(got, []string{repoTopic}) {
		t.Fatalf("hello topics = %v", got)
	}
	publish(srv, "lgtm.given", `{"review_id":"R7"}`, events.ReviewTopic(demoID, "R7"), events.RepoTopic(repotest.ID("joel", "other")))
	publish(srv, "lgtm.given", `{"review_id":"R2"}`, events.ReviewTopic(demoID, "R2"), events.RepoTopic(demoID))
	f := nextFrame(t, ch)
	if f.name != "lgtm.given" || f.data["review_id"] != "R2" {
		t.Fatalf("frame = %s %v; want lgtm.given for R2", f.name, f.data)
	}
	if got := frameTopics(f); !slices.Equal(got, []string{repoTopic}) {
		t.Errorf("topics = %v", got)
	}
}

func TestEventsSingleParamFormsStillWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		q          string
		topic, bus string
	}{
		{"review=R1", reviewR1, busReviewR1},
		{"review=r1", reviewR1, busReviewR1},
		{"branch=feat", branchFeat, busBranchFeat},
		// A contributor's lane: its review page subscribes to the lane's
		// stack key, which its events are published on.
		{"branch=%4001HPABCDEFGHJKMNPQRSTVWXYZ%2Ffix", "branch:joel/demo:@01HPABCDEFGHJKMNPQRSTVWXYZ/fix", events.BranchTopic(demoID, "@01HPABCDEFGHJKMNPQRSTVWXYZ/fix")},
	} {
		t.Run(tc.q, func(t *testing.T) {
			srv, ts := eventsTestServer(t)
			ch, status, body := openEvents(t, ts, tc.q)
			if status != http.StatusOK {
				t.Fatalf("status = %d; body %s", status, body)
			}
			hello := nextFrame(t, ch)
			if hello.name != "hello" || !slices.Equal(frameTopics(hello), []string{tc.topic}) {
				t.Fatalf("hello = %s %v; want topics [%s]", hello.name, hello.data, tc.topic)
			}
			publish(srv, "comment.created", `{"review_id":"R1"}`, tc.bus)
			f := nextFrame(t, ch)
			if f.name != "comment.created" || f.data["review_id"] != "R1" {
				t.Fatalf("frame = %s %v", f.name, f.data)
			}
			if got := frameTopics(f); !slices.Equal(got, []string{tc.topic}) {
				t.Errorf("topics = %v", got)
			}
		})
	}
}

// A stream opened on a repo hears that repo only: a repo deleted and
// created again under the same name gets a new id, and its events do not
// reach a stream the old one's page opened.
func TestEventsRecreatedRepoGetsNoOldStream(t *testing.T) {
	t.Parallel()
	srv, oldTS := eventsTestServer(t)
	newID := repotest.ID("joel", "demo-recreated")
	newTS := eventsTestServerFor(t, srv, newID)

	oldCh, status, body := openEvents(t, oldTS, "review=R1&branch=feat&repo=1")
	if status != http.StatusOK {
		t.Fatalf("status = %d; body %s", status, body)
	}
	nextFrame(t, oldCh)
	newCh, status, body := openEvents(t, newTS, "review=R1")
	if status != http.StatusOK {
		t.Fatalf("status = %d; body %s", status, body)
	}
	nextFrame(t, newCh)

	// The new repo's R1 changes: its stream hears it, tagged with the
	// same name the old stream uses, and the old stream does not.
	publish(srv, "review.updated", `{"review_id":"R1","patchset":1}`,
		events.ReviewTopic(newID, "R1"), events.BranchTopic(newID, "feat"), events.RepoTopic(newID))
	if f := nextFrame(t, newCh); f.name != "review.updated" || !slices.Equal(frameTopics(f), []string{reviewR1}) {
		t.Fatalf("new repo's stream: frame = %s %v", f.name, f.data)
	}
	// The old repo's own event still arrives, and is the next frame.
	publish(srv, "comment.created", `{"review_id":"R1"}`, busReviewR1)
	if f := nextFrame(t, oldCh); f.name != "comment.created" {
		t.Fatalf("old repo's stream heard %s %v; want only its own comment.created", f.name, f.data)
	}
}

// A stream ends at its lifetime, and the reconnect the browser makes then
// is served as a new stream: hello, then events.
func TestEventStreamEndsAtItsLifetime(t *testing.T) {
	t.Parallel()
	srv := &Server{bus: events.New(), shutdown: make(chan struct{}), eventsMaxAge: 50 * time.Millisecond}
	ts := eventsTestServerFor(t, srv, demoID)
	ch, status, body := openEvents(t, ts, "review=R1")
	if status != http.StatusOK {
		t.Fatalf("status = %d; body %s", status, body)
	}
	nextFrame(t, ch)
	select {
	case f, ok := <-ch:
		if ok {
			t.Fatalf("frame %s before the stream ended", f.name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream outlived its lifetime")
	}

	ch, status, body = openEvents(t, ts, "review=R1")
	if status != http.StatusOK {
		t.Fatalf("reconnect: status = %d; body %s", status, body)
	}
	if f := nextFrame(t, ch); f.name != "hello" {
		t.Fatalf("reconnect: first frame = %q; want hello", f.name)
	}
	publish(srv, "comment.created", `{"review_id":"R1"}`, busReviewR1)
	if f := nextFrame(t, ch); f.name != "comment.created" {
		t.Fatalf("reconnect: frame = %q; want comment.created", f.name)
	}
}

// A stream's lifetime is the max age less up to a tenth of it.
func TestEventsLifetimeSpread(t *testing.T) {
	t.Parallel()
	for _, s := range []*Server{{}, {eventsMaxAge: 10 * time.Minute}} {
		maxAge := s.eventsMaxAge
		if maxAge == 0 {
			maxAge = defaultEventsMaxAge
		}
		for range 100 {
			if got := s.eventsLifetime(); got > maxAge || got <= maxAge-maxAge/10 {
				t.Fatalf("lifetime %v outside (%v, %v]", got, maxAge-maxAge/10, maxAge)
			}
		}
	}
}

// Every topic on a combined stream passes the check it would pass alone,
// and one bad topic rejects the whole request.
func TestEventsRejectsBadTopics(t *testing.T) {
	t.Parallel()
	_, ts := eventsTestServer(t)
	for _, tc := range []struct {
		q    string
		code string
	}{
		{"", "invalid_review"},
		{"review=&branch=", "invalid_review"},
		{"review=garbage", "invalid_review"},
		{"review=garbage&branch=feat", "invalid_review"},
		{"review=R1&review=garbage", "invalid_review"},
		{"branch=../etc/passwd", "invalid_branch"},
		{"review=R1&branch=../etc/passwd", "invalid_branch"},
		{"review=R1&branch=feat&branch=a%20b", "invalid_branch"},
		{"branch=%40nobody", "invalid_branch"},
		{"branch=%4001HPABCDEFGHJKMNPQRSTVWXYZ%2F..%2Fx", "invalid_branch"},
	} {
		t.Run(tc.q, func(t *testing.T) {
			_, status, body := openEvents(t, ts, tc.q)
			if status != http.StatusBadRequest || !strings.Contains(body, tc.code) {
				t.Fatalf("status = %d body %s; want 400 %s", status, body, tc.code)
			}
		})
	}
}

func TestEventsTopicBound(t *testing.T) {
	t.Parallel()
	_, ts := eventsTestServer(t)
	query := func(n int) string {
		parts := make([]string, 0, n)
		for i := 1; i <= n; i++ {
			parts = append(parts, "review=R"+string(rune('0'+i)))
		}
		return strings.Join(parts, "&")
	}

	ch, status, body := openEvents(t, ts, query(maxEventTopics))
	if status != http.StatusOK {
		t.Fatalf("%d topics: status = %d; body %s", maxEventTopics, status, body)
	}
	if got := frameTopics(nextFrame(t, ch)); len(got) != maxEventTopics {
		t.Errorf("hello topics = %v", got)
	}

	_, status, body = openEvents(t, ts, query(maxEventTopics+1))
	if status != http.StatusBadRequest || !strings.Contains(body, "too_many_topics") {
		t.Fatalf("%d topics: status = %d body %s; want 400 too_many_topics", maxEventTopics+1, status, body)
	}

	// Repeats collapse before the bound applies.
	ch, status, body = openEvents(t, ts, query(maxEventTopics)+"&review=R1&review=r1")
	if status != http.StatusOK {
		t.Fatalf("repeats: status = %d; body %s", status, body)
	}
	if got := frameTopics(nextFrame(t, ch)); len(got) != maxEventTopics {
		t.Errorf("hello topics with repeats = %v", got)
	}
}

func TestTagEventTopicsLeavesNonObjectsAlone(t *testing.T) {
	t.Parallel()
	for _, in := range []string{`[1,2]`, `"x"`, `null`, `not json`, ``} {
		if got := string(tagEventTopics([]byte(in), []string{reviewR1})); got != in {
			t.Errorf("tagEventTopics(%q) = %q", in, got)
		}
	}
	if got := string(tagEventTopics([]byte(`{"a":1}`), nil)); got != `{"a":1}` {
		t.Errorf("no topics: got %q", got)
	}
}
