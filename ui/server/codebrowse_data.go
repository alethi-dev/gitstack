package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The code browser's read errors are the git side's, so errors.Is matches
// them whichever layer reports them.
var (
	// ErrUnknownRev is returned when a rev cannot be resolved.
	ErrUnknownRev = gitserver.ErrUnknownRev
	// ErrPathNotFound is returned when a path doesn't exist in the tree.
	ErrPathNotFound = gitserver.ErrPathNotFound
	// ErrNotATree is returned when a path resolves to a blob but a tree
	// was expected.
	ErrNotATree = gitserver.ErrNotATree
	// ErrNotABlob is returned when a path resolves to a tree but a blob
	// was expected.
	ErrNotABlob = gitserver.ErrNotABlob
	// ErrBlobTooLarge is returned when a blob exceeds maxBlobBytes. It
	// bounds the in-memory read so a multi-GB committed file can't OOM the
	// server when viewed.
	ErrBlobTooLarge = gitserver.ErrBlobTooLarge
	// ErrNotMarkdown is returned when a markdown render is asked of a path
	// that is not .md/.markdown.
	ErrNotMarkdown = errors.New("not a markdown file")
)

// maxBlobBytes caps how many bytes LoadBlobRaw will read into memory.
const maxBlobBytes = 25 << 20 // 25 MiB

// LoadTree returns the directory listing at (rev, path) in repo. path=""
// means the repo root. Entries are sorted with trees before blobs, then by
// name.
func LoadTree(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, rev, path string) (*TreeResponse, error) {
	t, err := openCodeTree(ctx, git, repo, rev)
	if err != nil {
		return nil, err
	}
	return t.list(ctx, path, true)
}

// codeTree is a read handle on one commit for the length of a request:
// rev is resolved once, however many directories and files the page then
// reads (a code-browse page lists the root, every expanded sidebar folder,
// and the directory or file it shows), so they all come from one commit.
type codeTree struct {
	git         gitserver.Reads
	repo        gitserver.RepoID
	rev         string
	resolvedSHA string
	// onBranch is true when rev named a branch (rather than a commit).
	onBranch bool
}

// openCodeTree resolves rev to a commit id. ErrUnknownRev when rev names
// no commit; a branch naming no commit is only reported by the reads.
func openCodeTree(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, rev string) (*codeTree, error) {
	resolved, err := git.ResolveRev(ctx, repo, rev)
	if err != nil {
		return nil, err
	}
	return &codeTree{git: git, repo: repo, rev: rev, resolvedSHA: resolved.SHA, onBranch: resolved.Branch}, nil
}

// list returns the directory listing at path. withSizes fills each blob
// entry's Size, which costs an object lookup per file; the sidebar, which
// never shows sizes, skips it.
func (t *codeTree) list(ctx context.Context, path string, withSizes bool) (*TreeResponse, error) {
	listings, err := t.git.ListTrees(ctx, gitserver.ListTreesRequest{
		Repo: t.repo, Commit: t.resolvedSHA, Paths: []string{path}, WithSizes: withSizes,
	})
	if err != nil {
		return nil, err
	}
	l := listings[0]
	switch l.State {
	case gitserver.TreeMissing:
		return nil, ErrPathNotFound
	case gitserver.TreeNotADir:
		return nil, ErrNotATree
	}
	return &TreeResponse{
		Path:        l.Path,
		Rev:         t.rev,
		ResolvedSHA: t.resolvedSHA,
		Entries:     treeEntries(l.Entries),
	}, nil
}

// lists lists several directories without sizes in one read, keyed by
// path. A directory that cannot be listed is absent.
func (t *codeTree) lists(ctx context.Context, paths []string) (map[string][]TreeEntry, error) {
	listings, err := t.git.ListTrees(ctx, gitserver.ListTreesRequest{Repo: t.repo, Commit: t.resolvedSHA, Paths: paths})
	if err != nil {
		return nil, err
	}
	out := make(map[string][]TreeEntry, len(listings))
	for _, l := range listings {
		if l.State == gitserver.TreeListed {
			out[l.Path] = treeEntries(l.Entries)
		}
	}
	return out, nil
}

func treeEntries(in []gitserver.TreeEntry) []TreeEntry {
	out := make([]TreeEntry, 0, len(in))
	for _, e := range in {
		kind := TreeEntryKindBlob
		if e.Kind == gitserver.EntryTree {
			kind = TreeEntryKindTree
		}
		out = append(out, TreeEntry{Name: e.Name, Kind: kind, Mode: e.Mode, Size: e.Size, SHA: e.SHA})
	}
	return out
}

// LoadBlobRaw returns the blob's raw bytes plus its object SHA, the
// resolved commit SHA, and the git file mode. Used by the ?raw=1 endpoint
// and by LoadBlob.
func LoadBlobRaw(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, rev, path string) (data []byte, blobSHA, resolvedSHA, mode string, err error) {
	t, err := openCodeTree(ctx, git, repo, rev)
	if err != nil {
		return nil, "", "", "", err
	}
	data, blobSHA, mode, err = t.readBlob(ctx, path)
	if err != nil {
		return nil, "", "", "", err
	}
	return data, blobSHA, t.resolvedSHA, mode, nil
}

// LoadBlobMarkdown renders a markdown blob at rev to sanitized HTML, the same
// output as the blob page's Preview tab: relative links and images resolve
// against rev. It returns the blob's object SHA alongside. Used by the
// ?render=markdown endpoint behind the review diff's Preview toggle; a path
// that is not .md/.markdown is ErrNotMarkdown.
func LoadBlobMarkdown(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, rev, path string) (html, blobSHA string, err error) {
	ns, name := repo.Namespace, repo.Name
	if !isMarkdownPath(path) {
		return "", "", ErrNotMarkdown
	}
	t, err := openCodeTree(ctx, git, repo, rev)
	if err != nil {
		return "", "", err
	}
	body, blobSHA, _, err := t.readBlob(ctx, path)
	if err != nil {
		return "", "", err
	}
	html, err = renderRepositoryMarkdownHTML(ctx, t, ns, name, path, blobSHA, string(body))
	if err != nil {
		return "", "", err
	}
	return html, blobSHA, nil
}

