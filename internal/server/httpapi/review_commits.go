package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// GET /api/v1/repos/{ns}/{name}/reviews/{review_id}/commits?patchset=
//
// A review patchset's commits, oldest first (the order the patchset
// records them in), with their messages, authors and line counts.
// patchset defaults to the latest. The author's handle is the review
// author's when the commit was written with one of their commit emails:
// their account email, the other emails GitHub verified for them, and
// their GitHub noreply forms, matched the way the contribution chart
// credits commits (activity.Directory), so an email another user also
// holds is nobody's. It is "" for any other email, so the API never says
// whose another email is; the email itself is still left out, as the web
// UI's history views leave it out. The ETag covers the whole answer.
// Shape: docs/api/review-content.md.

// reviewCommitsResponse is the JSON body of GET .../reviews/{id}/commits.
type reviewCommitsResponse struct {
	ReviewID string         `json:"review_id"`
	Patchset int            `json:"patchset"`
	Commits  []reviewCommit `json:"commits"`
}

// reviewCommit is one commit of a patchset.
type reviewCommit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
	// Body is the message after its first paragraph, "" (left out) for
	// none.
	Body   string             `json:"body,omitempty"`
	Author reviewCommitAuthor `json:"author"`
	// CommittedAt is the committer date, RFC 3339; "" when git recorded
	// one that does not parse.
	CommittedAt string `json:"committed_at"`
	// Additions and Deletions count the commit's lines against its first
	// parent.
	Additions int `json:"additions"`
	Deletions int `json:"deletions"`
}

// reviewCommitAuthor is who wrote a commit: the review author's handle
// when the author email is theirs ("" otherwise) and the name git
// recorded.
type reviewCommitAuthor struct {
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

func (s *Server) handleReviewCommits(w http.ResponseWriter, r *http.Request) {
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, http.StatusBadRequest, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	psNum, ok := readPatchsetParam(w, r)
	if !ok {
		return
	}
	repo := ctxRepo(r).RepoID()
	rec, err := s.reviews.Review(r.Context(), repo, reviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, http.StatusNotFound, "unknown_review_id", "no such review")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "load_review", err)
		return
	}
	ps, ok := reviewPatchset(&rec.Review, psNum)
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown_patchset", "no such patchset")
		return
	}
	msgs, err := s.history.CommitMessages(r.Context(), repo, ps.CommitSHAs)
	if err != nil {
		writeInternalErr(r.Context(), w, "log_failed", err)
		return
	}
	stats, err := s.history.CommitStats(r.Context(), repo, ps.CommitSHAs)
	if err != nil {
		writeInternalErr(r.Context(), w, "log_failed", err)
		return
	}
	author, err := s.reviewAuthor(r.Context(), rec.Review.AuthorULID)
	if err != nil {
		writeInternalErr(r.Context(), w, "load_author", err)
		return
	}
	out := reviewCommitsResponse{ReviewID: reviewID, Patchset: ps.Num, Commits: make([]reviewCommit, 0, len(msgs))}
	for _, m := range msgs {
		c := reviewCommit{
			SHA: m.SHA, Subject: m.Subject, Body: m.Body,
			Author:    reviewCommitAuthor{Handle: author.handleOf(m.AuthorEmail), Name: m.AuthorName},
			Additions: stats[m.SHA].Added, Deletions: stats[m.SHA].Deleted,
		}
		if !m.CommitterTime.IsZero() {
			c.CommittedAt = m.CommitterTime.UTC().Format(time.RFC3339)
		}
		out.Commits = append(out.Commits, c)
	}
	writeJSONETag(w, r, out)
}

// readPatchsetParam reads ?patchset=: 0 (the latest) when absent, else a
// positive number.
func readPatchsetParam(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("patchset")
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		writeErr(w, http.StatusBadRequest, "bad_request", "patchset must be a positive integer")
		return 0, false
	}
	return n, true
}

// reviewPatchset is rev's patchset numbered num, or its latest for 0.
func reviewPatchset(rev *store.Review, num int) (store.Patchset, bool) {
	for i := len(rev.Patchsets) - 1; i >= 0; i-- {
		if num == 0 || rev.Patchsets[i].Num == num {
			return rev.Patchsets[i], true
		}
	}
	return store.Patchset{}, false
}

// reviewAuthor matches commit author emails to the review author alone,
// the way the contribution chart's commit index matches them (an
// activity.Directory over the author's commit emails), plus GitStack's
// noreply address for their handle on any host (users.GitStackNoreplyHandle),
// which the commits the server writes for them may carry
// (users.CommitIdentity) and a domain change keeps. The chart counts that
// address only on commits the server wrote; here it names the author of a
// review's own commits, which are evidence of the author and of no one
// else. The directory holds only the author, so it cannot see an email
// another user also holds; reviewAuthor leaves those out itself, as the
// chart's directory over every user would.
type reviewAuthor struct {
	dir    *activity.Directory // nil when the author is not a user
	handle string
}

func (s *Server) reviewAuthor(ctx context.Context, authorULID string) (reviewAuthor, error) {
	u, ok := s.users.ByULID(ctx, authorULID)
	if !ok {
		return reviewAuthor{}, nil
	}
	verified, err := s.users.Emails(ctx, u.ULID)
	if err != nil {
		return reviewAuthor{}, err
	}
	own := func(email string) (bool, error) {
		if email == "" {
			return false, nil
		}
		held, err := s.users.EmailHeldByOthers(ctx, u.ULID, email)
		return !held, err
	}
	cu := activity.CommitUser{
		ULID: u.ULID, Handle: u.Handle,
		GitHubID: u.GitHubID, GitHubLogin: u.GitHubLogin,
	}
	if ok, err := own(u.Email); err != nil {
		return reviewAuthor{}, err
	} else if ok {
		cu.Email = u.Email
	}
	for _, e := range verified {
		if ok, err := own(e.Address); err != nil {
			return reviewAuthor{}, err
		} else if ok {
			cu.Emails = append(cu.Emails, e.Address)
		}
	}
	return reviewAuthor{dir: activity.NewDirectory([]activity.CommitUser{cu}), handle: u.Handle}, nil
}

// handleOf is the review author's handle when email is one of theirs,
// else "".
func (a reviewAuthor) handleOf(email string) string {
	if a.dir == nil {
		return ""
	}
	if h, gitstack := users.GitStackNoreplyHandle(email); gitstack {
		if h == strings.ToLower(a.handle) {
			return a.handle
		}
		return ""
	}
	if _, _, ok := a.dir.Match(email); !ok {
		return ""
	}
	return a.handle
}

// writeJSONETag writes body as JSON with a strong ETag of its bytes, or a
// 304 when the request's If-None-Match already holds it. It saves the
// transfer, not the work: for an answer with no cheaper content key.
func writeJSONETag(w http.ResponseWriter, r *http.Request, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		writeInternalErr(r.Context(), w, "encode", err)
		return
	}
	b = append(b, '\n')
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// etagMatches reports whether an If-None-Match header names etag: "*" or
// any listed tag, compared weakly (a W/ prefix is ignored).
func etagMatches(header, etag string) bool {
	for _, tag := range strings.Split(header, ",") {
		tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
		if tag == "*" || tag == etag {
			return true
		}
	}
	return false
}
