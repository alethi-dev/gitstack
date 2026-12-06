package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// branchRe matches the chars git allows in branch names. The handler
// additionally rejects ".." path-traversal segments, since this class
// alone accepts "../etc/passwd".
var branchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// validTopicBranch reports whether branch may name a branch topic: a
// branch name, or a contributor's lane ("@<owner>/<branch>"), the stack
// key a lane review's page subscribes to and its events are published on.
func validTopicBranch(branch string) bool {
	if strings.Contains(branch, "..") {
		return false
	}
	if refs.IsLaneKey(branch) {
		_, err := refs.ParseStackKey(branch)
		return err == nil
	}
	return branchRe.MatchString(branch)
}

// maxEventTopics bounds how many topics one stream may carry. A review
// page needs two (its review and its branch); the headroom is for pages
// that watch a few reviews at once, not for open-ended fan-in.
const maxEventTopics = 8

// handleEvents serves text/event-stream for review- and branch-scoped
// notifications. One stream carries any mix of topics on the repo:
//
//	GET /api/v1/repos/{ns}/{name}/events?review=R<n>
//	GET /api/v1/repos/{ns}/{name}/events?branch=<branch>
//	GET /api/v1/repos/{ns}/{name}/events?review=R<n>&branch=<branch>
//	GET /api/v1/repos/{ns}/{name}/events?repo=1
//
// review and branch may each repeat, up to maxEventTopics topics in all.
// repo=1 subscribes to the repo topic, which carries every review and
// branch event on the repo (the stacks list page watches it).
// Every topic passes the same validation it would alone, and one bad topic
// rejects the whole request. Browsers cap HTTP/1.1 connections per host,
// so a page shares one stream across all its topics (#273).
//
// On connect, the client receives a `hello` event with the resolved
// subscription params. Subsequent events arrive as the bus dispatches
// them, each JSON payload tagged with a "topics" list naming the
// subscribed topics it matched. The client names topics by the repo's
// name ("review:<ns>/<name>:R<n>"), the bus by the repo's id
// (events.ReviewTopic), so a stream opened on a repo hears that repo
// only, never one created later under the same name. Connection lifetime
// is the caller's HTTP request context or server shutdown; disconnect
// releases the bus subscription. The stream also ends once its caller can
// no longer read the repo, which it checks every eventsRecheckEvery
// (streamReadable), and at its lifetime (eventsLifetime), after which
// the browser reconnects.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	repoRec := ctxRepo(r)
	repoQual := repoRec.Namespace + "/" + repoRec.Name
	if repoRec.ID == "" {
		writeErr(w, 500, "internal", "repo has no id")
		return
	}

	topics, helloPayload, ok := parseEventTopics(w, r.URL.Query(), repoRec.ID, repoQual)
	if !ok {
		return
	}
	s.serveEventStream(w, r, eventStream{
		topics: topics,
		hello:  helloPayload,
		recheck: func(topics []streamTopic) ([]streamTopic, bool) {
			return topics, s.streamReadable(r, repoRec)
		},
	})
}

// eventStream is what one open event stream follows: its topics, the
// hello it opens with, and how it rechecks its caller's access.
type eventStream struct {
	topics []streamTopic
	hello  any
	// recheck runs every eventsRecheckEvery with the topics the stream
	// still follows, and returns those its caller may still hear; false
	// ends the stream. A topic it leaves out delivers nothing more.
	recheck func(topics []streamTopic) ([]streamTopic, bool)
}

