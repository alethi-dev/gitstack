package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// POST /api/v1/repos/{ns}/{name}/commits: a commit with no clone. The
// client sends the files it changed and the commit it fetched them from;
// the server builds the commit on that base and records it on the branch
// exactly as a push of it would (gitserver.Stacks.CommitFiles). The shape
// is documented in docs/api/commits.md.

const (
	// maxCommitRequestBytes caps the JSON body. Base64 grows content by a
	// third, so this admits about 24 MiB of files.
	maxCommitRequestBytes = 32 << 20
	// maxCommitFiles caps the edits in one commit.
	maxCommitFiles = 1000
	// maxCommitMessageBytes caps the commit message.
	maxCommitMessageBytes = 64 << 10
	// maxConcurrentCommits caps the commits being built at once: each
	// holds its decoded files in memory and runs git while it does.
	maxConcurrentCommits = 4
	// maxCommitsPerUser caps how many of those one account holds, so one
	// writer cannot take every slot.
	maxCommitsPerUser = 2
)

// commitBodyTimeout bounds how long a commit's body may take to arrive,
// so a client trickling bytes cannot hold a slot. A variable for tests.
var commitBodyTimeout = 60 * time.Second

// commitSlotSet admits at most maxConcurrentCommits commits at a time, and
// at most maxCommitsPerUser for one principal. The zero value is ready.
type commitSlotSet struct {
	mu     sync.Mutex
	total  int
	byUser map[string]int
}

// take reserves a slot for principal; ok is false when the server or that
// principal is at its cap. release frees it.
func (c *commitSlotSet) take(principal string) (release func(), ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.total >= maxConcurrentCommits || c.byUser[principal] >= maxCommitsPerUser {
		return nil, false
	}
	if c.byUser == nil {
		c.byUser = map[string]int{}
	}
	c.total++
	c.byUser[principal]++
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.total--
		if c.byUser[principal]--; c.byUser[principal] <= 0 {
			delete(c.byUser, principal)
		}
	}, true
}

// held is how many slots are taken.
func (c *commitSlotSet) held() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.total
}

// commitFilesBody is the request.
type commitFilesBody struct {
	Branch string `json:"branch"`
	// Base is the full id of the commit the files were fetched from.
	Base    string `json:"base"`
	Message string `json:"message"`
	// NewReview opens a review with the commit, titled Title (or the
	// message's first line).
	NewReview bool             `json:"new_review"`
	Title     string           `json:"title"`
	Files     []commitFileBody `json:"files"`
}

// commitFileBody is one file: its new contents, or a delete.
type commitFileBody struct {
	Path string `json:"path"`
	// Content is the file's bytes as text (Encoding "utf-8", the default)
	// or base64 (Encoding "base64"). Required unless Delete.
	Content  *string `json:"content"`
	Encoding string  `json:"encoding"`
	Delete   bool    `json:"delete"`
}

// commitFilesResponse is the answer.
type commitFilesResponse struct {
	Commit        string                 `json:"commit"`
	Branch        string                 `json:"branch"`
	Base          string                 `json:"base"`
	CreatedBranch bool                   `json:"created_branch"`
	Review        *committedReviewAnswer `json:"review"`
	// Warning says the commit is on the branch but recording it on its
	// review failed.
	Warning string `json:"warning,omitempty"`
}

type committedReviewAnswer struct {
	ReviewID string `json:"review_id"`
	Patchset int    `json:"patchset"`
	Kind     string `json:"kind"`
	Created  bool   `json:"created"`
	URL      string `json:"url"`
}

