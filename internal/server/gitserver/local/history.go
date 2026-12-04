package local

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// The history reads run git log and rev-list with the same arguments the
// web UI ran against the repo path before they moved here, so lists,
// counts and path filters are unchanged, and so is their git process
// count: each read that takes a rev resolves it first, one rev-parse of
// its own.

var _ gitserver.History = (*Server)(nil)

// historyFormat is a log line: id, committer date, author name, subject.
const historyFormat = "--format=tformat:%H%x1f%cI%x1f%an%x1f%s"

// ResolveCommit implements gitserver.History.
func (s *Server) ResolveCommit(ctx context.Context, repo gitserver.RepoID, rev string) (string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ResolveCommit", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (string, error) {
		return resolveCommitRev(ctx, bare, rev)
	})
}

// resolveCommitRev turns a caller-selected revision into a full commit id
// with `git rev-parse`. rev must be in the reads' grammar
// (gitserver.ParseRev), so git is never asked for a history search or a
// reflog (ErrInvalidRev); --end-of-options guarantees rev is treated as a
// revision even when it is option-shaped or begins with '-'; ^{commit}
// makes the lookup fail for anything that is not a commit. ErrUnknownRev
// when it names none (rev-parse's quiet exit 1); any other failure (a
// missing or corrupt repo) is an error of its own.
func resolveCommitRev(ctx context.Context, bare, rev string) (string, error) {
	if !gitserver.ValidRev(rev) {
		return "", gitserver.ErrInvalidRev
	}
	cmd := gitCommand(ctx, bare, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 && stderr.Len() == 0 {
			return "", gitserver.ErrUnknownRev
		}
		return "", fmt.Errorf("rev-parse: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	sha := strings.TrimSpace(stdout.String())
	if sha == "" {
		return "", gitserver.ErrUnknownRev
	}
	return sha, nil
}

// runOut runs cmd, feeding it stdin when not nil, and returns its stdout;
// a failure carries git's stderr.
func runOut(cmd *exec.Cmd, stdin io.Reader) ([]byte, error) {
	var out, errb bytes.Buffer
	cmd.Stdin = stdin
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// parseLogEntries parses historyFormat lines.
func parseLogEntries(out []byte) []gitserver.LogEntry {
	var entries []gitserver.LogEntry
	for ln := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
		f := strings.SplitN(ln, "\x1f", 4)
		if len(f) != 4 {
			continue
		}
		at, _ := time.Parse(time.RFC3339, f[1])
		entries = append(entries, gitserver.LogEntry{SHA: f[0], CommitterTime: at, AuthorName: f[2], Subject: f[3]})
	}
	return entries
}

// BranchLog implements gitserver.History. The rev is resolved to a full
// commit id before it reaches git log, so an option-shaped branch name is
// never read as a flag.
func (s *Server) BranchLog(ctx context.Context, repo gitserver.RepoID, rev string, max int) (gitserver.BranchLog, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.BranchLog", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (gitserver.BranchLog, error) {
		sha, err := resolveCommitRev(ctx, bare, rev)
		if err != nil {
			return gitserver.BranchLog{}, nil
		}
		out, err := runOut(gitCommand(ctx, bare, "log", "--max-count="+strconv.Itoa(max+1), historyFormat, "--end-of-options", sha), nil)
		if err != nil {
			return gitserver.BranchLog{}, err
		}
		commits := parseLogEntries(out)
		if len(commits) > max {
			return gitserver.BranchLog{Commits: commits[:max], More: true}, nil
		}
		return gitserver.BranchLog{Commits: commits}, nil
	})
}

// DescribeCommits implements gitserver.History with git log --no-walk,
// which shows just the named commits.
func (s *Server) DescribeCommits(ctx context.Context, repo gitserver.RepoID, shas []string, newestFirst bool) ([]gitserver.LogEntry, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.DescribeCommits", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) ([]gitserver.LogEntry, error) {
		if len(shas) == 0 {
			return nil, nil
		}
		walk := "--no-walk=unsorted"
		if newestFirst {
			walk = "--no-walk"
		}
		args := append([]string{"log", walk, historyFormat, "--end-of-options"}, shas...)
		out, err := runOut(gitCommand(ctx, bare, args...), nil)
		if err != nil {
			return nil, fmt.Errorf("log: %w", err)
		}
		return parseLogEntries(out), nil
	})
}

// commitMessageFormat is a commit's fields, each ended by a NUL (-z ends
// the last): id, author name, author email, committer date, subject,
// body. No field of a commit git writes holds a NUL.
const commitMessageFormat = "--format=tformat:%H%x00%an%x00%ae%x00%cI%x00%s%x00%b"

