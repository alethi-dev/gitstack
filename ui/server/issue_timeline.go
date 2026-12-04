package server

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// IssueHistory is a repo's issue history (issues.Service): the events an
// issue's tracker and core recorded, and the stacks that name it. The
// issue page reads it for its timeline when the server's IssueTrackers
// keeps one.
type IssueHistory interface {
	Events(ctx context.Context, integrationID, key string) ([]issueevents.Event, error)
	Stacks(ctx context.Context, rec registry.Repo, integrationID, key string) ([]issues.LinkedStack, error)
}

// issueHistory reads key's history from the server's trackers, when they
// keep one; a read that fails shows no events (logged nowhere: the page
// still shows the issue and its comments).
func (s *Server) issueHistory(ctx context.Context, rec registry.Repo, src issues.Source, key string) ([]issueevents.Event, []issues.LinkedStack) {
	h, ok := s.opts.IssueTrackers.(IssueHistory)
	if !ok {
		return nil, nil
	}
	events, _ := h.Events(ctx, src.In.ID, key)
	stacks, _ := h.Stacks(ctx, rec, src.In.ID, key)
	return events, stacks
}

// issueSubscribed reports whether userULID follows an issue, when the
// server's trackers keep who does.
func (s *Server) issueSubscribed(ctx context.Context, integrationID, key, userULID string) (bool, error) {
	f, ok := s.opts.IssueTrackers.(interface {
		Subscribed(ctx context.Context, integrationID, key, userID string) (bool, error)
	})
	if !ok {
		return false, nil
	}
	return f.Subscribed(ctx, integrationID, key, userULID)
}

// issuePeople is each account among ulids as an issue shows a person.
func (s *Server) issuePeople(ctx context.Context, ulids []string) map[string]views.IssuePerson {
	out := map[string]views.IssuePerson{}
	if s.opts.Users == nil || len(ulids) == 0 {
		return out
	}
	us, err := s.opts.Users.ByULIDs(ctx, ulids)
	if err != nil {
		return out
	}
	for id, u := range us {
		if u != nil {
			out[id] = views.IssuePerson{Handle: u.Handle, AvatarURL: u.GitHubAvatarURL}
		}
	}
	return out
}

