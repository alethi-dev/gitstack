package server

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The History filter box doubles as a jump box: a hex SHA prefix (4+ digits)
// or an R-id shows a "Jump to" dropdown with the matching commit or review.

// historyJumpMax caps how many commits a SHA prefix lists.
const historyJumpMax = 5

var (
	historySHAPrefixRe = regexp.MustCompile(`^[0-9a-f]{4,64}$`)
	historyReviewIDRe  = regexp.MustCompile(`^[rR][0-9]{1,9}$`)
)

// historyJumpable reports whether q is worth a jump lookup.
func historyJumpable(q string) bool {
	q = strings.TrimSpace(q)
	return historySHAPrefixRe.MatchString(strings.ToLower(q)) || historyReviewIDRe.MatchString(q)
}

// historyJump resolves q to the commits or review it names. landed ties a
// commit to the review that landed it.
func historyJump(ctx context.Context, reviews gitserver.ReviewReads, hist gitserver.History, repo gitserver.RepoID, q string, landed []landedEntry, people *historyPeople, c historyClock) views.HistoryJump {
	ns, name := repo.Namespace, repo.Name
	q = strings.TrimSpace(q)
	bySHA := map[string]*landedEntry{}
	for i := range landed {
		if sha := landed[i].Rev.LandedCommitSHA; sha != "" {
			bySHA[sha] = &landed[i]
		}
	}
	if historyReviewIDRe.MatchString(q) {
		return historyJumpReview(ctx, reviews, repo, "R"+q[1:], people, c)
	}
	prefix := strings.ToLower(q)
	if !historySHAPrefixRe.MatchString(prefix) {
		return views.HistoryJump{}
	}
	shas := commitsWithPrefix(ctx, hist, repo, prefix, historyJumpMax)
	if len(shas) == 0 {
		// A hex word that names no commit ("added", "face") is just a
		// search: no dropdown over the filtered list.
		return views.HistoryJump{}
	}
	out := views.HistoryJump{Title: "Jump to commit", Query: prefix}
	for _, bc := range describeCommits(ctx, hist, repo, shas) {
		it := views.HistoryJumpItem{
			SHA:       bc.SHA,
			Match:     bc.SHA[:len(prefix)],
			Rest:      historyShortSHA(bc.SHA)[min(len(prefix), 8):],
			Subject:   bc.Subject,
			CommitURL: "/" + ns + "/" + name + "/commit/" + bc.SHA,
			When:      historyJumpWhen(bc.At, c),
			WhenAt:    bc.At.UTC().Format(time.RFC3339),
		}
		if len(prefix) > 8 {
			it.Match, it.Rest = historyShortSHA(bc.SHA), ""
		}
		if e := bySHA[bc.SHA]; e != nil {
			it.ReviewID = e.Rev.ReviewID
			it.ReviewURL = historyReviewURL(ns, name, e.Rev.ReviewID)
			it.LandedBy = people.Person(ctx, e.Rev.LandedByULID).Name()
			if !e.At.IsZero() {
				it.When, it.WhenAt = historyJumpWhen(e.At, c), e.At.UTC().Format(time.RFC3339)
			}
		}
		out.Items = append(out.Items, it)
	}
	return out
}

// historyJumpReview is the dropdown for an R-id: the review, and the commit
// it landed as when it has landed.
func historyJumpReview(ctx context.Context, reviews gitserver.ReviewReads, repo gitserver.RepoID, id string, people *historyPeople, c historyClock) views.HistoryJump {
	ns, name := repo.Namespace, repo.Name
	out := views.HistoryJump{Title: "Jump to review", Query: id, Review: true}
	rec, err := reviews.Review(ctx, repo, id)
	if err != nil || rec.Review.Repo != ns+"/"+name {
		return out
	}
	r := &rec.Review
	it := views.HistoryJumpItem{
		ReviewID:  r.ReviewID,
		ReviewURL: historyReviewURL(ns, name, r.ReviewID),
		Subject:   titleOrUntitledText(r.Title),
		Status:    r.Status,
	}
	if r.Status == store.StatusLanded && r.LandedCommitSHA != "" {
		it.SHA = r.LandedCommitSHA
		it.Rest = historyShortSHA(r.LandedCommitSHA)
		it.CommitURL = "/" + ns + "/" + name + "/commit/" + r.LandedCommitSHA
		it.LandedBy = people.Person(ctx, r.LandedByULID).Name()
		if at, err := time.Parse(time.RFC3339, r.LandedAt); err == nil {
			it.When, it.WhenAt = historyJumpWhen(at, c), at.UTC().Format(time.RFC3339)
		}
	}
	out.Items = append(out.Items, it)
	return out
}

func historyReviewURL(ns, name, id string) string {
	return "/" + ns + "/" + name + "/reviews/" + url.PathEscape(id)
}

func titleOrUntitledText(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(untitled)"
	}
	return s
}

func historyJumpWhen(t time.Time, c historyClock) string {
	return t.In(c.Loc).Format("Jan 2 15:04")
}

// commitsWithPrefix lists up to max commit ids starting with prefix (a
// validated lowercase hex string of 4+ digits); none when the lookup
// fails.
func commitsWithPrefix(ctx context.Context, hist gitserver.History, repo gitserver.RepoID, prefix string, max int) []string {
	shas, err := hist.CommitsByPrefix(ctx, repo, prefix, 0, max)
	if err != nil {
		return nil
	}
	return shas
}

// describeCommits reads subject and committer date for shas, in order;
// none when the read fails.
func describeCommits(ctx context.Context, hist gitserver.History, repo gitserver.RepoID, shas []string) []branchCommit {
	entries, err := hist.DescribeCommits(ctx, repo, shas, false)
	if err != nil {
		return nil
	}
	return branchCommits(entries)
}

// errNoJump means a jump submit found no single target.
var errNoJump = errors.New("no unique jump target")

// historyJumpTarget is where submitting the form with q goes when q names
// exactly one commit or review: the commit page for a SHA, the review page
// for an R-id.
func historyJumpTarget(j views.HistoryJump) (string, error) {
	if len(j.Items) != 1 {
		return "", errNoJump
	}
	it := j.Items[0]
	if j.Review || it.CommitURL == "" {
		return it.ReviewURL, nil
	}
	return it.CommitURL, nil
}
