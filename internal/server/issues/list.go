package issues

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The combined list (docs/design/2026-11-24-issue-trackers.md): the Issues
// tab merges every tracker of the repo the viewer may see, newest update
// first, PageSize a page. Each source is asked for its next page with the
// same filters, and the page's cursor holds one position per source. A
// source that fails or takes longer than SourceTimeout shows as
// unavailable, and the rest of the list renders.

// PageSize is how many issues one page of the combined list shows.
const PageSize = 25

// SourceTimeout bounds one source's answer to one page.
const SourceTimeout = 2 * time.Second

// ListQuery picks one page of the combined list.
type ListQuery struct {
	// State is open, closed, or "" for both.
	State connect.State
	// Title, Label, Author, Assignee and Unassigned filter as
	// connect.IssueQuery's do. An assignee filter (Assignee or Unassigned)
	// asks only the trackers that keep assignees on GitStack (Editors);
	// the others are named in ListPage.Unassignable.
	Title, Label, Author string
	Assignee             string
	Unassigned           bool
	// Source keeps only the trackers of that kind ("gitstack"), or the
	// one tracker with that integration id (SourceKey); "" is every one.
	Source string
	// Refs keeps only the issues these references name ("I12"), from
	// their trackers; nil is no such filter.
	Refs []Ref
	// OnlyRefs makes Refs a filter even when it is empty (In a stack with
	// no linked issues lists nothing).
	OnlyRefs bool
	// Cursor is ListPage.Next or Prev of another page, "" for the first.
	Cursor string
	// CountOnly answers Counts (and the sources' troubles) with no
	// issues, for a quick view's count.
	CountOnly bool
	// CanWrite is whether the viewer has write on the repo, which shows
	// every source (Visible).
	CanWrite bool
}

// Item is one row of the combined list: an issue and the source it came
// from.
type Item struct {
	Source Source
	Issue  connect.Issue
}

// ListPage is one page of the combined list.
type ListPage struct {
	Items []Item
	// Next and Prev are the cursors of the pages after and before, ""
	// when there is none.
	Next, Prev string
	// Offset is how many issues the pages before this one showed.
	Offset int
	// Counts is how many issues the query matches in each state, ignoring
	// its State and Cursor, summed over the sources that could count.
	Counts connect.IssueCounts
	// Uncounted names the sources that answered with no count.
	Uncounted []string
	// Unavailable names the sources that failed or timed out, as people
	// read them ("Linear").
	Unavailable []string
	// Unassignable names the sources an assignee filter left out: their
	// issues are assigned at the tracker ("GitHub").
	Unassignable []string
	// Sources is every source the viewer may see, the ones the Source
	// filter leaves out included, for the list's source filter.
	Sources []Source
}

// position is where a page starts in every source.
type position struct {
	// Offset is ListPage.Offset of the page.
	Offset int `json:"o,omitempty"`
	// At is each source's cursor by integration id; a source done is
	// absent from At and named in Done.
	At   map[string]string `json:"a,omitempty"`
	Done []string          `json:"d,omitempty"`
}

// cursor is a page's position and those of the pages before it, oldest
// first, so Prev can go back.
type cursor struct {
	position
	Back []position `json:"b,omitempty"`
}

