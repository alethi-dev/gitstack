package policy

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// A review mirrored from a GitHub pull request is recorded as written by
// the server's bot (AuthorULID); the person who wrote the change is the
// PR's author, a GitHub account (OriginAuthorID, and its login
// OriginAuthor), which the review keeps after an eject. Wherever a
// review's author is left out (their own LGTM never counts, they are not
// asked to review it, it involves them), the GitStack accounts linked to
// that GitHub account are left out with the bot. They do not become the
// author for anything the author may do (land, automerge, abandon):
// CanLandReview and the capabilities still go by AuthorULID.

// IsPRAuthor reports whether the GitHub account a user linked (githubID,
// githubLogin) wrote the pull request rev mirrors or was ejected from.
// It matches on GitHub's user id, which a rename keeps, or on the login
// compared without case, as GitHub's are: the login alone covers a
// review recorded without an id, and on one with an id it can only leave
// out more accounts, never count a PR author's LGTM. A GitStack handle is
// never compared: it is fixed at signup and need not match the login.
func IsPRAuthor(rev *store.Review, githubID int64, githubLogin string) bool {
	if rev == nil || (rev.OriginAuthor == "" && rev.OriginAuthorID == 0) {
		return false
	}
	if rev.OriginAuthorID != 0 && githubID == rev.OriginAuthorID {
		return true
	}
	return rev.OriginAuthor != "" && githubLogin != "" && strings.EqualFold(rev.OriginAuthor, githubLogin)
}

// AbandonAbsorbPushIDPrefix starts the BranchPushID of the patchset an
// abandon writes on the review above the abandoned one, which absorbs its
// commits: "server-abandon-<abandoned review id>".
const AbandonAbsorbPushIDPrefix = "server-abandon-"

// ReviewAuthors is who counts as rev's author: its AuthorULID, then
// prAuthors (PRAuthors.Of), then everyone who pushed content to it, each
// once.
//
// Whoever pushed a patchset that changed the review's content (any kind
// but a rebase, which replays the review's own change onto a new base)
// wrote part of what is up for approval, so their LGTM never counts on it,
// as the author's doesn't: a writer who pushes into someone else's review
// or a contributor's lane can't then approve what they pushed. It stays
// so after later pushes by others, which may carry their code on.
//
// An abandon's absorb patchset (AbandonAbsorbPushIDPrefix) is not its
// actor's: it moves the abandoned review's commits, which they did not
// write. Those commits' authors are the abandoned review's, which
// PRAuthors.Lookup adds when it has a review loader.
func ReviewAuthors(rev *store.Review, prAuthors []string) []string {
	var out []string
	add := func(ulid string) {
		if ulid != "" && !containsULID(out, ulid) {
			out = append(out, ulid)
		}
	}
	if rev != nil {
		add(rev.AuthorULID)
	}
	for _, ulid := range prAuthors {
		add(ulid)
	}
	if rev != nil {
		for _, ps := range rev.Patchsets {
			if ps.Kind != store.PatchsetKindRebase && !strings.HasPrefix(ps.BranchPushID, AbandonAbsorbPushIDPrefix) {
				add(ps.PushedByULID)
			}
		}
	}
	return out
}

// PRAuthors finds the accounts linked to a review's PR author and, with a
// review loader (WithReviews), the authors of the reviews an abandon
// absorbed into it. It reads the accounts once, the first time a review
// with a PR author is asked about, so one is made per request and shared
// by every review it judges. Safe for concurrent use. A nil *PRAuthors
// finds no one.
type PRAuthors struct {
	accounts *prAccountCache
	reviews  func(ctx context.Context, reviewID string) (*store.Review, error)
}

// prAccountCache is the accounts a PRAuthors reads once, shared by the
// PRAuthors WithReviews makes from it.
type prAccountCache struct {
	us users.Store

	mu     sync.Mutex
	loaded bool
	all    []users.User
	err    error
}

// NewPRAuthors finds PR authors among us's accounts; nil us finds no one.
func NewPRAuthors(us users.Store) *PRAuthors {
	return &PRAuthors{accounts: &prAccountCache{us: us}}
}