// commitMessageFields is how many fields commitMessageFormat prints.
const commitMessageFields = 6

// CommitMessages implements gitserver.History with git log --no-walk
// over shas, in the order given.
func (s *Server) CommitMessages(ctx context.Context, repo gitserver.RepoID, shas []string) ([]gitserver.CommitMessage, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CommitMessages", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) ([]gitserver.CommitMessage, error) {
		if len(shas) == 0 {
			return nil, nil
		}
		args := append([]string{"log", "--no-walk=unsorted", "-z", commitMessageFormat, "--end-of-options"}, shas...)
		out, err := runOut(gitCommand(ctx, bare, args...), nil)
		if err != nil {
			return nil, fmt.Errorf("log: %w", err)
		}
		return parseCommitMessages(out)
	})
}

// parseCommitMessages parses commitMessageFormat records.
func parseCommitMessages(out []byte) ([]gitserver.CommitMessage, error) {
	fields := strings.Split(string(out), "\x00")
	if n := len(fields); n > 0 && fields[n-1] == "" {
		fields = fields[:n-1]
	}
	if len(fields)%commitMessageFields != 0 {
		return nil, fmt.Errorf("log: %d fields, not whole commits", len(fields))
	}
	msgs := make([]gitserver.CommitMessage, 0, len(fields)/commitMessageFields)
	for i := 0; i < len(fields); i += commitMessageFields {
		f := fields[i : i+commitMessageFields]
		if !isFullSHA(f[0]) {
			return nil, fmt.Errorf("log: record %d starts with %q, not a commit id", i/commitMessageFields, f[0])
		}
		at, _ := time.Parse(time.RFC3339, f[3])
		msgs = append(msgs, gitserver.CommitMessage{
			SHA: f[0], AuthorName: f[1], AuthorEmail: f[2], CommitterTime: at,
			Subject: f[4], Body: strings.TrimRight(f[5], "\n"),
		})
	}
	return msgs, nil
}

// CommitStats implements gitserver.History with git log --shortstat over
// shas (full ids from git's own output).
func (s *Server) CommitStats(ctx context.Context, repo gitserver.RepoID, shas []string) (map[string]gitserver.LineStats, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CommitStats", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (map[string]gitserver.LineStats, error) {
		out := map[string]gitserver.LineStats{}
		if len(shas) == 0 {
			return out, nil
		}
		args := append([]string{"log", "--no-walk=unsorted", "--shortstat", "--format=tformat:%x1e%H", "--end-of-options"}, shas...)
		body, err := runOut(gitCommand(ctx, bare, args...), nil)
		if err != nil {
			return out, err
		}
		for chunk := range strings.SplitSeq(string(body), "\x1e") {
			lines := strings.Split(strings.TrimSpace(chunk), "\n")
			if len(lines) < 2 {
				continue
			}
			var st gitserver.LineStats
			for part := range strings.SplitSeq(lines[len(lines)-1], ",") {
				fields := strings.Fields(part)
				if len(fields) < 2 {
					continue
				}
				n, _ := strconv.Atoi(fields[0])
				switch {
				case strings.HasPrefix(fields[1], "insertion"):
					st.Added = n
				case strings.HasPrefix(fields[1], "deletion"):
					st.Deleted = n
				}
			}
			out[strings.TrimSpace(lines[0])] = st
		}
		return out, nil
	})
}

// CountReachable implements gitserver.History.
func (s *Server) CountReachable(ctx context.Context, repo gitserver.RepoID, rev string) (int, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CountReachable", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (int, error) {
		sha, err := resolveCommitRev(ctx, bare, rev)
		if err != nil {
			return 0, nil
		}
		out, err := runOut(gitCommand(ctx, bare, "rev-list", "--count", "--end-of-options", sha), nil)
		if err != nil {
			return 0, err
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
		return n, nil
	})
}

// PathCommits implements gitserver.History. path is a literal pathspec:
// no glob or other magic.
func (s *Server) PathCommits(ctx context.Context, repo gitserver.RepoID, rev, path string, max int) ([]string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.PathCommits", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) ([]string, error) {
		sha, err := resolveCommitRev(ctx, bare, rev)
		if err != nil {
			return nil, nil
		}
		out, err := runOut(gitCommand(ctx, bare, "rev-list",
			"--max-count="+strconv.Itoa(max), "--end-of-options", sha, "--", ":(literal)"+path), nil)
		if err != nil {
			return nil, err
		}
		return strings.Fields(string(out)), nil
	})
}

