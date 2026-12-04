package posthog

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// captureQuery returns a stub server that records the HogQL query and replies
// with the supplied JSON body.
func captureQuery(t *testing.T, reply string, gotQuery *string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pkey" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(r.Body)
		var env struct {
			Query struct {
				Query string `json:"query"`
			} `json:"query"`
		}
		_ = json.Unmarshal(body, &env)
		*gotQuery = env.Query.Query
		w.Write([]byte(reply))
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestRecentExceptionsGroups(t *testing.T) {
	var q string
	reply := `{"columns":["timestamp","properties"],"results":[
		["2026-06-13T10:00:00Z",{"$exception_list":[{"type":"push failed","value":"repo=acme"}]}],
		["2026-06-13T09:00:00Z",{"$exception_list":[{"type":"push failed","value":"repo=acme"}]}],
		["2026-06-13T08:00:00Z",{"$exception_list":[{"type":"land failed","value":"id=R1"}]}]
	]}`
	ts := captureQuery(t, reply, &q)
	groups, err := New(ts.URL, "42", "pkey").RecentExceptions(context.Background(), 7, 100)
	if err != nil {
		t.Fatalf("RecentExceptions: %v", err)
	}
	if !strings.Contains(q, "event = '$exception'") || !strings.Contains(q, "INTERVAL 7 DAY") {
		t.Errorf("query missing filters: %s", q)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %d; want 2 (%+v)", len(groups), groups)
	}
	// Newest group first; "push failed" last-seen 10:00 beats "land failed" 08:00.
	if groups[0].Type != "push failed" || groups[0].Count != 2 {
		t.Errorf("group[0] = %+v; want push failed x2", groups[0])
	}
	if groups[0].LastSeen != "2026-06-13T10:00:00Z" {
		t.Errorf("last seen = %s", groups[0].LastSeen)
	}
}

func TestRecentEventsParsesAndFilters(t *testing.T) {
	var q string
	reply := `{"columns":["timestamp","event","distinct_id","properties"],"results":[
		["2026-06-13T10:00:00Z","push_received","01USER",{"repo":"acme/api"}]
	]}`
	ts := captureQuery(t, reply, &q)
	events, err := New(ts.URL, "42", "pkey").RecentEvents(context.Background(), []string{"push_received"}, 3, 50)
	if err != nil {
		t.Fatalf("RecentEvents: %v", err)
	}
	if !strings.Contains(q, "event IN ('push_received')") || !strings.Contains(q, "LIMIT 50") {
		t.Errorf("query unexpected: %s", q)
	}
	if len(events) != 1 || events[0].Event != "push_received" || events[0].DistinctID != "01USER" {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Properties["repo"] != "acme/api" {
		t.Errorf("props = %+v", events[0].Properties)
	}
}

func TestRecentEventsDefaultsToProductEvents(t *testing.T) {
	var q string
	ts := captureQuery(t, `{"columns":[],"results":[]}`, &q)
	if _, err := New(ts.URL, "42", "pkey").RecentEvents(context.Background(), nil, 7, 10); err != nil {
		t.Fatalf("RecentEvents: %v", err)
	}
	for _, e := range ProductEvents {
		if !strings.Contains(q, "'"+e+"'") {
			t.Errorf("default query missing %s: %s", e, q)
		}
	}
}

func TestCellPropsHandlesStringEncodedJSON(t *testing.T) {
	// PostHog sometimes returns properties as a JSON-encoded string.
	row := []json.RawMessage{json.RawMessage(`"{\"k\":\"v\"}"`)}
	m := cellProps(row, 0)
	if m["k"] != "v" {
		t.Fatalf("string-encoded props not parsed: %+v", m)
	}
}
