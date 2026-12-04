// Package httptracker is the issue tracker kind for any tracker GitStack
// has no package for (docs/design/2026-11-24-issue-trackers.md, Adding a
// tracker): GitStack calls an adapter its owner runs, at an HTTPS URL
// given once in the connect form, and the adapter translates a fixed
// contract to its tracker. There are no request templates.
//
// Every call is a POST of JSON (Request) to the adapter's URL, one
// operation per request, signed X-GitStack-Signature with the
// integration's signing secret and sent through the CI webhook kind's
// client (webhook.Sender): no redirects, and no loopback, private, or
// metadata addresses unless the server allows them.
//
//   - list: filters, a cursor and a limit; answers a page of issues, the
//     next cursor and, optionally, counts (ListResponse). 2 seconds.
//   - lookup: keys; answers the issues it has (LookupResponse). 2 seconds.
//   - link: a key and the stack that names it; any 2xx. 10 seconds,
//     queued and retried by core.
//   - close: a key, the stack and its landed reviews; any 2xx, also for an
//     issue already closed. 10 seconds, queued and retried by core.
//
// The adapter declares its key syntax as a regular expression in the
// connect form (SettingKeyPattern), and its name ("Linear") is how the
// combined list labels its issues. Nothing it answers is stored: its
// issues are read live and link out to the tracker. GitStack files no
// issues in it.
package httptracker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Kind is the tracker's kind, the kind of its integrations rows.
const Kind = "http"

// Settings keys of an HTTP tracker's row, beside core's prefixes.
const (
	// SettingURL is the adapter's URL.
	SettingURL = webhook.SettingURL
	// SettingName is the tracker as people read it ("Linear").
	SettingName = "name"
	// SettingKeyPattern is the regular expression a key matches whole.
	SettingKeyPattern = "key_pattern"
)

// The operations, the Request's op and its X-GitStack-Event header.
const (
	OpList   = "list"
	OpLookup = "lookup"
	OpLink   = "link"
	OpClose  = "close"
)

// Timeouts: a read shows in a page and must not hold it; a write waits in
// core's queue.
const (
	ReadTimeout  = 2 * time.Second
	WriteTimeout = 10 * time.Second
)

// Limits on what GitStack sends and takes.
const (
	// PageSize is a list's limit when the query sets none; MaxLimit caps
	// any.
	PageSize = 25
	MaxLimit = 100
	// MaxLookupKeys is the most keys one lookup asks for; a longer
	// lookup is split.
	MaxLookupKeys = 100
	// MaxResponse caps a list's or lookup's body, in bytes.
	MaxResponse = 1 << 20
	// MaxKey is the longest key.
	MaxKey = 100
	// MaxKeyPattern is the longest key pattern; MaxName the longest name.
	MaxKeyPattern = 200
	MaxName       = 40
)

