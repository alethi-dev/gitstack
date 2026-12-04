// Package posthog is gsadmin's read-only PostHog query client. It runs HogQL
// against the project query API with the operator's personal API key to pull
// recent server exceptions (error tracking) and product events — the durable,
// remote log/debug source that survives a GitStack outage.
//
// Note the host here is the PostHog *app/API* host (e.g. https://us.posthog.com),
// not the ingestion host (us.i.posthog.com) the server writes to.
package posthog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
)

// Client queries one PostHog project.
type Client struct {
	Host    string
	Project string
	Key     string
}

// New returns a client. host defaults are applied by the caller (config).
func New(host, project, key string) *Client {
	return &Client{Host: strings.TrimRight(host, "/"), Project: project, Key: key}
}

// ProductEvents are the named events the GitStack server emits via analytics.
var ProductEvents = []string{"push_received", "review_landed", "review_feedback_submitted", "repo_created"}

// queryResult is the PostHog query API envelope.
type queryResult struct {
	Columns []string            `json:"columns"`
	Results [][]json.RawMessage `json:"results"`
}

// hogql executes a HogQL query and returns the column-indexed rows.
func (c *Client) hogql(ctx context.Context, query string) (*queryResult, error) {
	payload, err := json.Marshal(map[string]any{
		"query": map[string]any{"kind": "HogQLQuery", "query": query},
	})
	if err != nil {
		return nil, err
	}
	url := c.Host + "/api/projects/" + c.Project + "/query/"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, gshttp.WrapConnErr(err, c.Host, "POST /query")
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 400 {
		return nil, fmt.Errorf("posthog query failed (%d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out queryResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode posthog response: %w", err)
	}
	return &out, nil
}

// col returns the index of a named column, or -1.
func (q *queryResult) col(name string) int {
	for i, c := range q.Columns {
		if c == name {
			return i
		}
	}
	return -1
}

// ExceptionGroup is recent exceptions of the same type+message, aggregated.
type ExceptionGroup struct {
	Type     string `json:"type"`
	Message  string `json:"message"`
	Count    int    `json:"count"`
	LastSeen string `json:"last_seen"`
}

// RecentExceptions pulls $exception events within the last sinceDays (fetching
// up to fetchLimit rows) and groups them by type+message, newest first.
func (c *Client) RecentExceptions(ctx context.Context, sinceDays, fetchLimit int) ([]ExceptionGroup, error) {
	query := fmt.Sprintf(
		"SELECT timestamp, properties FROM events WHERE event = '$exception' AND timestamp > now() - INTERVAL %d DAY ORDER BY timestamp DESC LIMIT %d",
		sinceDays, fetchLimit)
	qr, err := c.hogql(ctx, query)
	if err != nil {
		return nil, err
	}
	tsIdx, propIdx := qr.col("timestamp"), qr.col("properties")
	groups := map[string]*ExceptionGroup{}
	for _, row := range qr.Results {
		ts := cellString(row, tsIdx)
		typ, msg := exceptionTypeValue(cellProps(row, propIdx))
		gkey := typ + "\x00" + msg
		g, ok := groups[gkey]
		if !ok {
			g = &ExceptionGroup{Type: typ, Message: msg, LastSeen: ts}
			groups[gkey] = g
		}
		g.Count++
		if ts > g.LastSeen {
			g.LastSeen = ts
		}
	}
	out := make([]ExceptionGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen > out[j].LastSeen })
	return out, nil
}

// Event is one product event row.
type Event struct {
	Timestamp  string         `json:"timestamp"`
	Event      string         `json:"event"`
	DistinctID string         `json:"distinct_id"`
	Properties map[string]any `json:"properties"`
}

// RecentEvents pulls named product events within sinceDays, newest first. When
// eventTypes is empty, all known ProductEvents are queried.
func (c *Client) RecentEvents(ctx context.Context, eventTypes []string, sinceDays, limit int) ([]Event, error) {
	if len(eventTypes) == 0 {
		eventTypes = ProductEvents
	}
	in := make([]string, len(eventTypes))
	for i, e := range eventTypes {
		in[i] = "'" + hogqlEscape(e) + "'"
	}
	query := fmt.Sprintf(
		"SELECT timestamp, event, distinct_id, properties FROM events WHERE event IN (%s) AND timestamp > now() - INTERVAL %d DAY ORDER BY timestamp DESC LIMIT %d",
		strings.Join(in, ", "), sinceDays, limit)
	qr, err := c.hogql(ctx, query)
	if err != nil {
		return nil, err
	}
	tsIdx, evIdx, didIdx, propIdx := qr.col("timestamp"), qr.col("event"), qr.col("distinct_id"), qr.col("properties")
	out := make([]Event, 0, len(qr.Results))
	for _, row := range qr.Results {
		out = append(out, Event{
			Timestamp:  cellString(row, tsIdx),
			Event:      cellString(row, evIdx),
			DistinctID: cellString(row, didIdx),
			Properties: cellProps(row, propIdx),
		})
	}
	return out, nil
}

// --- cell parsing ---

// cellString decodes a row cell as a string (handles both bare strings and
// non-string scalars rendered into text).
func cellString(row []json.RawMessage, idx int) string {
	if idx < 0 || idx >= len(row) {
		return ""
	}
	var s string
	if json.Unmarshal(row[idx], &s) == nil {
		return s
	}
	return strings.Trim(string(row[idx]), `"`)
}

// cellProps decodes a properties cell, which PostHog may return as a JSON
// object or as a JSON-encoded string. Returns nil on failure.
func cellProps(row []json.RawMessage, idx int) map[string]any {
	if idx < 0 || idx >= len(row) {
		return nil
	}
	raw := row[idx]
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		return m
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		_ = json.Unmarshal([]byte(s), &m)
	}
	return m
}

// exceptionTypeValue extracts the first $exception_list item's type (the log
// message) and value (flattened attrs) from a properties map.
func exceptionTypeValue(props map[string]any) (typ, value string) {
	list, _ := props["$exception_list"].([]any)
	if len(list) == 0 {
		return "", ""
	}
	first, _ := list[0].(map[string]any)
	typ, _ = first["type"].(string)
	value, _ = first["value"].(string)
	return typ, value
}

// hogqlEscape doubles single quotes to make e safe inside a HogQL string
// literal. Event names are otherwise simple identifiers.
func hogqlEscape(e string) string {
	return strings.ReplaceAll(e, "'", "''")
}
