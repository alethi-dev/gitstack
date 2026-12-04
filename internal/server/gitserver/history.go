package gitserver

import (
	"context"
	"io"
	"strconv"
	"strings"
	"time"
)

// History reads commit history for the History pages, the commit page,
// the code browser's last-change bar and the navbar's commit lookup. A
// rev here is held to the reads' grammar (ParseRev) and resolved by git
// (git rev-parse rev^{commit}, where a tag outranks a branch of the same
// name), and path
// filters use git's history simplification; Reads.Log and ResolveRev are
// the code browser's in-process equivalents.
type History interface {
	// ResolveCommit resolves rev to a commit id. ErrUnknownRev when it
	// names none; a repo that cannot be read is another error.
	ResolveCommit(ctx context.Context, repo RepoID, rev string) (string, error)
	// BranchLog lists up to max commits reachable from rev, newest
	// first; More is true when the branch holds more. A rev that names
	// no commit lists none.
	BranchLog(ctx context.Context, repo RepoID, rev string, max int) (BranchLog, error)
	// DescribeCommits describes the commits shas (full ids name) in the
	// order given, or newest first.
	DescribeCommits(ctx context.Context, repo RepoID, shas []string, newestFirst bool) ([]LogEntry, error)
	// CommitMessages describes the commits shas (full ids) in the order
	// given, with their whole messages and author emails, for an API
	// client listing a review's commits. An id that names no commit fails
	// the read.
	CommitMessages(ctx context.Context, repo RepoID, shas []string) ([]CommitMessage, error)
	// CommitStats counts each commit's added and deleted lines against
	// its first parent. A merge, or a commit git reports no stat for, is
	// absent.
	CommitStats(ctx context.Context, repo RepoID, shas []string) (map[string]LineStats, error)
	// CountReachable counts the commits reachable from rev (0 when it
	// names no commit).
	CountReachable(ctx context.Context, repo RepoID, rev string) (int, error)
	// PathCommits lists up to max commits reachable from rev that touch
	// path (a literal path), newest first; none when rev names no
	// commit.
	PathCommits(ctx context.Context, repo RepoID, rev, path string, max int) ([]string, error)
	// CommitsByPrefix lists the commits whose ids start with prefix (a
	// validated hex prefix): of the first scan objects git finds (0 for
	// all), at most max commits (0 for all).
	CommitsByPrefix(ctx context.Context, repo RepoID, prefix string, scan, max int) ([]string, error)
	// FirstParentNeighbors walks rev's first-parent history, at most max
	// commits, looking for sha (a full id). A rev that names no commit
	// finds nothing.
	FirstParentNeighbors(ctx context.Context, repo RepoID, rev, sha string, max int) (Neighbors, error)
	// LastChange is the newest commit reachable from commit (a full id)
	// that touches path (a literal path; "" for the whole tree).
	LastChange(ctx context.Context, repo RepoID, commit, path string) (entry LogEntry, found bool, err error)
	// AuthorLog streams who wrote a branch's commits, for the
	// contribution chart's commit index: one AuthorLine per non-merge
	// commit reachable from the branch's tip and not from req.Since, in
	// topological order (a commit before its parents). When Since is "",
	// is not a commit, or is not an ancestor of the tip (history was
	// rewritten), it writes the whole history and reports Rewalked. A
	// branch that does not exist writes nothing and reports Tip "".
	AuthorLog(ctx context.Context, req AuthorLogRequest, w io.Writer) (AuthorLogResult, error)
}

// AuthorLogRequest names the branch AuthorLog walks and the tip a
// previous walk ended at ("" for none).
type AuthorLogRequest struct {
	Repo   RepoID
	Branch string
	Since  string
}

// AuthorLogResult is what an AuthorLog walk covered.
type AuthorLogResult struct {
	// Tip is the branch's tip the walk started from; "" when the branch
	// does not exist.
	Tip string
	// Rewalked is true when the walk covered the whole history rather
	// than Since..Tip: Since was "", unknown, or not an ancestor of Tip.
	Rewalked bool
}

// AuthorLine is one AuthorLog line: the commit id, its first parent's
// id ("" for a root), the author date as Unix seconds and the author
// email as the commit records it, tab-separated, then a newline.
// ParseAuthorLine reads one.
const AuthorLine = "%H%x09%P%x09%at%x09%ae"

// AuthorEntry is one parsed AuthorLog line.
type AuthorEntry struct {
	SHA         string
	FirstParent string
	At          time.Time
	Email       string
}

// ParseAuthorLine parses one AuthorLog line (without its newline); ok is
// false for a line that is not one.
func ParseAuthorLine(line string) (AuthorEntry, bool) {
	f := strings.SplitN(line, "\t", 4)
	if len(f) != 4 || f[0] == "" {
		return AuthorEntry{}, false
	}
	n, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return AuthorEntry{}, false
	}
	parent, _, _ := strings.Cut(f[1], " ")
	return AuthorEntry{SHA: f[0], FirstParent: parent, At: time.Unix(n, 0), Email: f[3]}, true
}

// LogEntry is one commit as the history lists show it.
type LogEntry struct {
	SHA string
	// CommitterTime is when the commit reached its branch; zero when git
	// printed a date that does not parse.
	CommitterTime time.Time
	AuthorName    string
	// Subject is git's %s: the message's first paragraph, joined onto
	// one line.
	Subject string
}

// CommitMessage is one commit with its whole message.
type CommitMessage struct {
	SHA         string
	AuthorName  string
	AuthorEmail string
	// CommitterTime is when the commit reached its branch; zero when git
	// printed a date that does not parse.
	CommitterTime time.Time
	// Subject is git's %s, the message's first paragraph joined onto one
	// line; Body is %b, the rest of the message with its trailing
	// newlines trimmed ("" for none).
	Subject string
	Body    string
}

// BranchLog is a page of a branch's history.
type BranchLog struct {
	Commits []LogEntry
	More    bool
}

// LineStats is a commit's line counts.
type LineStats struct {
	Added   int
	Deleted int
}

// Neighbors is where a commit sits on a first-parent walk.
type Neighbors struct {
	Found bool
	// Newer is the commit whose first parent the commit is ("" at the
	// walk's start); Older is the commit's first parent ("" for a root).
	Newer string
	Older string
}