// issueEventRows is an issue's history as its page shows it, oldest first.
// A tracker that keeps its own history (GitStack's) recorded its closes;
// for any other the page adds what core knows, a stack that landed and
// closed the issue, and nothing else.
func issueEventRows(ctx context.Context, d issuePageDeps, rec registry.Repo, visible []issues.Source, src issues.Source,
	issue connect.Issue, events []issueevents.Event, stacks []issues.LinkedStack,
) []views.IssueEventRow {
	var ids []string
	for _, e := range events {
		ids = append(ids, e.ActorID)
		if e.Kind == issueevents.Assigned {
			ids = append(ids, e.Data.Added...)
			ids = append(ids, e.Data.Removed...)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	people := map[string]views.IssuePerson{}
	if d.People != nil {
		people = d.People(ctx, slices.DeleteFunc(ids, func(id string) bool { return id == "" }))
	}
	tints := issueLabelTints(ctx, src, issue)
	chips := func(names []string) []views.IssueLabel {
		out := make([]views.IssueLabel, 0, len(names))
		for _, n := range names {
			out = append(out, views.IssueLabel{Name: n, Tint: tints[strings.ToLower(n)]})
		}
		return out
	}
	persons := func(ulids []string) []views.IssuePerson {
		var out []views.IssuePerson
		for _, id := range ulids {
			if p, ok := people[id]; ok {
				out = append(out, p)
			}
		}
		return out
	}
	review := func(id string) *views.IssueRef {
		if id == "" {
			return nil
		}
		return &views.IssueRef{Ref: id, URL: "/" + rec.Namespace + "/" + rec.Name + "/reviews/" + url.PathEscape(id)}
	}
	at := func(row *views.IssueEventRow, t time.Time) {
		row.At = t
		if !t.IsZero() {
			row.When, row.WhenTitle = agoLabel(t, d.Now), issueExact(t)
		}
	}
	var out []views.IssueEventRow
	for _, e := range events {
		row := views.IssueEventRow{Kind: e.Kind, Actor: people[e.ActorID].Handle}
		at(&row, e.At)
		switch e.Kind {
		case issueevents.Labeled:
			row.Added, row.Removed = chips(e.Data.Added), chips(e.Data.Removed)
		case issueevents.Assigned:
			row.Assigned, row.Unassigned = persons(e.Data.Added), persons(e.Data.Removed)
			row.Self = len(e.Data.Added) == 1 && e.Data.Added[0] == e.ActorID && len(e.Data.Removed) == 0
			if len(row.Assigned)+len(row.Unassigned) == 0 {
				continue // every account it named is gone
			}
		case issueevents.Retitled:
			row.From, row.To = e.Data.From, e.Data.To
		case issueevents.Closed:
			if e.Data.Branch != "" {
				row.Kind, row.Actor = views.IssueEventLanded, ""
				row.Branch, row.BranchURL = e.Data.Branch, repoBranchURL(rec.Namespace, rec.Name, e.Data.Branch)
				if n := len(e.Data.Reviews); n > 0 {
					row.Review = review(e.Data.Reviews[n-1])
				}
				break
			}
			row.Reason = e.Data.Reason
			row.DuplicateOf = duplicateRef(ctx, rec, visible, e.Data.DuplicateOf, false)
		case issueevents.Reopened:
		case issueevents.Linked, issueevents.Unlinked:
			row.Branch, row.BranchURL = e.Data.Branch, repoBranchURL(rec.Namespace, rec.Name, e.Data.Branch)
			row.Review = review(e.Data.Review)
		default:
			continue // a comment shows as its card; an unknown kind not at all
		}
		out = append(out, row)
	}
	if _, keepsOwn := src.Tracker.(connect.BuiltinTracker); !keepsOwn {
		for _, st := range stacks {
			t, ok := issueTime(st.ClosedAt)
			if !ok {
				continue
			}
			row := views.IssueEventRow{Kind: views.IssueEventLanded, Branch: st.Branch,
				BranchURL: repoBranchURL(rec.Namespace, rec.Name, st.Branch)}
			if st.State == issues.StackLanded {
				row.Review = review(st.ReviewID)
			}
			at(&row, t)
			out = append(out, row)
		}
		slices.SortStableFunc(out, func(a, b views.IssueEventRow) int { return a.At.Compare(b.At) })
	}
	return out
}

// issueLabelTints is each label's chip color by lower-cased name: the
// tracker's labels for the repo where it lists them, and the issue's own.
func issueLabelTints(ctx context.Context, src issues.Source, issue connect.Issue) map[string]string {
	out := map[string]string{}
	if lister, ok := src.Tracker.(connect.LabelLister); ok {
		if labels, err := lister.Labels(ctx, src.In); err == nil {
			for _, l := range labels {
				out[strings.ToLower(l.Name)] = labelTint(l.Color)
			}
		}
	}
	for _, l := range issue.Labels {
		out[strings.ToLower(l.Name)] = labelTint(l.Color)
	}
	return out
}

// issueRefResolver links the words of an issue's text that name
// something on rec (issues.RefResolver), for the trackers the viewer sees.
// It asks for each handle once.
func issueRefResolver(ctx context.Context, d issuePageDeps, rec registry.Repo, visible []issues.Source) func(string) (markdown.RefLink, bool) {
	return issues.RefResolver(rec, issues.NewMap(visible), func(handle string) bool {
		if d.Avatars == nil {
			return false
		}
		_, ok := d.Avatars(ctx, []string{handle})[strings.ToLower(handle)]
		return ok
	})
}
