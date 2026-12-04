package httpapi

import (
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// GET /api/v1/repos/{ns}/{name}/log?rev=&path=&limit=
//
// The commits reachable from rev, newest first, optionally only those that
// touch path (a literal file or folder path, not a glob). rev defaults to
// the default branch; limit defaults to logDefaultLimit and is capped at
// logMaxLimit. more says whether older commits were left out.

const (
	logDefaultLimit = 50
	logMaxLimit     = 500
)

// logResponse is the JSON body of GET .../log.
type logResponse struct {
	Rev         string      `json:"rev"`
	ResolvedSHA string      `json:"resolved_sha"`
	Path        string      `json:"path,omitempty"`
	Commits     []logCommit `json:"commits"`
	More        bool        `json:"more"`
}

// logCommit is one commit in a log.
type logCommit struct {
	SHA        string `json:"sha"`
	AuthorName string `json:"author_name"`
	// CommittedAt is the committer date, RFC 3339; "" when git recorded
	// one that does not parse.
	CommittedAt string `json:"committed_at"`
	Subject     string `json:"subject"`
}

func (s *Server) handleRepoLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, ok := readLimit(w, q.Get("limit"), logDefaultLimit)
	if !ok {
		return
	}
	limit = min(limit, logMaxLimit)
	path, ok := cleanReadPath(w, q.Get("path"))
	if !ok {
		return
	}
	rev, sha, ok := s.resolveReadRev(w, r, q.Get("rev"))
	if !ok {
		return
	}
	repo := ctxRepo(r).RepoID()
	out := logResponse{Rev: rev, ResolvedSHA: sha, Path: path, Commits: []logCommit{}}
	var entries []gitserver.LogEntry
	if path == "" {
		bl, err := s.history.BranchLog(r.Context(), repo, sha, limit)
		if err != nil {
			writeInternalErr(r.Context(), w, "log_failed", err)
			return
		}
		entries, out.More = bl.Commits, bl.More
	} else {
		// One past the limit says whether there are more.
		shas, err := s.history.PathCommits(r.Context(), repo, sha, path, limit+1)
		if err != nil {
			writeInternalErr(r.Context(), w, "log_failed", err)
			return
		}
		if len(shas) > limit {
			shas, out.More = shas[:limit], true
		}
		if entries, err = s.history.DescribeCommits(r.Context(), repo, shas, false); err != nil {
			writeInternalErr(r.Context(), w, "log_failed", err)
			return
		}
	}
	for _, e := range entries {
		out.Commits = append(out.Commits, newLogCommit(e))
	}
	writeReadJSON(w, out)
}

func newLogCommit(e gitserver.LogEntry) logCommit {
	c := logCommit{SHA: e.SHA, AuthorName: e.AuthorName, Subject: e.Subject}
	if !e.CommitterTime.IsZero() {
		c.CommittedAt = e.CommitterTime.UTC().Format(time.RFC3339)
	}
	return c
}