func (s *Server) handleRepoCommit(w http.ResponseWriter, r *http.Request) {
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	// The gates a push passes at the transport (httpapi/git.go), in the
	// same order; the git side runs the hook's own on the push it builds.
	ns, admin := repoRec.Namespace, s.isSiteAdmin(r)
	if !admin {
		if reason := s.repoReadOnlyReason(r.Context(), repoRec); reason.Trial() {
			s.captureReadOnlyRejection(r, ns, reason)
			writeErrDetails(w, http.StatusPaymentRequired, "plan_required", s.trialAPIMsg(reason),
				trialDetails(reason))
			return
		} else if reason != nil {
			s.captureReadOnlyRejection(r, ns, reason)
			writeErr(w, http.StatusForbidden, "plan_readonly", landReadOnlyMsg(reason))
			return
		}
		if s.syncQuotaExceeded(r.Context(), ns) {
			s.captureSyncQuotaRejection(r, ns)
			s.syncMeter.CountThrottled() // nil-safe
			writeErr(w, http.StatusForbidden, "sync_quota_exceeded",
				"this namespace has used its monthly sync-operation allowance; commits resume when it resets at the start of next month (UTC)")
			return
		}
	}
	if !s.storageWritable() {
		writeStorageReadOnlyJSON(w)
		return
	}
	release, ok := s.commitSlots.take(gitPrincipal(r))
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeErr(w, http.StatusServiceUnavailable, "commit_busy", "the server is building its maximum of concurrent commits (or yours); retry in a few seconds")
		return
	}
	defer release()

	// The body must arrive within commitBodyTimeout; the server itself
	// only bounds the headers.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(commitBodyTimeout))
	var body commitFilesBody
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCommitRequestBytes)).Decode(&body)
	_ = rc.SetReadDeadline(time.Time{})
	if err != nil {
		var tooBig *http.MaxBytesError
		var netErr net.Error
		if errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() {
			writeErr(w, http.StatusRequestTimeout, "request_timeout",
				fmt.Sprintf("the request body did not arrive within %s", commitBodyTimeout))
			return
		}
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "commit_too_large",
				fmt.Sprintf("the request is over %s; commit the files in smaller pieces", billing.FormatBytes(maxCommitRequestBytes)))
			return
		}
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	edits, contentBytes, ok := commitEdits(w, &body)
	if !ok {
		return
	}
	// The per-repo size caps and the per-push cap, as handleRPC applies
	// them to a pack: an API commit grows the repo by about its content.
	packCap, over := s.receivePackCap(r.Context(), ns, repoRec.Name, admin)
	switch {
	case over != nil:
		writeErr(w, http.StatusRequestEntityTooLarge, "repo_over_size_cap", repoOverCapAPIMsg(over))
		return
	case packCap > 0 && contentBytes > packCap:
		writeErr(w, http.StatusRequestEntityTooLarge, "commit_too_large", fmt.Sprintf(
			"the files are %s, over the %s this server allows for one push to this repository",
			billing.FormatBytes(contentBytes), billing.FormatBytes(packCap)))
		return
	}

	// The commit is the actor's (users.ResolveCommitIdentity), on a lane
	// too: each email they may choose is one the CLA gate accepts as the
	// lane owner's. A nil user (auth disabled) leaves both empty, and the
	// commit carries the server's identity.
	name, email := users.ResolveCommitIdentity(r.Context(), s.users, ctxUser(r), s.cfg.NoreplyHost())
	// Whatever the outcome, the attempt may have written into the repo
	// (a refused commit's quarantine, a kept review record): the next
	// admission re-measures it.
	defer s.storageCounter().Invalidate(ns, repoRec.Name)
	res, err := s.gitStacks().CommitFiles(r.Context(), gitserver.CommitFilesRequest{
		Repo:          repoID(repoRec),
		Branch:        body.Branch,
		Base:          body.Base,
		Edits:         edits,
		Message:       body.Message,
		Author:        gitserver.CommitAuthor{Name: name, Email: email},
		ActorULID:     actorULID(r),
		ActorAgent:    AgentToken(r.Context()),
		ActorToken:    scopedTokenID(r),
		NewReview:     body.NewReview,
		Title:         body.Title,
		DefaultBranch: repoRec.BaseBranch(),
	})
	if err != nil {
		writeStackErr(r.Context(), w, "commit_files", err)
		return
	}

	out := commitFilesResponse{Commit: res.Commit, Branch: res.Branch, Base: res.Base, CreatedBranch: res.CreatedBranch, Warning: res.Warning}
	if rv := res.Review; rv != nil {
		out.Review = &committedReviewAnswer{
			ReviewID: rv.ReviewID, Patchset: rv.Patchset, Kind: rv.Kind, Created: rv.Created,
			URL: s.publicBaseURL(r) + "/" + url.PathEscape(ns) + "/" + url.PathEscape(repoRec.Name) + "/reviews/" + url.PathEscape(rv.ReviewID),
		}
	}
	writeJSON(w, 200, out)
}

// commitEdits checks the request's shape and decodes its files, dropping
// each encoded copy once it is decoded. It returns the edits and the bytes
// they write; on ok=false the 400 has been written.
func commitEdits(w http.ResponseWriter, body *commitFilesBody) ([]gitserver.FileEdit, int64, bool) {
	bad := func(code, msg string) ([]gitserver.FileEdit, int64, bool) {
		writeErr(w, 400, code, msg)
		return nil, 0, false
	}
	switch {
	case body.Branch == "":
		return bad("bad_request", "branch is required")
	case body.Base == "":
		return bad("bad_request", "base is required: the full id of the commit the files came from")
	case body.Message == "":
		return bad("bad_request", "message is required")
	case len(body.Message) > maxCommitMessageBytes:
		return bad("bad_request", "message is too long")
	case len(body.Files) == 0:
		return bad("bad_request", "files is empty")
	case len(body.Files) > maxCommitFiles:
		return bad("bad_request", fmt.Sprintf("a commit takes at most %d files", maxCommitFiles))
	}
	edits := make([]gitserver.FileEdit, 0, len(body.Files))
	var total int64
	for i := range body.Files {
		f := &body.Files[i]
		if err := gitserver.ValidateCommitPath(f.Path); err != nil {
			writeErrDetails(w, 400, "invalid_path", fmt.Sprintf("%q: %v", f.Path, err), map[string]any{"path": f.Path})
			return nil, 0, false
		}
		if f.Delete {
			if f.Content != nil {
				return bad("bad_request", fmt.Sprintf("%s: a delete takes no content", f.Path))
			}
			edits = append(edits, gitserver.FileEdit{Path: f.Path, Delete: true})
			continue
		}
		if f.Content == nil {
			return bad("bad_request", fmt.Sprintf("%s: content is required (or set delete)", f.Path))
		}
		var content []byte
		switch f.Encoding {
		case "", "utf-8":
			content = []byte(*f.Content)
		case "base64":
			var err error
			if content, err = base64.StdEncoding.DecodeString(*f.Content); err != nil {
				return bad("bad_request", fmt.Sprintf("%s: content is not valid base64", f.Path))
			}
		default:
			return bad("bad_request", fmt.Sprintf("%s: encoding must be utf-8 or base64", f.Path))
		}
		f.Content = nil // the decoded copy is the one kept
		total += int64(len(content))
		edits = append(edits, gitserver.FileEdit{Path: f.Path, Content: content})
	}
	return edits, total, true
}
