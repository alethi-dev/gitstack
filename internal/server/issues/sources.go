package issues

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Settings a tracker row keeps besides its prefixes.
const (
	// SettingPublic is "true" or "false": whether people without write
	// see the tracker's issues on a public repo. Absent is the tracker's
	// default (connect.PublicTracker; none shows only to writers).
	SettingPublic = "public"
	// SettingDefault is "true" on the repo's tracker new issues go to.
	SettingDefault = "default"
)

// Label is src as people read it: the name its row carries
// (connect.NamedTracker, an adapter named "Linear"), else its kind's
// ("GitHub").
func (src Source) Label() string {
	if n, ok := src.Tracker.(connect.NamedTracker); ok {
		return n.SourceLabel(src.In)
	}
	if src.Tracker == nil {
		return src.In.Kind
	}
	return src.Tracker.Label()
}

// Get reads key of src for its page: in full from a tracker that renders
// pages (connect.Pages); else what its Lookup reports within
// SourceTimeout, with no comments (an outside tracker's issue, which
// links out). A key the tracker does not have is connect.ErrNoIssue.
func (src Source) Get(ctx context.Context, key string) (connect.Issue, []connect.IssueComment, error) {
	if pages, ok := src.Tracker.(connect.Pages); ok {
		return pages.Get(ctx, src.In, key)
	}
	ctx, cancel := context.WithTimeout(ctx, SourceTimeout)
	defer cancel()
	found, err := src.Tracker.Lookup(ctx, src.In, []string{key})
	if err != nil {
		return connect.Issue{}, nil, fmt.Errorf("%s did not answer: %w", src.Label(), err)
	}
	iss, ok := found[key]
	if !ok {
		return connect.Issue{}, nil, connect.ErrNoIssue
	}
	return iss, nil, nil
}

// Ref is the reference to key of src as people type it now: its canonical
// prefix and the key ("I12", "#12").
func (src Source) Ref(key string) string {
	p := Prefixes(src.In)
	if len(p) == 0 {
		return key
	}
	return p[0] + key
}

// IssuePath is the web page of the issue ref names on rec: its reference
// with a leading "#" dropped ("/acme/web/issues/I12", ".../issues/12").
func IssuePath(rec registry.Repo, ref string) string {
	return "/" + rec.Namespace + "/" + rec.Name + "/issues/" + url.PathEscape(strings.TrimPrefix(ref, "#"))
}

// ResolvePath is the tracker and key of an issue page's last path segment
// (IssuePath): a bare number reads as "#<n>", as GitHub's pages always
// have; anything else is a reference.
func (s *Service) ResolvePath(ctx context.Context, rec registry.Repo, seg string) (Source, string, error) {
	m, err := s.Map(ctx, rec)
	if err != nil {
		return Source{}, "", err
	}
	return m.ResolvePath(seg)
}

// Visible reports whether a viewer sees src's issues on rec: everyone who
// can read a private repo sees every source; on a public repo a writer
// sees every source, and anyone else the ones the row's public setting
// (or, without one, the tracker's default) makes public. The public sees
// nothing it could not already see at the source.
func Visible(src Source, rec registry.Repo, canWrite bool) bool {
	if canWrite || rec.Visibility != registry.VisibilityPublic {
		return true
	}
	switch src.In.Settings[SettingPublic] {
	case "true":
		return true
	case "false":
		return false
	}
	if p, ok := src.Tracker.(connect.PublicTracker); ok {
		return p.PublicByDefault(src.In)
	}
	return false
}

// OpenToReaders reports whether people without write may file in and
// comment on src's issues (connect.OpenTracker).
func OpenToReaders(src Source) bool {
	o, ok := src.Tracker.(connect.OpenTracker)
	return ok && o.OpenToReaders()
}

// Creators is the repo's sources that file new issues, the default
// first: the one its row marks, else the first that takes issues from
// readers (GitStack's own), else the oldest.
func (s *Service) Creators(ctx context.Context, rec registry.Repo) ([]Source, error) {
	all, err := s.Sources(ctx, rec)
	if err != nil {
		return nil, err
	}
	return CreatorsOf(all), nil
}