// WithReviews is a PRAuthors that shares p's read of the accounts and
// also follows the reviews an abandon absorbed into the review
// (AbandonAbsorbPushIDPrefix), loaded by id with load: one per repo, from
// one made per request. Without a loader a PRAuthors finds no absorbed
// authors.
func (p *PRAuthors) WithReviews(load func(ctx context.Context, reviewID string) (*store.Review, error)) *PRAuthors {
	if p == nil {
		return nil
	}
	return &PRAuthors{accounts: p.accounts, reviews: load}
}

// Lookup lists the accounts whose linked GitHub account is rev's PR
// author (IsPRAuthor), then the authors (ReviewAuthors) of every review
// an abandon absorbed into rev, and into those, each once; nil for a
// review with none. Two accounts can match the PR author (one renamed on
// GitHub and has not signed in since, so another carries its old login):
// both are listed, so a stale login errs toward not counting an LGTM. A
// failed load of an absorbed review is its error.
func (p *PRAuthors) Lookup(ctx context.Context, rev *store.Review) ([]string, error) {
	if p == nil || rev == nil {
		return nil, nil
	}
	out, err := p.prAuthors(ctx, rev)
	if err != nil {
		return nil, err
	}
	absorbed, err := p.absorbedAuthors(ctx, rev)
	if err != nil {
		return nil, err
	}
	for _, ulid := range absorbed {
		if !containsULID(out, ulid) {
			out = append(out, ulid)
		}
	}
	return out, nil
}

// prAuthors is the accounts linked to rev's PR author.
func (p *PRAuthors) prAuthors(ctx context.Context, rev *store.Review) ([]string, error) {
	a := p.accounts
	if a == nil || a.us == nil || (rev.OriginAuthor == "" && rev.OriginAuthorID == 0) {
		return nil, nil
	}
	a.mu.Lock()
	if !a.loaded {
		a.all, a.err = a.us.All(ctx)
		a.loaded = true
	}
	all, err := a.all, a.err
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range all {
		if all[i].ULID != "" && IsPRAuthor(rev, all[i].GitHubID, all[i].GitHubLogin) {
			out = append(out, all[i].ULID)
		}
	}
	return out, nil
}

// absorbedAuthors is the authors of the reviews an abandon absorbed into
// rev, followed through their own absorbs, each review once.
func (p *PRAuthors) absorbedAuthors(ctx context.Context, rev *store.Review) ([]string, error) {
	if p.reviews == nil {
		return nil, nil
	}
	var out []string
	seen := map[string]bool{rev.ReviewID: true}
	queue := AbsorbedReviewIDs(rev)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		src, err := p.reviews(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("load %s, absorbed into %s: %w", id, rev.ReviewID, err)
		}
		for _, ulid := range ReviewAuthors(src, nil) {
			if !containsULID(out, ulid) {
				out = append(out, ulid)
			}
		}
		queue = append(queue, AbsorbedReviewIDs(src)...)
	}
	return out, nil
}

// AbsorbedReviewIDs is the ids of the reviews an abandon absorbed into
// rev, as its absorb patchsets name them (AbandonAbsorbPushIDPrefix).
func AbsorbedReviewIDs(rev *store.Review) []string {
	if rev == nil {
		return nil
	}
	var out []string
	for _, ps := range rev.Patchsets {
		if id, ok := strings.CutPrefix(ps.BranchPushID, AbandonAbsorbPushIDPrefix); ok && id != "" {
			out = append(out, id)
		}
	}
	return out
}

// Of is Lookup for a display: a failed read is logged and finds no one,
// so the display may count the PR author's LGTM. That fails open on
// purpose, unlike the other display reads: the land gate uses Lookup and
// refuses, and a failed account read also fails sign-in.
func (p *PRAuthors) Of(ctx context.Context, rev *store.Review) []string {
	out, err := p.Lookup(ctx, rev)
	if err != nil {
		log.WarnContext(ctx, "pr author accounts", "review_id", rev.ReviewID, "err", err)
		return nil
	}
	return out
}
