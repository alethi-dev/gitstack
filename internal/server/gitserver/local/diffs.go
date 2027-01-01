package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// The diff reads the review, commit and uncovered pages are built from.
// They run the same git commands the web UI ran against the repo path
// before they moved here, so their answers and their git process counts
// are unchanged; the caches below moved with them.

var _ gitserver.Diffs = (*Server)(nil)

// emptyTreeSHA is git's well-known empty tree, the diff base of a root
// commit.
const emptyTreeSHA = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// resolveBase returns base unchanged when non-empty. A bottom-of-stack
// patchset records BaseSHA="" (the socket.baseSHAFor sentinel) meaning
// "diff against merge-base(tip, base branch)", matching the land path's
// rebaseSliceOnto. Running `git diff "" <tip>` would otherwise fatal with
// exit 128. baseBranch is passed as refs/heads/<name> after
// --end-of-options so a name shaped like an option can never be read as
// one.
func resolveBase(ctx context.Context, bare, base, tip, baseBranch string) (string, error) {
	if base != "" {
		return base, nil
	}
	out, err := gitCommand(ctx, bare, "merge-base", "--end-of-options", tip, "refs/heads/"+baseBranch).Output()
	if err != nil {
		return "", fmt.Errorf("resolve empty base via merge-base(%s, %s): %w", tip, baseBranch, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// mergeBase is `git merge-base a b`, for resolved commit ids;
// --end-of-options keeps that true for git even if a caller ever passes a
// name.
func mergeBase(ctx context.Context, bare, a, b string) (string, error) {
	out, err := gitCommand(ctx, bare, "merge-base", "--end-of-options", a, b).Output()
	if err != nil {
		return "", fmt.Errorf("merge-base(%s, %s): %w", a, b, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// FileList implements gitserver.Diffs with `git diff -M --numstat` joined
// to the cached `--name-status` by path.
func (s *Server) FileList(ctx context.Context, repo gitserver.RepoID, rng gitserver.DiffRange) (gitserver.FileList, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.FileList", attribute.String("repo", repo.String()))
	defer endSpan()
	list := func(bare string) (gitserver.FileList, error) {
		base, err := resolveBase(ctx, bare, rng.Base, rng.Tip, rng.BaseBranch)
		if err != nil {
			return gitserver.FileList{}, err
		}
		files, err := cachedFileList(ctx, bare, base, rng.Tip)
		if err != nil {
			return gitserver.FileList{}, err
		}
		return gitserver.FileList{Base: base, Files: files}, nil
	}
	if rng.Rewrite != "" {
		v, err := s.viewRewrite(ctx, repo, rng.Rewrite)
		if err != nil {
			return gitserver.FileList{}, err
		}
		defer v.Close()
		return list(v.Dir())
	}
	return readBare(ctx, s, repo, list)
}

// cachedFileList is base..tip's file list through fileListCache. Both git
// commands write NUL-ended paths (-z), so a path is listed as it is, not
// in the C-quoted form git prints a non-ASCII name in otherwise.
func cachedFileList(ctx context.Context, bare, base, tip string) ([]gitserver.FileChange, error) {
	key := diffPairKey(bare, base, tip)
	if files, ok := fileListCache.get(key); ok {
		return files, nil
	}
	numOut, err := gitBytes(ctx, bare, numstatArgs(base, tip)...)
	if err != nil {
		return nil, err
	}
	rows, err := gitcmd.ParseNumstatZ(numOut)
	if err != nil {
		return nil, err
	}
	statusByPath, err := cachedNameStatus(ctx, bare, base, tip)
	if err != nil {
		return nil, err
	}
	files := []gitserver.FileChange{}
	for _, r := range rows {
		st := statusByPath[r.Path]
		status := st.status
		if status == "" {
			status = "M"
		}
		files = append(files, gitserver.FileChange{
			Path: r.Path, OldPath: st.oldPath, Status: status,
			Added: r.Added, Removed: r.Removed, Binary: r.Binary,
		})
	}
	fileListCache.put(key, files)
	return cloneChanges(files), nil
}

// numstatArgs is the git command whose rows give a file list its counts
// (cachedFileList), and a review's size its numbers (patchsetSize).
func numstatArgs(base, tip string) []string {
	return []string{"diff", "--no-ext-diff", "--no-textconv", "-M", "--numstat", "-z", base, tip}
}

// cachedNameStatus is `git diff -M --name-status base tip` by new path,
// through nameStatusCache.
func cachedNameStatus(ctx context.Context, bare, base, tip string) (map[string]nameStatus, error) {
	key := diffPairKey(bare, base, tip)
	if rows, ok := nameStatusCache.get(key); ok {
		return rows, nil
	}
	out, err := gitCommand(ctx, bare, "diff", "--no-ext-diff", "--no-textconv", "-M", "--name-status", "-z", base, tip).Output()
	if err != nil {
		return nil, err
	}
	rows, err := parseNameStatus(out)
	if err != nil {
		return nil, err
	}
	nameStatusCache.put(key, rows)
	return rows, nil
}

// nameStatus is one name-status row: git's letter and, for a rename or
// copy, the old path.
type nameStatus struct {
	status  string
	oldPath string
}

// parseNameStatus reads `git diff --name-status -z` output by new path.
func parseNameStatus(out []byte) (map[string]nameStatus, error) {
	parsed, err := gitcmd.ParseNameStatusZ(out)
	if err != nil {
		return nil, err
	}
	rows := make(map[string]nameStatus, len(parsed))
	for _, r := range parsed {
		rows[r.Path] = nameStatus{status: r.Status[:1], oldPath: r.OldPath}
	}
	return rows, nil
}

// FileDiff implements gitserver.Diffs: the file's row comes from the
// cached name-status (a path-scoped diff alone cannot see a rename), then
// one targeted `git diff` streams to w.
func (s *Server) FileDiff(ctx context.Context, req gitserver.FileDiffRequest, w io.Writer) (gitserver.FileDiffInfo, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.FileDiff")
	defer endSpan()
	if req.Range.Rewrite != "" {
		v, err := s.viewRewrite(ctx, req.Repo, req.Range.Rewrite)
		if err != nil {
			return gitserver.FileDiffInfo{}, err
		}
		defer v.Close()
		return fileDiff(ctx, v.Dir(), req, w)
	}
	var info gitserver.FileDiffInfo
	err := s.readStreaming(ctx, req.Repo, w, func(bare string, w io.Writer) error {
		var err error
		info, err = fileDiff(ctx, bare, req, w)
		return err
	})
	return info, err
}

// fileDiff is FileDiff in the bare repo at bare.
func fileDiff(ctx context.Context, bare string, req gitserver.FileDiffRequest, w io.Writer) (gitserver.FileDiffInfo, error) {
	base, err := resolveBase(ctx, bare, req.Range.Base, req.Range.Tip, req.Range.BaseBranch)
	if err != nil {
		return gitserver.FileDiffInfo{}, err
	}
	statusByPath, err := cachedNameStatus(ctx, bare, base, req.Range.Tip)
	if err != nil {
		return gitserver.FileDiffInfo{}, err
	}
	row, ok := statusByPath[req.Path]
	if !ok {
		return gitserver.FileDiffInfo{Base: base}, gitserver.ErrPathNotFound
	}
	info := gitserver.FileDiffInfo{
		Base:   base,
		Change: gitserver.FileChange{Path: req.Path, OldPath: row.oldPath, Status: row.status},
	}
	// Pathspec: include the old path for renames so -M pairs them. Each
	// is literal, so a name holding *, ? or [ or starting with : names
	// only itself.
	paths := []string{literalPathspec(req.Path)}
	if row.status == "R" && row.oldPath != "" {
		paths = []string{literalPathspec(row.oldPath), literalPathspec(req.Path)}
	}
	args := append([]string{"diff", "--no-ext-diff", "--no-textconv", "-M", "--no-color", "--unified=3", base, req.Range.Tip, "--"}, paths...)
	truncated, err := streamLimited(gitCommand(ctx, bare, args...), req.MaxBytes, w)
	if err != nil {
		return gitserver.FileDiffInfo{}, err
	}
	info.Truncated = truncated
	return info, nil
}

// literalPathspec is path as a pathspec that matches it alone, with no
// glob or magic.
func literalPathspec(path string) string { return ":(literal)" + path }

// streamLimited runs cmd and copies at most limit bytes of its stdout to
// w. When there is more, it stops reading, kills git (its stdout is still
// blocked on the full pipe) and reports truncated, so a pathologically
// large diff bounds memory at the cap instead of buffering it whole.
func streamLimited(cmd *exec.Cmd, limit int64, w io.Writer) (truncated bool, err error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	if err := cmd.Start(); err != nil {
		return false, err
	}
	n, copyErr := io.Copy(w, io.LimitReader(stdout, limit))
	if copyErr == nil && n == limit {
		// One more byte decides whether the output went past the cap.
		var probe [1]byte
		if m, _ := io.ReadFull(stdout, probe[:]); m > 0 {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return true, nil
		}
	}
	if copyErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return false, copyErr
	}
	if err := cmd.Wait(); err != nil {
		return false, err
	}
	return false, nil
}

// DiffBlob implements gitserver.Diffs with `git rev-parse <rev>:<path>`
// and `git cat-file blob`, which accept a tree id as readily as a commit.
func (s *Server) DiffBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.DiffBlob")
	defer endSpan()
	view := s.viewRepo
	if req.Rewrite != "" {
		view = func(ctx context.Context, repo gitserver.RepoID) (repolock.View, error) {
			return s.viewRewrite(ctx, repo, req.Rewrite)
		}
	}
	v, err := view(ctx, req.Repo)
	if err != nil {
		return gitserver.BlobInfo{}, nil, err
	}
	info, rd, err := diffBlob(ctx, v.Dir(), req)
	if err != nil && v.Recover(ctx, err) {
		info, rd, err = diffBlob(ctx, v.Dir(), req)
	}
	if err != nil {
		v.Close()
		return gitserver.BlobInfo{}, nil, err
	}
	return info, viewReader{ReadCloser: rd, v: v}, nil
}

// diffBlob is DiffBlob in the bare repo at bare.
func diffBlob(ctx context.Context, bare string, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	if strings.HasPrefix(req.Path, "./") || strings.HasPrefix(req.Path, "../") {
		// git reads these as relative to a working tree, which a bare
		// repo has none of (rev-parse exits 128), so they name nothing.
		return gitserver.BlobInfo{}, nil, gitserver.ErrPathNotFound
	}
	shaOut, err := gitCommand(ctx, bare, "rev-parse", "--verify", "--quiet", req.Commit+":"+req.Path).Output()
	if err != nil {
		// A cancelled request or a broken repo is not a missing path:
		// rev-parse --verify --quiet exits 1 only when the object is not
		// there.
		if cerr := ctx.Err(); cerr != nil {
			return gitserver.BlobInfo{}, nil, cerr
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return gitserver.BlobInfo{}, nil, gitserver.ErrPathNotFound
		}
		return gitserver.BlobInfo{}, nil, fmt.Errorf("rev-parse %s:%s: %w", req.Commit, req.Path, err)
	}
	sha := strings.TrimSpace(string(shaOut))
	if sha == "" {
		return gitserver.BlobInfo{}, nil, gitserver.ErrPathNotFound
	}
	cmd := gitCommand(ctx, bare, "cat-file", "blob", sha)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return gitserver.BlobInfo{}, nil, err
	}
	if err := cmd.Start(); err != nil {
		return gitserver.BlobInfo{}, nil, err
	}
	return gitserver.BlobInfo{BlobSHA: sha}, &blobReader{cmd: cmd, r: stdout, limit: req.MaxBytes}, nil
}

// blobReader streams cat-file's stdout, failing with ErrBlobTooLarge once
// it has read past limit (it reads at most limit+1 bytes). Close waits for
// a git read to EOF and reports one that did not finish cleanly; it kills
// a git whose read stopped early, which would otherwise block on the
// pipe.
type blobReader struct {
	cmd   *exec.Cmd
	r     io.Reader
	limit int64
	n     int64
	eof   bool
}

func (b *blobReader) Read(p []byte) (int, error) {
	if b.limit > 0 && int64(len(p)) > b.limit+1-b.n {
		p = p[:b.limit+1-b.n]
	}
	n, err := b.r.Read(p)
	b.n += int64(n)
	if b.limit > 0 && b.n > b.limit {
		return 0, gitserver.ErrBlobTooLarge
	}
	if errors.Is(err, io.EOF) {
		b.eof = true
	}
	return n, err
}

func (b *blobReader) Close() error {
	if !b.eof {
		_ = b.cmd.Process.Kill()
		_ = b.cmd.Wait()
		return nil
	}
	return b.cmd.Wait()
}

// CommitDiff implements gitserver.Diffs: the commit is read in-process,
// its first parent's tree with git rev-parse.
func (s *Server) CommitDiff(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.CommitDiff, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CommitDiff", attribute.String("repo", repo.String()))
	defer endSpan()
	return readGit(ctx, s, repo, func(r *gogit.Repository, bare string) (gitserver.CommitDiff, error) {
		c, err := resolveCommit(ctx, r, bare, rev)
		if err != nil {
			return gitserver.CommitDiff{}, err
		}
		out := gitserver.CommitDiff{Commit: commitFrom(c), Base: emptyTreeSHA, BaseTree: emptyTreeSHA}
		if len(c.ParentHashes) > 0 {
			out.Base = c.ParentHashes[0].String()
			if out.BaseTree, err = commitTreeSHA(ctx, bare, out.Base); err != nil {
				return gitserver.CommitDiff{}, err
			}
		}
		return out, nil
	})
}

// CommitTree implements gitserver.Diffs.
func (s *Server) CommitTree(ctx context.Context, repo gitserver.RepoID, commit string) (string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CommitTree", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (string, error) {
		return commitTreeSHA(ctx, bare, commit)
	})
}

// MergeBase implements gitserver.Diffs with git merge-base. git exits 1
// with nothing on stderr when the commits share no history, which is an
// answer, not a failure.
func (s *Server) MergeBase(ctx context.Context, repo gitserver.RepoID, a, b string) (string, bool, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.MergeBase", attribute.String("repo", repo.String()))
	defer endSpan()
	var (
		base string
		ok   bool
	)
	err := s.readRepo(ctx, repo, func(bare string) error {
		var err error
		base, ok, err = mergeBaseOf(ctx, bare, a, b)
		return err
	})
	return base, ok, err
}

// mergeBaseOf is MergeBase in the bare repo at bare.
func mergeBaseOf(ctx context.Context, bare, a, b string) (string, bool, error) {
	cmd := gitCommand(ctx, bare, "merge-base", "--end-of-options", a, b)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 && stderr.Len() == 0 {
			return "", false, nil
		}
		return "", false, fmt.Errorf("merge-base: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	base := strings.TrimSpace(stdout.String())
	return base, base != "", nil
}

func cloneChanges(in []gitserver.FileChange) []gitserver.FileChange {
	out := make([]gitserver.FileChange, len(in))
	copy(out, in)
	return out
}
