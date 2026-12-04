package issues_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// memTracker lists a fixed set of issues, newest update first, with the
// offset as its cursor. block makes every list wait for its context; fail
// makes every list fail.
type memTracker struct {
	fakeTracker
	issues []connect.Issue
	block  bool
	fail   error
	public bool
}

func (m *memTracker) PublicByDefault(connect.Integration) bool { return m.public }

func (m *memTracker) List(ctx context.Context, _ connect.Integration, q connect.IssueQuery) (connect.IssuePage, error) {
	if m.block {
		<-ctx.Done()
		return connect.IssuePage{}, ctx.Err()
	}
	if m.fail != nil {
		return connect.IssuePage{}, m.fail
	}
	var match []connect.Issue
	counts := connect.IssueCounts{}
	for _, iss := range m.issues {
		if q.OnlyKeys && !slices.Contains(q.Keys, iss.Key) {
			continue
		}
		if iss.State == connect.StateOpen {
			counts.Open++
		} else {
			counts.Closed++
		}
		if q.State == "" || iss.State == q.State {
			match = append(match, iss)
		}
	}
	off, _ := strconv.Atoi(q.Cursor)
	limit := q.Limit
	if limit <= 0 {
		limit = 25
	}
	p := connect.IssuePage{Counts: &counts}
	end := min(off+limit, len(match))
	if off < len(match) {
		p.Issues = match[off:end]
	}
	if end < len(match) {
		p.Next = strconv.Itoa(end)
	}
	return p, nil
}

// issuesAt is n open issues of a tracker updated at the times step apart
// from start, newest first.
func issuesAt(n int, start time.Time, step time.Duration) []connect.Issue {
	out := make([]connect.Issue, n)
	for i := range out {
		out[i] = connect.Issue{Key: strconv.Itoa(n - i), Title: "t", State: connect.StateOpen, UpdatedAt: start.Add(-time.Duration(i) * step)}
	}
	return out
}

func newListFixture(t *testing.T, a, b *memTracker) (*fixture, registry.Repo, integrations.Integration, integrations.Integration) {
	t.Helper()
	f := newFixture(t)
	a.kind, b.kind = "aa", "bb"
	f.svc = issues.New(nil, nil, f.ints, connect.Trackers{"aa": a, "bb": b})
	ia := f.addTracker(t, "aa", "A-")
	ib := f.addTracker(t, "bb", "B-")
	rec := f.rec
	rec.Visibility = registry.VisibilityPrivate
	return f, rec, ia, ib
}

// Two sources merge newest update first, 25 a page, and paging forward
// and back shows each issue once, in order.
func TestCombinedListPages(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	a := &memTracker{issues: issuesAt(40, now, 2*time.Minute)}
	b := &memTracker{issues: issuesAt(12, now.Add(-time.Minute), 5*time.Minute)}
	f, rec, ia, _ := newListFixture(t, a, b)
	ctx := context.Background()

	var seen []string
	var cursors []string
	cur := ""
	for page := 0; page < 5; page++ {
		p, err := f.svc.List(ctx, rec, issues.ListQuery{State: connect.StateOpen, Cursor: cur})
		if err != nil {
			t.Fatal(err)
		}
		if p.Offset != len(seen) || p.Counts.Open != 52 {
			t.Fatalf("page %d offset %d counts %+v, after %d seen", page+1, p.Offset, p.Counts, len(seen))
		}
		for i, it := range p.Items {
			if i > 0 && it.Issue.UpdatedAt.After(p.Items[i-1].Issue.UpdatedAt) {
				t.Fatalf("page %d out of order at %d", page+1, i)
			}
			seen = append(seen, it.Source.In.Kind+it.Issue.Key)
		}
		cursors = append(cursors, cur)
		if p.Next == "" {
			break
		}
		cur = p.Next
	}
	if len(seen) != 52 {
		t.Fatalf("saw %d issues, want 52: %v", len(seen), seen)
	}
	slices.Sort(seen)
	if len(slices.Compact(seen)) != 52 {
		t.Fatalf("an issue showed twice")
	}
	// Back from the third page is the second, from the second the first.
	p3, _ := f.svc.List(ctx, rec, issues.ListQuery{State: connect.StateOpen, Cursor: cursors[2]})
	p2, _ := f.svc.List(ctx, rec, issues.ListQuery{State: connect.StateOpen, Cursor: p3.Prev})
	if p2.Offset != 25 {
		t.Fatalf("prev of page 3 is at %d, want 25", p2.Offset)
	}
	p1, _ := f.svc.List(ctx, rec, issues.ListQuery{State: connect.StateOpen, Cursor: p2.Prev})
	if p1.Offset != 0 || p1.Prev != "" {
		t.Fatalf("prev of page 2 = offset %d prev %q", p1.Offset, p1.Prev)
	}

	// The source filter and a reference keep one source.
	only, _ := f.svc.List(ctx, rec, issues.ListQuery{State: connect.StateOpen, Source: "bb"})
	if len(only.Items) != 12 || only.Next != "" || len(only.Sources) != 2 {
		t.Fatalf("source filter = %d items next %q sources %d", len(only.Items), only.Next, len(only.Sources))
	}
	ref, _ := f.svc.List(ctx, rec, issues.ListQuery{Refs: []issues.Ref{{IntegrationID: ia.ID, Key: "7"}}})
	if len(ref.Items) != 1 || ref.Items[0].Issue.Key != "7" || ref.Items[0].Source.In.Kind != "aa" {
		t.Fatalf("ref filter = %+v", ref.Items)
	}
	none, _ := f.svc.List(ctx, rec, issues.ListQuery{OnlyRefs: true})
	if len(none.Items) != 0 {
		t.Fatalf("an empty ref filter listed %d", len(none.Items))
	}
}

