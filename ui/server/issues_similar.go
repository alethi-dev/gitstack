package server

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// similarMax is how many similar issues the new-issue form shows.
const similarMax = 5

// similarWords caps how many of a title's words the search asks about.
const similarWords = 6

// handleIssuesSimilar serves GET /{ns}/{name}/issues/similar?title=...,
// the new-issue form's Similar issues: the repo's issues whose titles
// share the most words with the title being typed, as a fragment the
// form's title box swaps in (htmx) as it changes. It is gated by read
// access and lists only the sources the viewer sees.
func (s *Server) handleIssuesSimilar(w http.ResponseWriter, r *http.Request) {
	rec, _ := s.opts.Repos.Get(r.Context(), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	user, _, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	if s.opts.IssueTrackers == nil {
		s.renderNotFound(w, r)
		return
	}
	rows, err := buildSimilarIssues(r.Context(), s.issuePageDepsFor(user, rec), *rec, issueViewerOf(user, rec), r.URL.Query().Get("title"))
	if err != nil {
		s.serverError(w, r, "similar issues failed", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.IssueSimilar(rows).Render(r.Context(), w)
}

// buildSimilarIssues is the issues whose titles share the most of title's
// words, over the list's title filter: one search per word (similarTerms),
// each issue scored by the words it matched, open ones first on a tie,
// then the newest update.
func buildSimilarIssues(ctx context.Context, d issuePageDeps, rec registry.Repo, viewer issueViewer, title string) ([]views.IssueRow, error) {
	terms := similarTerms(title)
	if len(terms) == 0 {
		return nil, nil
	}
	visible, err := visibleIssueSources(ctx, d, rec, viewer)
	if err != nil {
		return nil, err
	}
	type hit struct {
		it    issues.Item
		score int
	}
	hits := map[string]*hit{}
	for _, term := range terms {
		page, err := issues.ListSources(ctx, visible, issues.ListQuery{Title: term})
		if err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			k := issueLinkKey(it.Source.In.ID, it.Issue.Key)
			if h, ok := hits[k]; ok {
				h.score++
			} else {
				hits[k] = &hit{it: it, score: 1}
			}
		}
	}
	ranked := make([]*hit, 0, len(hits))
	for _, h := range hits {
		ranked = append(ranked, h)
	}
	slices.SortFunc(ranked, func(a, b *hit) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if ao, bo := a.it.Issue.State == connect.StateOpen, b.it.Issue.State == connect.StateOpen; ao != bo {
			if ao {
				return -1
			}
			return 1
		}
		return b.it.Issue.UpdatedAt.Compare(a.it.Issue.UpdatedAt)
	})
	links, _ := readIssueStacks(ctx, d.Stacks, rec.Namespace, rec.Name)
	var rows []views.IssueRow
	for _, h := range ranked[:min(len(ranked), similarMax)] {
		var link *views.IssueLinkedReview
		if l, ok := links[issueLinkKey(h.it.Source.In.ID, h.it.Issue.Key)]; ok {
			link = &l
		}
		rows = append(rows, issueRow(rec, h.it.Source, h.it.Issue, link, d.Now, d.PublicURL))
	}
	attachIssueStacks(ctx, d, rows)
	return rows, nil
}

// similarStop are words too common to say two titles are alike.
var similarStop = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "when": true, "not": true, "are": true, "but": true,
	"from": true, "into": true, "that": true, "this": true, "its": true, "has": true, "have": true, "was": true,
	"were": true, "can": true, "cant": true, "should": true, "does": true, "doesnt": true, "dont": true,
	"after": true, "before": true, "on": true, "in": true, "of": true, "to": true, "by": true, "is": true,
	"it": true, "an": true, "or": true, "be": true, "at": true, "as": true, "no": true, "all": true, "any": true,
}

// similarTerms is the words of title worth searching for, lower-cased,
// each cut to its stem ("refunds" and "refunded" search "refund") so a
// title's other forms match, at most similarWords of them, longest first.
func similarTerms(title string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(w) < 3 || similarStop[w] {
			continue
		}
		w = similarStem(w)
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return out[:min(len(out), similarWords)]
}

// similarStem drops a long word's common English ending.
func similarStem(w string) string {
	for _, end := range []string{"ing", "ed", "es", "s"} {
		if len(w) > len(end)+3 && strings.HasSuffix(w, end) {
			return strings.TrimSuffix(w, end)
		}
	}
	return w
}