// CreatorsOf is the sources of srcs that file new issues, the default
// first (Creators).
func CreatorsOf(all []Source) []Source {
	var out []Source
	for _, src := range all {
		if _, ok := src.Tracker.(connect.Creator); ok {
			out = append(out, src)
		}
	}
	pick := slices.IndexFunc(out, func(src Source) bool { return src.In.Settings[SettingDefault] == "true" })
	if pick < 0 {
		pick = slices.IndexFunc(out, OpenToReaders)
	}
	if pick > 0 {
		d := out[pick]
		out = append([]Source{d}, slices.Delete(out, pick, pick+1)...)
	}
	return out
}

// ErrNoCreator is a repo with no tracker that files issues, or none of
// the kind asked for.
var ErrNoCreator = errors.New("issues: no issue tracker of this repo files issues")

// Creator is the source a new issue of rec goes to: kind's, or the
// default for "".
func (s *Service) Creator(ctx context.Context, rec registry.Repo, kind string) (Source, error) {
	all, err := s.Creators(ctx, rec)
	if err != nil {
		return Source{}, err
	}
	for _, src := range all {
		if kind == "" || src.In.Kind == kind {
			return src, nil
		}
	}
	return Source{}, ErrNoCreator
}

// StackState is where a stack that names an issue stands.
const (
	StackOpen      = "open"
	StackLanded    = "landed"
	StackAbandoned = "abandoned"
)

// LinkedStack is one stack that names an issue, shown by one of its
// reviews: an open stack by its lowest open review, a landed one by its
// last landed review.
type LinkedStack struct {
	Branch string
	// State is StackOpen while any review is open and the stack has not
	// closed the issue, else StackLanded when one landed, else
	// StackAbandoned.
	State string
	// ReviewID and Title are the review that shows it; LandedAt is when
	// it landed, for a landed stack.
	ReviewID, Title, LandedAt string
	// ClosedAt is when the stack's close reached the tracker, "" before.
	ClosedAt string
}

// Stacks is every stack that names key of the tracker integrationID on
// rec, oldest link first. It needs WithCloses for the reviews.
func (s *Service) Stacks(ctx context.Context, rec registry.Repo, integrationID, key string) ([]LinkedStack, error) {
	all, err := s.RepoLinks(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	var links []Link
	var branches []string
	for _, l := range all {
		if l.IntegrationID == integrationID && l.Key == key {
			links = append(links, l)
			branches = append(branches, l.Branch)
		}
	}
	if len(links) == 0 || s.closes.reviews == nil {
		return []LinkedStack{}, nil
	}
	recs, err := s.closes.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: rec.QualifiedName(), Branches: branches})
	if err != nil {
		return nil, err
	}
	byBranch := map[string][]store.Review{}
	for _, r := range recs {
		byBranch[r.Review.BranchName] = append(byBranch[r.Review.BranchName], r.Review)
	}
	out := make([]LinkedStack, 0, len(links))
	for _, l := range links {
		out = append(out, StackOf(l, byBranch[l.Branch]))
	}
	return out, nil
}

// StackOf is how link's stack stands, from its reviews.
func StackOf(link Link, reviews []store.Review) LinkedStack {
	st := LinkedStack{Branch: link.Branch, ClosedAt: link.ClosedAt, State: StackAbandoned}
	var open, landed []store.Review
	for _, r := range reviews {
		switch r.Status {
		case store.StatusOpen:
			open = append(open, r)
		case store.StatusLanded:
			landed = append(landed, r)
		}
	}
	switch {
	case link.ClosedAt == "" && len(open) > 0:
		low := slices.MinFunc(open, func(a, b store.Review) int { return a.PositionInStack - b.PositionInStack })
		st.State, st.ReviewID, st.Title = StackOpen, low.ReviewID, low.Title
	case len(landed) > 0:
		last := slices.MaxFunc(landed, func(a, b store.Review) int {
			if a.LandedAt != b.LandedAt {
				return strings.Compare(a.LandedAt, b.LandedAt)
			}
			return a.PositionInStack - b.PositionInStack
		})
		st.State, st.ReviewID, st.Title, st.LandedAt = StackLanded, last.ReviewID, last.Title, last.LandedAt
	}
	return st
}
