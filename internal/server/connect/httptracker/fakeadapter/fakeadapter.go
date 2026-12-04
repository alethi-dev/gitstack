// Package fakeadapter is a stand-in for an HTTP tracker adapter
// (connect/httptracker), as fakebuildkite is for Buildkite: an in-memory
// tracker behind the adapter contract, which checks every call's
// signature, records the calls, and can be made to fail or to answer
// slowly. Its keys are numbers ("101"), so the key pattern is [0-9]+.
package fakeadapter

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/httptracker"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
)

// KeyPattern is the key pattern of the fake's keys.
const KeyPattern = "[0-9]+"

// Fake is one adapter and the tracker behind it.
type Fake struct {
	// Secret is the signing secret it checks calls with; SetSecret
	// changes it while it serves.
	Secret string

	mu     sync.Mutex
	issues map[string]*entry
	next   int
	clock  time.Time
	calls  []httptracker.Request
	status int
	delay  time.Duration
}

type entry struct {
	httptracker.Issue
	comments []string
	updated  time.Time
}

// New is an empty tracker whose adapter checks signatures with secret.
func New(secret string) *Fake {
	return &Fake{Secret: secret, issues: map[string]*entry{}, next: 100, clock: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)}
}

// Add files an issue in state ("open" or "closed") and returns its key.
// Each is updated a minute after the one before it.
func (f *Fake) Add(title, state string, labels ...string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.clock = f.clock.Add(time.Minute)
	key := strconv.Itoa(f.next)
	e := &entry{Issue: httptracker.Issue{Key: key, Title: title, State: state, Author: "pat",
		CreatedAt: f.clock.Format(time.RFC3339), URL: "https://tracker.example/issues/" + key}, updated: f.clock}
	for _, l := range labels {
		e.Labels = append(e.Labels, httptracker.Label{Name: l, Color: "5e6ad2"})
	}
	if state == "closed" {
		e.Reason = "completed"
		e.Status = "Done"
	} else {
		e.Status = "Todo"
	}
	f.issues[key] = e
	return key
}

// Issue is key as the tracker holds it, with its comments.
func (f *Fake) Issue(key string) (httptracker.Issue, []string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.issues[key]
	if !ok {
		return httptracker.Issue{}, nil, false
	}
	return f.wire(e), slices.Clone(e.comments), true
}

// Calls is every call it took with op ("" for all), oldest first.
func (f *Fake) Calls(op string) []httptracker.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []httptracker.Request
	for _, c := range f.calls {
		if op == "" || c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

// SetSecret replaces the signing secret it checks calls with.
func (f *Fake) SetSecret(secret string) {
	f.mu.Lock()
	f.Secret = secret
	f.mu.Unlock()
}

// Fail makes every call answer status; 0 answers normally again.
func (f *Fake) Fail(status int) {
	f.mu.Lock()
	f.status = status
	f.mu.Unlock()
}

// Slow makes every call wait d before it answers; 0 answers at once.
func (f *Fake) Slow(d time.Duration) {
	f.mu.Lock()
	f.delay = d
	f.mu.Unlock()
}

// Verify reports whether header (X-GitStack-Signature) signs body with
// secret, stamped within five minutes of now.
func Verify(header string, body []byte, secret string, now time.Time) bool {
	var stamp string
	for _, part := range strings.Split(header, ",") {
		if v, ok := strings.CutPrefix(part, "t="); ok {
			stamp = v
		}
	}
	sec, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return false
	}
	at := time.Unix(sec, 0)
	if d := now.Sub(at); d > 5*time.Minute || d < -5*time.Minute {
		return false
	}
	return header == webhook.Sign(body, secret, at)
}

// ServeHTTP answers one call.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || r.Method != http.MethodPost {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	secret := f.Secret
	f.mu.Unlock()
	if !Verify(r.Header.Get("X-GitStack-Signature"), body, secret, time.Now()) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var req httptracker.Request
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, req)
	status, delay := f.status, f.delay
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status != 0 {
		http.Error(w, "failing on purpose", status)
		return
	}
	switch req.Op {
	case httptracker.OpList:
		writeJSON(w, f.list(req))
	case httptracker.OpLookup:
		writeJSON(w, f.lookup(req))
	case httptracker.OpLink:
		f.answer(w, f.link(req))
	case httptracker.OpClose:
		f.answer(w, f.close(req))
	default:
		http.Error(w, "unknown op", http.StatusBadRequest)
	}
}

func (f *Fake) answer(w http.ResponseWriter, found bool) {
	if !found {
		http.Error(w, "no such issue", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *Fake) wire(e *entry) httptracker.Issue {
	iss := e.Issue
	n := len(e.comments)
	iss.Comments = &n
	iss.UpdatedAt = e.updated.Format(time.RFC3339)
	return iss
}

func (f *Fake) list(req httptracker.Request) httptracker.ListResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	var match []*entry
	counts := struct{ open, closed int }{}
	for _, e := range f.issues {
		if req.OnlyKeys && !slices.Contains(req.Keys, e.Key) {
			continue
		}
		if req.Title != "" && !strings.Contains(strings.ToLower(e.Title), strings.ToLower(req.Title)) {
			continue
		}
		if req.Author != "" && !strings.EqualFold(req.Author, e.Author) {
			continue
		}
		if req.Label != "" && !slices.ContainsFunc(e.Labels, func(l httptracker.Label) bool { return strings.EqualFold(l.Name, req.Label) }) {
			continue
		}
		if e.State == "open" {
			counts.open++
		} else {
			counts.closed++
		}
		if req.State != "" && e.State != req.State {
			continue
		}
		match = append(match, e)
	}
	slices.SortFunc(match, func(a, b *entry) int {
		if c := b.updated.Compare(a.updated); c != 0 {
			return c
		}
		return strings.Compare(b.Key, a.Key)
	})
	at, _ := strconv.Atoi(req.Cursor)
	limit := req.Limit
	if limit <= 0 {
		limit = httptracker.PageSize
	}
	out := httptracker.ListResponse{Issues: []httptracker.Issue{}}
	out.Counts = &connect.IssueCounts{Open: counts.open, Closed: counts.closed}
	for i := at; i < len(match) && i < at+limit; i++ {
		out.Issues = append(out.Issues, f.wire(match[i]))
	}
	if at+limit < len(match) {
		out.Next = strconv.Itoa(at + limit)
	}
	return out
}

func (f *Fake) lookup(req httptracker.Request) httptracker.LookupResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := httptracker.LookupResponse{Issues: []httptracker.Issue{}}
	for _, k := range req.Keys {
		if e, ok := f.issues[k]; ok {
			out.Issues = append(out.Issues, f.wire(e))
		}
	}
	return out
}

func (f *Fake) link(req httptracker.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.issues[req.Key]
	return ok
}

// close closes an open issue with the message as a comment; an issue
// already closed is left as it is.
func (f *Fake) close(req httptracker.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.issues[req.Key]
	if !ok {
		return false
	}
	if e.State == "open" {
		f.clock = f.clock.Add(time.Minute)
		e.State, e.Reason, e.Status, e.updated = "closed", "completed", "Done", f.clock
		e.ClosedAt = f.clock.Format(time.RFC3339)
		e.comments = append(e.comments, req.Message)
	}
	return true
}
