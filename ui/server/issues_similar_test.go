package server

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestSimilarTerms(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][]string{
		"":   nil,
		"on": nil,
		"Refunds on JPY charges are off by one yen": {"refund", "charg", "jpy", "off", "one", "yen"},
		"Login form drops the CSRF token on retry":  {"login", "token", "retry", "form", "drop", "csrf"},
		"bug bug BUG": {"bug"},
	} {
		if got := similarTerms(in); !slices.Equal(got, want) {
			t.Errorf("similarTerms(%q) = %q, want %q", in, got, want)
		}
	}
}

// titleTracker lists its issues whose titles hold the query's title.
type titleTracker struct {
	ownTracker
	all []connect.Issue
}

func (tt titleTracker) List(_ context.Context, _ connect.Integration, q connect.IssueQuery) (connect.IssuePage, error) {
	var out []connect.Issue
	for _, iss := range tt.all {
		if strings.Contains(strings.ToLower(iss.Title), strings.ToLower(q.Title)) {
			out = append(out, iss)
		}
	}
	return connect.IssuePage{Issues: out, Counts: &connect.IssueCounts{Open: len(out)}}, nil
}

// The issues sharing the most of a title's words come first, an open one
// before a closed one that shares as many, and a title with no word worth
// searching finds nothing.
func TestBuildSimilarIssues(t *testing.T) {
	t.Parallel()
	rec := registry.Repo{Namespace: "demo", Name: "acme-pay"}
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	iss := func(key, title string, state connect.State, age time.Duration) connect.Issue {
		return connect.Issue{Key: key, Title: title, State: state, UpdatedAt: now.Add(-age)}
	}
	src := issues.Source{Tracker: titleTracker{all: []connect.Issue{
		iss("12", "Partial refunds round the wrong way on JPY", connect.StateOpen, time.Hour),
		iss("4", "Conversions drift by a cent on JPY", connect.StateOpen, 2*time.Hour),
		iss("3", "Refund webhook sends the original amount", connect.StateOpen, 3*time.Hour),
		iss("9", "Refunds of JPY charges fail", connect.StateClosed, time.Minute),
		iss("7", "Dark mode for the dashboard", connect.StateOpen, time.Minute),
	}}, In: connect.Integration{ID: "01GS", Kind: "gitstack", Repo: rec, Settings: map[string]string{"prefixes": "I"}}}
	deps := issuePageDeps{Trackers: fakeTrackers{src}, Now: now}
	rows, err := buildSimilarIssues(context.Background(), deps, rec, issueViewer{}, "Refunds on JPY charges are off by one yen")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Ref)
	}
	if want := []string{"I9", "I12", "I4", "I3"}; !slices.Equal(got, want) {
		t.Errorf("similar = %q, want %q", got, want)
	}
	if rows, _ := buildSimilarIssues(context.Background(), deps, rec, issueViewer{}, "on it"); len(rows) != 0 {
		t.Errorf("stop words found %d issues", len(rows))
	}
}
