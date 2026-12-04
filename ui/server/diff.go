package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// DiffETag is the per-file diff ETag: a quoted hex digest of a format
// token and the content identity (tip_sha, base_sha, base_tree_sha, path)
// joined with NUL. Review id / patchset number are deliberately excluded:
// the four inputs identify the diff bytes for one format version, so two
// patchsets sharing a tip share an ETag. Bump the "diff/N" token when the
// same inputs start producing a different body.
func DiffETag(tipSHA, baseSHA, baseTreeSHA, path string) string {
	h := sha256.New()
	for _, part := range []string{"diff/2", tipSHA, baseSHA, baseTreeSHA, path} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}

// ErrFileNotInDiff is returned by ComputeFileDiff when the requested file is
// not part of the base→tip diff (the handler maps it to 404).
var ErrFileNotInDiff = errors.New("file not part of patchset diff")

// diffTooLargeBytes caps the raw `git diff` output we will parse. Beyond it
// we return too_large=true with no hunks so the renderer can show a stub
// rather than freeze on a multi-megabyte file. (Spec default; see Q18.)
const diffTooLargeBytes = 512 * 1024

// ComputeFileDiff computes one file's diff between base and tip in repo:
// the git side classifies the file (so renames resolve their old path,
// which a path-scoped diff alone cannot detect) and streams its unified
// diff, which is parsed into hunks and highlighted here. An empty base is
// resolved to merge-base(tip, baseBranch) (bottom-of-stack sentinel).
// Parsed diffs are cached by the resolved base, so a cached diff never
// goes stale and empty-base requests don't collide across branches.
func ComputeFileDiff(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, base, tip, baseTree, baseBranch, file string) (*FileDiff, error) {
	if base != "" {
		if fd, ok := reviewHunkCache.get(hunkCacheKey(repo, base, tip, baseTree, file)); ok {
			return fd, nil
		}
	}
	var out bytes.Buffer
	info, err := diffs.FileDiff(ctx, gitserver.FileDiffRequest{
		Repo:     repo,
		Range:    gitserver.DiffRange{Base: base, Tip: tip, BaseBranch: baseBranch},
		Path:     file,
		MaxBytes: diffTooLargeBytes,
	}, &out)
	if errors.Is(err, gitserver.ErrPathNotFound) {
		return nil, ErrFileNotInDiff
	}
	if err != nil {
		return nil, err
	}
	cacheKey := hunkCacheKey(repo, info.Base, tip, baseTree, file)
	if base == "" {
		if fd, ok := reviewHunkCache.get(cacheKey); ok {
			return fd, nil
		}
	}
	status, oldPath := fileDiffStatus(info.Change)
	fd := &FileDiff{
		Path:        file,
		Status:      status,
		TipSHA:      tip,
		BaseSHA:     info.Base,
		BaseTreeSHA: baseTree,
	}
	if status == "renamed" && oldPath != "" {
		op := oldPath
		fd.OldPath = &op
	}
	// Either side being an image is enough: a rename away from .png still
	// has an old-side preview worth showing.
	fd.Image = isImagePath(file) || (oldPath != "" && isImagePath(oldPath))
	if info.Truncated {
		// Over diffTooLargeBytes: a stub instead of a renderer frozen on a
		// multi-megabyte file.
		fd.TooLarge = true
		fd.Hunks = nil
		reviewHunkCache.put(cacheKey, fd)
		return fd, nil
	}
	if err := parseHunksInto(fd, out.Bytes()); err != nil {
		return nil, err
	}
	highlightFileDiff(ctx, diffs, repo, fd)
	reviewHunkCache.put(cacheKey, fd)
	return fd, nil
}

// fileDiffStatus is a diff row's status as the diff viewer names it
// (added|modified|deleted|renamed), and a rename's old path. A copy reads
// as an added file.
func fileDiffStatus(c gitserver.FileChange) (status, oldPath string) {
	status = diffStatusWord(c.Status)
	if c.Status == "R" {
		oldPath = c.OldPath
	}
	return status, oldPath
}

// highlightFileDiff fills DiffLine.HTML with server-side tree-sitter
// highlighting (the same engine as the blob view), so the diff pane renders
// the same colors as the tree view instead of the client's lightweight
// tokenizer. Context/added lines map to the new blob; deleted lines map to the
// old blob. Anything the highlighter declines (unsupported language, binary, or
// an over-cap blob) leaves HTML empty and the client falls back.
func highlightFileDiff(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, fd *FileDiff) {
	if fd.Binary || fd.TooLarge || len(fd.Hunks) == 0 {
		return
	}
	cache := SharedHighlightCache()

	var newLines, oldLines []string
	if fd.Status != "deleted" {
		// Read up to the context-expansion cap (not just the highlight cap) so
		// NewBlobLines — which drives the below-last-hunk expander — stays
		// available for files the highlighter declines. HighlightLines applies
		// its own diffHighlightMaxBytes guard internally.
		if sha, body, ok := readBlobLimited(ctx, diffs, repo, fd.TipSHA, fd.Path, contextBlobMaxBytes); ok {
			fd.NewBlobLines = countBlobLines(body)
			newLines, _ = cache.HighlightLines(sha, fd.Path, body)
		}
	}
	if fd.Status != "added" {
		oldPath := fd.Path
		if fd.OldPath != nil && *fd.OldPath != "" {
			oldPath = *fd.OldPath
		}
		if sha, body, ok := readBlobLimited(ctx, diffs, repo, fd.BaseSHA, oldPath, diffHighlightMaxBytes); ok {
			oldLines, _ = cache.HighlightLines(sha, oldPath, body)
		}
	}
	if newLines == nil && oldLines == nil {
		return
	}
	for hi := range fd.Hunks {
		for li := range fd.Hunks[hi].Lines {
			ln := &fd.Hunks[hi].Lines[li]
			if ln.Kind == "del" {
				if ln.OldNum != nil {
					ln.HTML = lineAt(oldLines, *ln.OldNum)
				}
				continue
			}
			if ln.NewNum != nil {
				ln.HTML = lineAt(newLines, *ln.NewNum)
			}
		}
	}
}

// lineAt returns the 1-based line n from lines, or "" when out of range.
func lineAt(lines []string, n int) string {
	if n >= 1 && n <= len(lines) {
		return lines[n-1]
	}
	return ""
}

// readBlobLimited reads the file at rev:path (rev a commit or a tree), up
// to limit bytes, with its blob id. ok is false when the path is absent at
// rev, on any git error, or when the blob exceeds limit (the read stops at
// limit+1 bytes, so a small change in a huge file doesn't buffer the whole
// blob).
func readBlobLimited(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, rev, path string, limit int64) (sha string, body []byte, ok bool) {
	info, rc, err := diffs.DiffBlob(ctx, gitserver.BlobRequest{Repo: repo, Commit: rev, Path: path, MaxBytes: limit})
	if err != nil {
		return "", nil, false
	}
	body, err = io.ReadAll(rc)
	if cerr := rc.Close(); err != nil || cerr != nil {
		return "", nil, false
	}
	return info.BlobSHA, body, true
}