// readBlob reads the blob at path into memory, up to maxBlobBytes.
func (t *codeTree) readBlob(ctx context.Context, path string) (data []byte, blobSHA, mode string, err error) {
	return t.readBlobMax(ctx, path, maxBlobBytes)
}

// readBlobMax reads the blob at path into memory, refusing one larger
// than maxBytes with ErrBlobTooLarge before reading it.
func (t *codeTree) readBlobMax(ctx context.Context, path string, maxBytes int64) (data []byte, blobSHA, mode string, err error) {
	req := t.blobRequest(path)
	req.MaxBytes = maxBytes
	info, rd, err := t.git.OpenBlob(ctx, req)
	if err != nil {
		return nil, "", "", err
	}
	defer rd.Close()
	buf, err := io.ReadAll(rd)
	if err != nil {
		return nil, "", "", fmt.Errorf("blob read: %w", err)
	}
	return buf, info.BlobSHA, info.Mode, nil
}

func (t *codeTree) blobRequest(path string) gitserver.BlobRequest {
	return gitserver.BlobRequest{Repo: t.repo, Commit: t.resolvedSHA, Path: path, MaxBytes: maxBlobBytes}
}

// blobInfo is loadBlob for a file the page shows without its bytes (a
// raster image, which the browser loads from the raw URL): the size comes
// from the object header, and the body is never read. The file reads as
// binary, like any image loadBlob would have read.
func (t *codeTree) blobInfo(ctx context.Context, path string) (*BlobResponse, error) {
	info, err := t.git.StatBlob(ctx, t.blobRequest(path))
	if err != nil {
		return nil, err
	}
	// The raw endpoint refuses what readBlob would, so refuse it here too
	// rather than render a frame around an image that cannot load.
	if info.Size > maxBlobBytes {
		return nil, ErrBlobTooLarge
	}
	return &BlobResponse{
		Path:        strings.Trim(path, "/"),
		Rev:         t.rev,
		ResolvedSHA: t.resolvedSHA,
		BlobSHA:     info.BlobSHA,
		Mode:        info.Mode,
		Size:        info.Size,
		Binary:      true,
	}, nil
}

// LoadBlob returns the full BlobResponse for (rev, path), including the
// commit that last changed the path. It uses the supplied highlight cache
// for syntax-highlighted content_html. A nil cache skips highlighting
// (content_html stays empty).
func LoadBlob(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, rev, path string, cache *HighlightCache) (*BlobResponse, error) {
	t, err := openCodeTree(ctx, git, repo, rev)
	if err != nil {
		return nil, err
	}
	resp, err := t.loadBlob(ctx, path, cache)
	if err != nil {
		return nil, err
	}
	if resp.Path != "" {
		last, err := git.Log(ctx, gitserver.LogRequest{Repo: repo, From: resp.ResolvedSHA, Path: resp.Path, Limit: 1})
		if err == nil && len(last) == 1 {
			resp.LastCommitSHA = last[0].SHA
			resp.LastCommitAt = last[0].CommitterTime.Format(time.RFC3339)
		}
	}
	return resp, nil
}

// loadBlob is LoadBlob without the last change, which walks history (a
// git log per file): the blob page loads that separately, on demand.
func (t *codeTree) loadBlob(ctx context.Context, path string, cache *HighlightCache) (*BlobResponse, error) {
	body, blobSHA, mode, err := t.readBlob(ctx, path)
	if err != nil {
		return nil, err
	}
	resp := &BlobResponse{
		Path:        strings.Trim(path, "/"),
		Rev:         t.rev,
		ResolvedSHA: t.resolvedSHA,
		BlobSHA:     blobSHA,
		Mode:        mode,
		Size:        int64(len(body)),
	}
	if codesearch.IsBinary(body) {
		resp.Binary = true
		return resp, nil
	}
	lines := 0
	if int64(len(body)) <= BlobMaxRenderSize {
		lines = countBlobLines(body)
	}
	if int64(len(body)) > BlobMaxRenderSize || lines > BlobMaxRenderLines {
		resp.TooLarge = true
		return resp, nil
	}
	resp.LineCount = lines
	resp.body = body
	if cache != nil {
		html, lang, hErr := cache.Highlight(blobSHA, resp.Path, body)
		if hErr == nil {
			resp.ContentHTML = html
			resp.Lang = lang
		}
	}
	return resp, nil
}

// headBranch is the branch repo's HEAD names, or "HEAD" when that cannot
// be read or HEAD is detached, so callers always get a usable rev.
func headBranch(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID) string {
	refs, err := git.Refs(ctx, repo)
	if err != nil {
		return "HEAD"
	}
	return headBranchOf(refs)
}

// headBranchOf is headBranch from refs already read.
func headBranchOf(refs gitserver.Refs) string {
	if refs.DefaultBranch == "" {
		return "HEAD"
	}
	return refs.DefaultBranch
}

// TreeETag returns the ETag for a tree listing: a quoted, truncated
// sha256 over (resolved_sha, path). Stable across requests for the same
// commit + path.
func TreeETag(resolvedSHA, path string) string {
	h := sha256.New()
	h.Write([]byte(resolvedSHA))
	h.Write([]byte{0})
	h.Write([]byte(path))
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}