// A source that fails or times out is unavailable, and the rest of the
// list renders.
func TestCombinedListUnavailableSource(t *testing.T) {
	now := time.Now()
	a := &memTracker{issues: issuesAt(3, now, time.Minute)}
	b := &memTracker{block: true}
	f, rec, _, _ := newListFixture(t, a, b)
	start := time.Now()
	p, err := f.svc.List(context.Background(), rec, issues.ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > issues.SourceTimeout+time.Second {
		t.Errorf("a slow source held the list %v", took)
	}
	if len(p.Items) != 3 || !slices.Equal(p.Unavailable, []string{"BB"}) {
		t.Fatalf("items %d unavailable %v", len(p.Items), p.Unavailable)
	}
	b.block, b.fail = false, errors.New("down")
	if p, _ := f.svc.List(context.Background(), rec, issues.ListQuery{}); !slices.Equal(p.Unavailable, []string{"BB"}) {
		t.Fatalf("a failing source: unavailable %v", p.Unavailable)
	}
}

// On a public repo a reader sees only the sources public to them: a
// tracker with no default and no setting shows only to writers.
func TestCombinedListVisibility(t *testing.T) {
	now := time.Now()
	a := &memTracker{issues: issuesAt(2, now, time.Minute), public: true}
	b := &memTracker{issues: issuesAt(2, now, time.Minute)}
	f, rec, _, ib := newListFixture(t, a, b)
	rec.Visibility = registry.VisibilityPublic
	ctx := context.Background()
	if p, _ := f.svc.List(ctx, rec, issues.ListQuery{}); len(p.Items) != 2 || len(p.Sources) != 1 {
		t.Fatalf("reader sees %d items from %d sources, want 2 from 1", len(p.Items), len(p.Sources))
	}
	if p, _ := f.svc.List(ctx, rec, issues.ListQuery{CanWrite: true}); len(p.Items) != 4 {
		t.Fatalf("writer sees %d items, want 4", len(p.Items))
	}
	if err := f.ints.SetSettings(ctx, ib.ID, map[string]string{issues.SettingPrefixes: "B-", issues.SettingPublic: "true"}); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.svc.List(ctx, rec, issues.ListQuery{}); len(p.Items) != 4 {
		t.Fatalf("reader after public = true sees %d, want 4", len(p.Items))
	}
}

// assigningTracker is a memTracker that keeps assignees on GitStack (an
// Editor), recording the assignee filter it was asked.
type assigningTracker struct {
	memTracker
	asked []string
}

func (m *assigningTracker) List(ctx context.Context, in connect.Integration, q connect.IssueQuery) (connect.IssuePage, error) {
	m.asked = append(m.asked, q.Assignee)
	return m.memTracker.List(ctx, in, q)
}

func (*assigningTracker) Edit(context.Context, connect.Integration, string, connect.IssueEdit, connect.Actor) (connect.Issue, error) {
	return connect.Issue{}, nil
}

func (*assigningTracker) Labels(context.Context, connect.Integration) ([]connect.Label, error) {
	return nil, nil
}

// An assignee filter asks only the trackers that keep assignees on
// GitStack, and names the others, whose issues are assigned at the
// tracker; without one every source answers.
func TestCombinedListAssigneeFilterNamesTheOthers(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	a := &assigningTracker{memTracker: memTracker{issues: issuesAt(3, now, time.Minute)}}
	b := &memTracker{issues: issuesAt(2, now, time.Minute)}
	f := newFixture(t)
	a.kind, b.kind = "aa", "bb"
	f.svc = issues.New(nil, nil, f.ints, connect.Trackers{"aa": a, "bb": b})
	f.addTracker(t, "aa", "A-")
	f.addTracker(t, "bb", "B-")
	rec := f.rec
	rec.Visibility = registry.VisibilityPrivate
	ctx := context.Background()

	p, err := f.svc.List(ctx, rec, issues.ListQuery{Assignee: "alice", CanWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 3 || !slices.Equal(p.Unassignable, []string{"BB"}) || !slices.Equal(a.asked, []string{"alice"}) {
		t.Fatalf("assignee list = %d items, unassignable %q, asked %q", len(p.Items), p.Unassignable, a.asked)
	}
	p, err = f.svc.List(ctx, rec, issues.ListQuery{Unassigned: true, CanWrite: true})
	if err != nil || len(p.Unassignable) != 1 {
		t.Fatalf("unassigned list unassignable %q, %v", p.Unassignable, err)
	}
	p, err = f.svc.List(ctx, rec, issues.ListQuery{Author: "alice", CanWrite: true})
	if err != nil || len(p.Items) != 5 || len(p.Unassignable) != 0 {
		t.Fatalf("author list = %d items, unassignable %q, %v", len(p.Items), p.Unassignable, err)
	}
}