// Request is the JSON body of every call to an adapter. Fields an op does
// not use are left out.
type Request struct {
	Op string `json:"op"`
	// Delivery is the call's id. A link or close keeps it on every
	// attempt, so the adapter can tell a retry from a new call.
	Delivery    string `json:"delivery"`
	Repo        string `json:"repo"`
	RepoURL     string `json:"repo_url"`
	Integration string `json:"integration"`

	// list: State is "open", "closed" or "" for both; Title, Label and
	// Author match as the list's search does (ignoring case). OnlyKeys
	// keeps only the issues in Keys (none when it is empty).
	State    string `json:"state,omitempty"`
	Title    string `json:"title,omitempty"`
	Label    string `json:"label,omitempty"`
	Author   string `json:"author,omitempty"`
	OnlyKeys bool   `json:"only_keys,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
	Limit    int    `json:"limit,omitempty"`

	// Keys are a lookup's keys, and a list's under OnlyKeys.
	Keys []string `json:"keys,omitempty"`

	// link and close.
	Key   string `json:"key,omitempty"`
	Stack *Stack `json:"stack,omitempty"`
	// close: the stack's landed reviews, in land order, and the text a
	// tracker that takes comments may post.
	Landed  []Landed `json:"landed,omitempty"`
	Message string   `json:"message,omitempty"`
}

// Stack is the stack a link or close is about.
type Stack struct {
	Branch string `json:"branch"`
	// Review is the stack's top review when the push named the issue (on
	// link).
	Review string `json:"review,omitempty"`
	// URL is a page on GitStack that shows the stack.
	URL string `json:"url,omitempty"`
}

// Landed is one landed review of a closing stack.
type Landed struct {
	Review string `json:"review"`
	Commit string `json:"commit"`
	URL    string `json:"url"`
}

// Issue is one issue as an adapter answers it. Key, Title and State are
// required; the rest may be left out.
type Issue struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	// State is "open" or "closed".
	State string `json:"state"`
	// Status is the tracker's own name for where it stands ("In
	// Progress").
	Status string `json:"status,omitempty"`
	// Reason is "completed" or "not_planned", for a closed issue.
	Reason    string   `json:"reason,omitempty"`
	Labels    []Label  `json:"labels,omitempty"`
	Assignees []string `json:"assignees,omitempty"`
	Author    string   `json:"author,omitempty"`
	// Comments counts its comments; absent when the tracker does not say.
	Comments *int `json:"comments,omitempty"`
	// CreatedAt, UpdatedAt and ClosedAt are RFC 3339. The combined list
	// orders by UpdatedAt.
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	ClosedAt  string `json:"closed_at,omitempty"`
	// URL is the issue's page at the tracker, http or https.
	URL string `json:"url,omitempty"`
}

// Label is a label, with its color as six hex digits and no "#".
type Label struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

// ListResponse answers a list.
type ListResponse struct {
	Issues []Issue `json:"issues"`
	// Next is the cursor of the page after, "" on the last.
	Next string `json:"next,omitempty"`
	// Counts is how many issues the filters match in each state, ignoring
	// state, cursor and limit; absent when the tracker can't count
	// cheaply.
	Counts *connect.IssueCounts `json:"counts,omitempty"`
}

// LookupResponse answers a lookup: the issues found, in any order. A key
// the tracker does not have is left out.
type LookupResponse struct {
	Issues []Issue `json:"issues"`
}

// Tracker is the HTTP tracker kind.
type Tracker struct {
	// PublicURL is the server's own URL, for the links a call carries.
	PublicURL string
	// Sender is the signed POST; its address rules are the server's (the
	// CI webhook kind's).
	Sender webhook.Sender
}

// New is the kind with the server's URL and its outbound address rules.
func New(publicURL string, allowPrivate, allowLoopback bool) Tracker {
	return Tracker{PublicURL: publicURL, Sender: webhook.Sender{AllowPrivate: allowPrivate, AllowLoopback: allowLoopback}}
}

var (
	_ connect.Tracker       = Tracker{}
	_ connect.NamedTracker  = Tracker{}
	_ connect.LinkDeliverer = Tracker{}
)

func (Tracker) Kind() string  { return Kind }
func (Tracker) Label() string { return "HTTP" }

// SourceLabel is the name its owner gave the adapter.
func (Tracker) SourceLabel(in connect.Integration) string {
	if n := in.Settings[SettingName]; n != "" {
		return n
	}
	return "HTTP"
}

// DeliversLinks: an adapter hears of each stack that names its issues.
func (Tracker) DeliversLinks() bool { return true }

func (Tracker) Setup() []connect.Field {
	return []connect.Field{
		{Key: SettingName, Label: "Name", Placeholder: "Linear", Help: "How the issue list labels its issues."},
		{Key: SettingURL, Label: "Adapter URL", Placeholder: "https://tracker.example.com/gitstack",
			Help: "GitStack posts each call here, signed with the tracker's secret."},
		{Key: SettingKeyPattern, Label: "Key pattern", Placeholder: "[0-9]+",
			Help: "A regular expression the part after the prefix matches whole."},
	}
}

// Validate checks the connect form: a name, an HTTPS adapter URL GitStack
// may call, and a key pattern that compiles and matches no empty key. It
// does not call the adapter, which cannot check a signature before its
// owner gives it the secret the connect makes.
func (t Tracker) Validate(_ context.Context, settings, _ map[string]string) (connect.Validated, error) {
	name := strings.TrimSpace(settings[SettingName])
	switch {
	case name == "":
		return connect.Validated{}, &connect.Error{Field: SettingName, Message: "Name the tracker, like Linear."}
	case utf8.RuneCountInString(name) > MaxName:
		return connect.Validated{}, &connect.Error{Field: SettingName, Message: fmt.Sprintf("Keep the name to %d characters.", MaxName)}
	}
	u, err := t.Sender.CheckURL(settings[SettingURL], "the adapter's URL, like https://tracker.example.com/gitstack")
	if err != nil {
		return connect.Validated{}, err
	}
	pattern := strings.TrimSpace(settings[SettingKeyPattern])
	if pattern == "" {
		return connect.Validated{}, &connect.Error{Field: SettingKeyPattern, Message: "Enter the key pattern, like [0-9]+."}
	}
	if len(pattern) > MaxKeyPattern {
		return connect.Validated{}, &connect.Error{Field: SettingKeyPattern, Message: fmt.Sprintf("Keep the key pattern to %d characters.", MaxKeyPattern)}
	}
	re, err := compile(pattern)
	if err != nil {
		return connect.Validated{}, &connect.Error{Field: SettingKeyPattern, Message: "The key pattern is not a regular expression GitStack reads: " + err.Error() + "."}
	}
	if re.MatchString("") {
		return connect.Validated{}, &connect.Error{Field: SettingKeyPattern, Message: "The key pattern matches an empty key."}
	}
	return connect.Validated{Settings: map[string]string{SettingName: name, SettingURL: u, SettingKeyPattern: pattern}, RemoteID: u}, nil
}

// compile is pattern anchored at both ends. A pattern is short
// (MaxKeyPattern), so compiling it per key costs little.
func compile(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile(`^(?:` + pattern + `)$`)
}

// ValidKey reports whether key matches the row's key pattern whole: at
// most MaxKey characters, with no space or control character.
func (Tracker) ValidKey(in connect.Integration, key string) bool {
	if key == "" || len(key) > MaxKey || strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return false
	}
	re, err := compile(in.Settings[SettingKeyPattern])
	return err == nil && in.Settings[SettingKeyPattern] != "" && re.MatchString(key)
}

// List asks the adapter for one page.
func (t Tracker) List(ctx context.Context, in connect.Integration, q connect.IssueQuery) (connect.IssuePage, error) {
	if q.OnlyKeys && len(q.Keys) == 0 {
		return connect.IssuePage{}, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = PageSize
	}
	limit = min(limit, MaxLimit)
	req := t.request(in, OpList, "")
	req.State, req.Title, req.Label, req.Author = string(q.State), q.Title, q.Label, q.Author
	req.OnlyKeys, req.Keys, req.Cursor, req.Limit = q.OnlyKeys, q.Keys, q.Cursor, limit
	var res ListResponse
	if err := t.read(ctx, in, req, &res); err != nil {
		return connect.IssuePage{}, err
	}
	page := connect.IssuePage{Next: res.Next}
	if len(res.Next) > 2048 {
		return connect.IssuePage{}, errors.New("httptracker: the adapter's cursor is over 2048 bytes")
	}
	if c := res.Counts; c != nil && c.Open >= 0 && c.Closed >= 0 {
		page.Counts = &connect.IssueCounts{Open: c.Open, Closed: c.Closed}
	}
	for _, wire := range res.Issues {
		if len(page.Issues) == limit {
			break
		}
		iss, ok := t.issue(in, wire)
		if !ok || (q.OnlyKeys && !contains(q.Keys, iss.Key)) {
			continue
		}
		page.Issues = append(page.Issues, iss)
	}
	return page, nil
}

// Lookup asks the adapter for keys, MaxLookupKeys a call.
func (t Tracker) Lookup(ctx context.Context, in connect.Integration, keys []string) (map[string]connect.Issue, error) {
	out := map[string]connect.Issue{}
	for len(keys) > 0 {
		n := min(len(keys), MaxLookupKeys)
		chunk := keys[:n]
		keys = keys[n:]
		req := t.request(in, OpLookup, "")
		req.Keys = chunk
		var res LookupResponse
		if err := t.read(ctx, in, req, &res); err != nil {
			return nil, err
		}
		for _, wire := range res.Issues {
			if iss, ok := t.issue(in, wire); ok && contains(chunk, iss.Key) {
				out[iss.Key] = iss
			}
		}
	}
	return out, nil
}

// Link tells the adapter the stack names key.
func (t Tracker) Link(ctx context.Context, in connect.Integration, key string, s connect.Stack) error {
	req := t.request(in, OpLink, deliveryID(in.ID, OpLink, key, s.Branch, ""))
	req.Key = key
	req.Stack = &Stack{Branch: s.Branch, Review: s.ReviewID, URL: s.URL}
	if req.Stack.URL == "" && s.ReviewID != "" {
		req.Stack.URL = req.RepoURL + "/reviews/" + s.ReviewID
	}
	return t.write(ctx, in, req)
}

// Close tells the adapter the stack landed and key is done.
func (t Tracker) Close(ctx context.Context, in connect.Integration, key string, done connect.Done) error {
	var ids []string
	for _, r := range done.Landed {
		ids = append(ids, r.ReviewID)
	}
	req := t.request(in, OpClose, deliveryID(in.ID, OpClose, key, done.Branch, strings.Join(ids, ",")))
	req.Key, req.Message = key, done.BackReference()
	req.Stack = &Stack{Branch: done.Branch}
	for _, r := range done.Landed {
		req.Landed = append(req.Landed, Landed{Review: r.ReviewID, Commit: r.CommitSHA, URL: req.RepoURL + "/reviews/" + r.ReviewID})
	}
	if n := len(req.Landed); n > 0 {
		req.Stack.URL = req.Landed[n-1].URL
	}
	return t.write(ctx, in, req)
}

func (t Tracker) request(in connect.Integration, op, delivery string) Request {
	if delivery == "" {
		// A read is never retried, so its id need only be new.
		delivery, _ = ulid.New()
	}
	repo := in.Repo.QualifiedName()
	return Request{Op: op, Delivery: delivery, Repo: repo, RepoURL: strings.TrimRight(t.PublicURL, "/") + "/" + repo, Integration: in.ID}
}

// deliveryID is a write's id, the same for every attempt of one write.
func deliveryID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// read posts req and decodes the answer into out.
func (t Tracker) read(ctx context.Context, in connect.Integration, req Request, out any) error {
	res, err := t.post(ctx, in, req, ReadTimeout, MaxResponse)
	if err != nil {
		return err
	}
	if err := statusErr(res.Status); err != nil {
		return err
	}
	if err := json.Unmarshal(res.Body, out); err != nil {
		return fmt.Errorf("httptracker: the adapter's %s answer is not the contract's JSON: %w", req.Op, err)
	}
	return nil
}

// write posts req; any 2xx is done. A 404 is the tracker having no such
// issue, which no retry changes.
func (t Tracker) write(ctx context.Context, in connect.Integration, req Request) error {
	res, err := t.post(ctx, in, req, WriteTimeout, 0)
	if err != nil {
		return err
	}
	if res.Status == http.StatusNotFound {
		return fmt.Errorf("httptracker: the adapter has no issue %s: %w", req.Key, connect.ErrNoIssue)
	}
	return statusErr(res.Status)
}

func (t Tracker) post(ctx context.Context, in connect.Integration, req Request, timeout time.Duration, limit int64) (webhook.Response, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return webhook.Response{}, err
	}
	s := t.Sender
	if s.UserAgent == "" {
		s.UserAgent = "GitStack-Tracker"
	}
	return s.Post(ctx, webhook.Post{URL: in.Settings[SettingURL], Secret: in.Secrets[connect.WebhookSecret],
		Event: req.Op, Delivery: req.Delivery, Body: body, Timeout: timeout, ReadLimit: limit})
}

// statusErr is what a status says: nil for 2xx, a broken *connect.Error
// for 401 and 403 (the adapter refuses the signature), else an error.
func statusErr(status int) error {
	switch {
	case status >= 200 && status <= 299:
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &connect.Error{Broken: true, Message: fmt.Sprintf("The adapter refused GitStack's signature (%d). Check that it has the tracker's signing secret.", status)}
	default:
		return fmt.Errorf("httptracker: the adapter answered %d", status)
	}
}

// issue is wire as GitStack shows it: false when it lacks a valid key, a
// title or a state. Text is trimmed to sizes a page can hold, and a URL
// that is not http or https is dropped.
func (t Tracker) issue(in connect.Integration, w Issue) (connect.Issue, bool) {
	if !t.ValidKey(in, w.Key) {
		return connect.Issue{}, false
	}
	state := connect.State(w.State)
	if state != connect.StateOpen && state != connect.StateClosed {
		return connect.Issue{}, false
	}
	iss := connect.Issue{Key: w.Key, State: state, Title: clip(w.Title, 300), Status: clip(w.Status, 40),
		Author: clip(w.Author, 60), URL: webURL(w.URL), Comments: -1}
	if iss.Title == "" {
		return connect.Issue{}, false
	}
	if state == connect.StateClosed && (w.Reason == connect.ReasonCompleted || w.Reason == connect.ReasonNotPlanned) {
		iss.Reason = w.Reason
	}
	if w.Comments != nil && *w.Comments >= 0 {
		iss.Comments = *w.Comments
	}
	for _, l := range w.Labels {
		if name := clip(l.Name, 50); name != "" && len(iss.Labels) < 20 {
			iss.Labels = append(iss.Labels, connect.Label{Name: name, Color: hexColor(l.Color)})
		}
	}
	for _, a := range w.Assignees {
		if a = clip(a, 60); a != "" && len(iss.Assignees) < 10 {
			iss.Assignees = append(iss.Assignees, a)
		}
	}
	iss.CreatedAt, iss.UpdatedAt, iss.ClosedAt = stamp(w.CreatedAt), stamp(w.UpdatedAt), stamp(w.ClosedAt)
	return iss, true
}

// clip is s on one line, trimmed, at most n characters.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n-1])) + "…"
}

// webURL is raw when it is an absolute http or https URL, else "".
func webURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(raw) > 2048 {
		return ""
	}
	return u.String()
}

// hexColor is c when it is six hex digits, lowercased, else "".
func hexColor(c string) string {
	c = strings.ToLower(strings.TrimPrefix(c, "#"))
	if len(c) != 6 || strings.Trim(c, "0123456789abcdef") != "" {
		return ""
	}
	return c
}

// stamp is an RFC 3339 time, zero when it is not one.
func stamp(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func contains(keys []string, k string) bool {
	for _, x := range keys {
		if x == k {
			return true
		}
	}
	return false
}
