package issues

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Pusher is who a push that links or unlinks issues is recorded as on
// the issues' timelines: the account (a ULID, "" for none known) and the
// stack's top review after the push ("R24", "" for none).
type Pusher struct {
	ULID     string
	ReviewID string
}

// Link is one stack naming one issue (an issue_links row).
type Link struct {
	RepoID string
	// Branch is the stack's key: its branch, or "@<ulid>/<branch>" for a
	// lane.
	Branch        string
	IntegrationID string
	// Kind is the tracker's kind.
	Kind string
	// Key is the tracker's own key ("12").
	Key string
	// CreatedAt is when a push first named the issue; ClosedAt when the
	// stack's close reached the tracker, "" before. RFC 3339.
	CreatedAt, ClosedAt string
}

// LinkFixes writes the links a push's manifest names under fixes, for the
// stack on branch: one issue_links row per issue, left as it is when it is
// there already. It is called while the push publishes, so it writes
// rows and logs what it cannot resolve rather than refusing anything:
// pre-receive already refused a push adding a reference with an unknown
// prefix (CheckRefs).
func (s *Service) LinkFixes(ctx context.Context, rec registry.Repo, branch string, fixes []string, by Pusher) {
	if s == nil || len(fixes) == 0 || branch == "" {
		return
	}
	if err := s.LinkRefs(ctx, rec, branch, fixes, by); err != nil {
		log.WarnContext(ctx, "issues: link a stack's fixes", "repo", rec.QualifiedName(), "branch", branch, "err", err)
	}
}

// CheckRefs reports the first reference in refs that rec can't resolve:
// an *UnknownPrefixError or a *BadKeyError. Syntax only: it never calls a
// tracker, so an issue that does not exist passes.
func (s *Service) CheckRefs(ctx context.Context, rec registry.Repo, refs []string) error {
	if s == nil || len(refs) == 0 {
		return nil
	}
	m, err := s.Map(ctx, rec)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if _, err := m.Resolve(ref); err != nil {
			return err
		}
	}
	return nil
}

// LinkRefs writes a link from the stack on branch to each reference in
// refs it can resolve, and a linked event on each issue it newly links
// (by is who). The joined error names each one it could not.
func (s *Service) LinkRefs(ctx context.Context, rec registry.Repo, branch string, refs []string, by Pusher) error {
	m, err := s.Map(ctx, rec)
	if err != nil {
		return err
	}
	var errs []error
	for _, ref := range refs {
		r, err := m.Resolve(ref)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		n, err := s.qw.InsertIssueLink(ctx, db.InsertIssueLinkParams{
			RepoID: rec.ID, Branch: branch, IntegrationID: r.IntegrationID, IssueKey: r.Key, CreatedAt: s.stamp(),
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if n > 0 {
			errs = append(errs, s.event(ctx, rec, r, by.ULID, issueevents.Linked, issueevents.Data{Branch: branch, Review: by.ReviewID}))
			if src, ok := m.Source(r.IntegrationID); ok {
				errs = append(errs, s.queueLink(ctx, rec, src, branch, r.Key, by))
			}
		}
	}
	return errors.Join(errs...)
}

// event records one change core made to the issue r names.
func (s *Service) event(ctx context.Context, rec registry.Repo, r Ref, actorID, kind string, data issueevents.Data) error {
	return issueevents.Record(ctx, s.qw, issueevents.Issue{RepoID: rec.ID, IntegrationID: r.IntegrationID, Key: r.Key}, actorID, kind, data, s.now())
}

// Events is one issue's history, oldest first: the changes its tracker
// recorded (GitStack's own) and the stacks that linked and unlinked it.
func (s *Service) Events(ctx context.Context, integrationID, key string) ([]issueevents.Event, error) {
	if s == nil {
		return nil, nil
	}
	return issueevents.List(ctx, s.q, integrationID, key)
}

// UnlinkFixes drops the links a push's manifest no longer names: each
// reference in dropped (the recorded manifest named it, the pushed one
// does not), unless a reference in kept still names the same issue (an
// alias). A link whose close already reached the tracker is history and
// stays; an open one goes with the closes it still owes, so removing a
// reference undoes its link as if the push had never named it. It reads
// turned-off trackers too, so a reference to one is unlinked like any.
// Like LinkFixes it runs while the push publishes, and logs what it
// cannot do.
func (s *Service) UnlinkFixes(ctx context.Context, rec registry.Repo, branch string, dropped, kept []string, by Pusher) {
	if s == nil || len(dropped) == 0 || branch == "" {
		return
	}
	if err := s.UnlinkRefs(ctx, rec, branch, dropped, kept, by); err != nil {
		log.WarnContext(ctx, "issues: unlink a stack's fixes", "repo", rec.QualifiedName(), "branch", branch, "err", err)
	}
}

// UnlinkRefs is UnlinkFixes, answering what it could not do: a reference
// it can't resolve names no link, and is left out of the joined error.
func (s *Service) UnlinkRefs(ctx context.Context, rec registry.Repo, branch string, dropped, kept []string, by Pusher) error {
	all, err := s.allSources(ctx, rec)
	if err != nil {
		return err
	}
	m := NewMap(all)
	keep := map[Ref]bool{}
	for _, ref := range kept {
		if r, err := m.Resolve(ref); err == nil {
			keep[r] = true
		}
	}
	var errs []error
	for _, ref := range dropped {
		r, err := m.Resolve(ref)
		if err != nil || keep[r] {
			continue
		}
		n, err := s.qw.DeleteOpenIssueLink(ctx, db.DeleteOpenIssueLinkParams{
			RepoID: rec.ID, Branch: branch, IntegrationID: r.IntegrationID, IssueKey: r.Key,
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if n > 0 {
			errs = append(errs, s.event(ctx, rec, r, by.ULID, issueevents.Unlinked, issueevents.Data{Branch: branch}))
		}
	}
	return errors.Join(errs...)
}

// RepoLinks is every link of the repo, oldest first.
func (s *Service) RepoLinks(ctx context.Context, repoID string) ([]Link, error) {
	rows, err := s.q.ListRepoIssueLinks(ctx, repoID)
	if err != nil {
		return nil, err
	}
	out := make([]Link, len(rows))
	for i, r := range rows {
		out[i] = Link{RepoID: r.RepoID, Branch: r.Branch, IntegrationID: r.IntegrationID, Kind: r.Kind, Key: r.IssueKey,
			CreatedAt: r.CreatedAt, ClosedAt: r.ClosedAt}
	}
	return out, nil
}

// BranchRefs is every issue the stack on branch names, as people type
// each now (its tracker's canonical prefix), oldest link first. A link
// to a tracker an owner turned off stays: it is the stack's history, and
// it comes back with the tracker. A link whose tracker the repo no longer
// has at all is left out.
func (s *Service) BranchRefs(ctx context.Context, rec registry.Repo, branch string) ([]string, error) {
	links, err := s.RepoLinks(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	all, err := s.allSources(ctx, rec)
	if err != nil {
		return nil, err
	}
	m := NewMap(all)
	out := []string{}
	for _, l := range links {
		if l.Branch != branch {
			continue
		}
		if ref, ok := m.Canonical(l.IntegrationID, l.Key); ok {
			out = append(out, ref)
		}
	}
	return out, nil
}