// serveEventStream serves st as text/event-stream until the caller goes,
// the server shuts down, the stream's lifetime (eventsLifetime) ends, or a
// recheck ends it: a `hello` with st.hello, then each event the bus
// dispatches on a topic the stream still follows, its JSON payload tagged
// with the names of the topics it matched (tagEventTopics), and a
// keepalive comment every 30s. Disconnect releases the bus subscription.
func (s *Server) serveEventStream(w http.ResponseWriter, r *http.Request, st eventStream) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "sse_unsupported", "ResponseWriter does not support flushing")
		return
	}

	// A server shutting down opens no stream: a 503 sends the browser to
	// its backoff (ui/widgets/shared/sse.ts), and its next try reaches the
	// new server, rather than a stream here that ends as it opens.
	select {
	case <-s.shutdown:
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusServiceUnavailable, "shutting_down", "this server is shutting down; reconnect")
		return
	default:
	}

	topics := st.topics
	busTopics := make([]string, len(topics))
	for i, t := range topics {
		busTopics[i] = t.bus
	}
	sub := s.bus.Subscribe(busTopics...)
	defer sub.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", cachePrivate+", no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)

	writeSSEEvent(w, flusher, "hello", st.hello)

	// Keepalive comments every 30s prevent intermediaries from closing the
	// idle stream. SSE clients ignore lines starting with ':'.
	ping := time.NewTicker(30 * time.Second) //nolint:forbidigo // per-connection keepalive, not a background job
	defer ping.Stop()
	recheck := time.NewTicker(s.eventsRecheckEvery()) //nolint:forbidigo // per-connection access check, not a background job
	defer recheck.Stop()
	lifetime := time.NewTimer(s.eventsLifetime())
	defer lifetime.Stop()

	ctx := r.Context()
	for {
		select {
		case <-s.shutdown:
			return
		case <-ctx.Done():
			return
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-lifetime.C:
			return
		case <-recheck.C:
			if topics, ok = st.recheck(topics); !ok {
				return
			}
		case ev, ok := <-sub.Ch():
			if !ok {
				return
			}
			// The subscription is never narrowed, so a topic a recheck
			// dropped is filtered here.
			matched := matchedTopics(topics, ev.Topics)
			if len(matched) == 0 {
				continue
			}
			payload := tagEventTopics(ev.Payload, matched)
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Name, payload); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// streamTopic is one topic of a stream: bus is what it subscribes to, keyed
// by the repo's id; wire is what the client calls it, keyed by the repo's
// name, which tags the events it hears. A viewer's own stream
// (handleMeEvents) also records the topic's repo, by id and by its name
// at the open, for its rechecks.
type streamTopic struct{ bus, wire, repoID, repo string }

// parseEventTopics resolves the repo=, review=, and branch= params into
// topics (deduped, in request order) and the hello payload. On a bad
// request it writes the 400 and returns ok=false.
func parseEventTopics(w http.ResponseWriter, q url.Values, repoID, repoQual string) (topics []streamTopic, hello map[string]any, ok bool) {
	seen := map[string]bool{}
	add := func(t streamTopic) {
		if !seen[t.bus] {
			seen[t.bus] = true
			topics = append(topics, t)
		}
	}
	if q.Get("repo") == "1" {
		add(streamTopic{bus: events.RepoTopic(repoID), wire: "repo:" + repoQual})
	}
	for _, raw := range q["review"] {
		reviewID := strings.TrimSpace(raw)
		if reviewID == "" {
			continue
		}
		canon, err := reviewid.ParseID(reviewID)
		if err != nil {
			writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
			return nil, nil, false
		}
		add(streamTopic{bus: events.ReviewTopic(repoID, canon), wire: "review:" + repoQual + ":" + canon})
	}
	for _, raw := range q["branch"] {
		branch := strings.TrimSpace(raw)
		if branch == "" {
			continue
		}
		if !validTopicBranch(branch) {
			writeErr(w, 400, "invalid_branch", "branch contains disallowed characters")
			return nil, nil, false
		}
		add(streamTopic{bus: events.BranchTopic(repoID, branch), wire: "branch:" + repoQual + ":" + branch})
	}
	if len(topics) == 0 {
		writeErr(w, 400, "invalid_review", "review=R<n>, branch=<name>, or repo=1 required")
		return nil, nil, false
	}
	if len(topics) > maxEventTopics {
		writeErr(w, 400, "too_many_topics", fmt.Sprintf("at most %d topics per stream", maxEventTopics))
		return nil, nil, false
	}

	wire := make([]string, len(topics))
	for i, t := range topics {
		wire[i] = t.wire
	}
	return topics, map[string]any{"repo": repoQual, "topics": wire}, true
}

// matchedTopics returns the client's names for the stream's topics the
// event was published on, in the stream's order.
func matchedTopics(subscribed []streamTopic, published []string) []string {
	var out []string
	for _, t := range subscribed {
		if slices.Contains(published, t.bus) {
			out = append(out, t.wire)
		}
	}
	return out
}

// tagEventTopics adds a "topics" field to a JSON-object payload so a client
// multiplexing several topics over one stream can route the event. Every
// other field passes through unchanged; a payload that is not a JSON object
// is returned as-is.
func tagEventTopics(payload []byte, topics []string) []byte {
	if len(topics) == 0 {
		return payload
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(payload, &obj); err != nil || obj == nil {
		return payload
	}
	tagged, err := json.Marshal(topics)
	if err != nil {
		return payload
	}
	obj["topics"] = tagged
	out, err := json.Marshal(obj)
	if err != nil {
		return payload
	}
	return out
}

func writeSSEEvent(w http.ResponseWriter, f http.Flusher, name string, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		body = []byte(`{}`)
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, body)
	f.Flush()
}