// CommitsByPrefix implements gitserver.History: git rev-parse
// --disambiguate lists the objects with the prefix (exiting 0 with no
// output when there are none), and cat-file --batch-check keeps the
// commits.
func (s *Server) CommitsByPrefix(ctx context.Context, repo gitserver.RepoID, prefix string, scan, max int) ([]string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CommitsByPrefix", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) ([]string, error) {
		out, err := runOut(gitCommand(ctx, bare, "rev-parse", "--disambiguate="+prefix), nil)
		if err != nil {
			return nil, fmt.Errorf("rev-parse: %w", err)
		}
		objs := strings.Fields(string(out))
		if scan > 0 && len(objs) > scan {
			objs = objs[:scan]
		}
		if len(objs) == 0 {
			return nil, nil
		}
		typed, err := runOut(gitCommand(ctx, bare, "cat-file", "--batch-check=%(objectname) %(objecttype)"),
			strings.NewReader(strings.Join(objs, "\n")+"\n"))
		if err != nil {
			return nil, fmt.Errorf("cat-file: %w", err)
		}
		var shas []string
		for ln := range strings.SplitSeq(string(typed), "\n") {
			sha, typ, ok := strings.Cut(strings.TrimSpace(ln), " ")
			if ok && typ == "commit" && store.ValidSHA(sha) {
				shas = append(shas, sha)
				if len(shas) == max {
					break
				}
			}
		}
		return shas, nil
	})
}

// FirstParentNeighbors implements gitserver.History. The walk streams and
// stops at sha, so a recent commit costs a few lines of output.
func (s *Server) FirstParentNeighbors(ctx context.Context, repo gitserver.RepoID, rev, sha string, max int) (gitserver.Neighbors, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.FirstParentNeighbors", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (gitserver.Neighbors, error) {
		tip, err := resolveCommitRev(ctx, bare, rev)
		if err != nil || !isFullSHA(tip) || !isFullSHA(sha) {
			return gitserver.Neighbors{}, nil
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		cmd := gitCommand(ctx, bare, "rev-list",
			"--first-parent", "--parents", "--max-count="+strconv.Itoa(max),
			"--end-of-options", tip)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return gitserver.Neighbors{}, err
		}
		if err := cmd.Start(); err != nil {
			return gitserver.Neighbors{}, err
		}
		sc := bufio.NewScanner(out)
		prev := ""
		var n gitserver.Neighbors
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) == 0 {
				continue
			}
			if f[0] == sha {
				n.Found, n.Newer = true, prev
				if len(f) > 1 {
					n.Older = f[1]
				}
				break
			}
			prev = f[0]
		}
		if n.Found {
			// The rest of the walk is not needed: stop git rather than drain it.
			cancel()
			_ = cmd.Wait()
			return n, nil
		}
		if err := cmd.Wait(); err != nil {
			return gitserver.Neighbors{}, err
		}
		return gitserver.Neighbors{}, sc.Err()
	})
}

// LastChange implements gitserver.History.
func (s *Server) LastChange(ctx context.Context, repo gitserver.RepoID, commit, path string) (gitserver.LogEntry, bool, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.LastChange", attribute.String("repo", repo.String()))
	defer endSpan()
	var (
		entry gitserver.LogEntry
		found bool
	)
	err := s.readRepo(ctx, repo, func(bare string) error {
		var err error
		entry, found, err = lastChange(ctx, bare, commit, path)
		return err
	})
	return entry, found, err
}

// lastChange is LastChange in the bare repo at bare.
func lastChange(ctx context.Context, bare, commit, path string) (gitserver.LogEntry, bool, error) {
	args := []string{"log", "-1", "--format=%H%x1f%cI%x1f%an%x1f%s", "--end-of-options", commit}
	if path != "" {
		args = append(args, "--", ":(literal)"+path)
	}
	out, err := runOut(gitCommand(ctx, bare, args...), nil)
	if err != nil {
		return gitserver.LogEntry{}, false, err
	}
	f := strings.SplitN(strings.TrimRight(string(out), "\n"), "\x1f", 4)
	if len(f) != 4 || !isFullSHA(f[0]) {
		return gitserver.LogEntry{}, false, nil
	}
	at, _ := time.Parse(time.RFC3339, f[1])
	return gitserver.LogEntry{SHA: f[0], CommitterTime: at, AuthorName: f[2], Subject: f[3]}, true, nil
}

// isFullSHA reports whether s is a full lowercase SHA-1 or SHA-256 hex id.
func isFullSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