func encodeCursor(c cursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) cursor {
	var c cursor
	if s == "" {
		return c
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	return c
}

// VisibleSources is rec's trackers a viewer may see (Visible), oldest
// first.
func (s *Service) VisibleSources(ctx context.Context, rec registry.Repo, canWrite bool) ([]Source, error) {
	all, err := s.Sources(ctx, rec)
	if err != nil {
		return nil, err
	}
	return VisibleOf(all, rec, canWrite), nil
}

// VisibleOf is the sources of srcs a viewer may see on rec.
func VisibleOf(srcs []Source, rec registry.Repo, canWrite bool) []Source {
	var out []Source
	for _, src := range srcs {
		if src.Tracker != nil && Visible(src, rec, canWrite) {
			out = append(out, src)
		}
	}
	return out
}

// sourcePage is one source's answer to one page.
type sourcePage struct {
	src  Source
	page connect.IssuePage
	err  error
}

// List answers one page of rec's combined list.
func (s *Service) List(ctx context.Context, rec registry.Repo, q ListQuery) (ListPage, error) {
	all, err := s.Sources(ctx, rec)
	if err != nil {
		return ListPage{}, err
	}
	return ListSources(ctx, VisibleOf(all, rec, q.CanWrite), q)
}

// ListSources answers one page of the combined list of visible, the
// sources the viewer may see (VisibleOf). q.CanWrite is not read.
func ListSources(ctx context.Context, visible []Source, q ListQuery) (ListPage, error) {
	out := ListPage{Sources: visible}
	cur := decodeCursor(q.Cursor)
	out.Offset = cur.Offset
	var asked []Source
	for _, src := range visible {
		if q.Source != "" && src.In.Kind != q.Source && src.In.ID != q.Source {
			continue
		}
		if _, assigns := src.Tracker.(connect.Editor); (q.Assignee != "" || q.Unassigned) && !assigns {
			out.Unassignable = append(out.Unassignable, src.Label())
			continue
		}
		if q.OnlyRefs || len(q.Refs) > 0 {
			if !slices.ContainsFunc(q.Refs, func(r Ref) bool { return r.IntegrationID == src.In.ID }) {
				continue
			}
		}
		asked = append(asked, src)
	}
	query := func(src Source, at string, limit int) connect.IssueQuery {
		iq := connect.IssueQuery{State: q.State, Title: q.Title, Label: q.Label, Author: q.Author,
			Assignee: q.Assignee, Unassigned: q.Unassigned, Cursor: at, Limit: limit}
		if q.OnlyRefs || len(q.Refs) > 0 {
			iq.OnlyKeys = true
			for _, r := range q.Refs {
				if r.IntegrationID == src.In.ID {
					iq.Keys = append(iq.Keys, r.Key)
				}
			}
		}
		return iq
	}
	pages := make([]sourcePage, len(asked))
	var wg sync.WaitGroup
	for i, src := range asked {
		pages[i].src = src
		done := slices.Contains(cur.Done, src.In.ID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if done || q.CountOnly {
				// Shown in full on the pages before; asked only for its
				// counts, which cover every page.
				p, err := listSource(ctx, src, query(src, "", 1))
				pages[i].page, pages[i].err = connect.IssuePage{Counts: p.Counts}, err
				return
			}
			pages[i].page, pages[i].err = listSource(ctx, src, query(src, cur.At[src.In.ID], PageSize))
		}()
	}
	wg.Wait()

	if q.CountOnly {
		for _, p := range pages {
			switch {
			case p.err != nil:
				out.Unavailable = append(out.Unavailable, p.src.Label())
			case p.page.Counts != nil:
				out.Counts.Open += p.page.Counts.Open
				out.Counts.Closed += p.page.Counts.Closed
			default:
				out.Uncounted = append(out.Uncounted, p.src.Label())
			}
		}
		return out, nil
	}
	type row struct {
		Item
		from int
	}
	var rows []row
	for i, p := range pages {
		if p.err != nil {
			out.Unavailable = append(out.Unavailable, p.src.Label())
			continue
		}
		if p.page.Counts != nil {
			out.Counts.Open += p.page.Counts.Open
			out.Counts.Closed += p.page.Counts.Closed
		} else {
			out.Uncounted = append(out.Uncounted, p.src.Label())
		}
		for _, iss := range p.page.Issues {
			rows = append(rows, row{Item{Source: p.src, Issue: iss}, i})
		}
	}
	// Newest update first; a tie keeps the older source first, then the
	// higher key, so the order is the same on every read.
	slices.SortStableFunc(rows, func(a, b row) int {
		if c := b.Issue.UpdatedAt.Compare(a.Issue.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.from, b.from)
	})
	more := false
	if len(rows) > PageSize {
		rows, more = rows[:PageSize], true
	}
	used := make([]int, len(pages))
	for _, r := range rows {
		out.Items = append(out.Items, r.Item)
		used[r.from]++
	}
	next := cursor{position: position{Offset: cur.Offset + len(out.Items), At: map[string]string{}, Done: slices.Clone(cur.Done)}}
	next.Back = append(slices.Clone(cur.Back), cur.position)
	for i, p := range pages {
		id := p.src.In.ID
		switch {
		case slices.Contains(cur.Done, id):
		case p.err != nil:
			// Unavailable: ask again from the same place next page.
			next.At[id] = cur.At[id]
		case used[i] == len(p.page.Issues):
			if p.page.Next == "" {
				next.Done = append(next.Done, id)
			} else {
				next.At[id] = p.page.Next
				more = true
			}
		case used[i] == 0:
			next.At[id] = cur.At[id]
			more = true
		default:
			// Part of the page was shown: the cursor after the part is
			// the next page's of a page that long.
			pp, err := listSource(ctx, p.src, query(p.src, cur.At[id], used[i]))
			if err != nil {
				// It answered the page but not the shorter one (an
				// outside tracker gone slow between the two): the next
				// page asks again from this one's start, and may repeat
				// what this one showed of it.
				out.Unavailable = append(out.Unavailable, p.src.Label())
				next.At[id] = cur.At[id]
			} else {
				next.At[id] = pp.Next
			}
			more = true
		}
	}
	if more {
		out.Next = encodeCursor(next)
	}
	if n := len(cur.Back); n > 0 {
		out.Prev = encodeCursor(cursor{position: cur.Back[n-1], Back: cur.Back[:n-1]})
	}
	return out, nil
}

// listSource asks one source for a page, within SourceTimeout.
func listSource(ctx context.Context, src Source, q connect.IssueQuery) (connect.IssuePage, error) {
	ctx, cancel := context.WithTimeout(ctx, SourceTimeout)
	defer cancel()
	type answer struct {
		page connect.IssuePage
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		p, err := src.Tracker.List(ctx, src.In, q)
		done <- answer{p, err}
	}()
	select {
	case a := <-done:
		return a.page, a.err
	case <-ctx.Done():
		return connect.IssuePage{}, ctx.Err()
	}
}

// SourceKey is what ListQuery.Source names src by among srcs: its kind,
// or its integration id when another of srcs has the same kind (two HTTP
// adapters).
func SourceKey(src Source, srcs []Source) string {
	for _, o := range srcs {
		if o.In.Kind == src.In.Kind && o.In.ID != src.In.ID {
			return src.In.ID
		}
	}
	return src.In.Kind
}

// FirstPage reports whether cursor names the first page.
func FirstPage(cursor string) bool { return decodeCursor(cursor).Offset == 0 }
