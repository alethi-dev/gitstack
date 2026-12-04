package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/syntax/scopes"
	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

// MaxContextRequestLines caps how many hidden lines one expansion request may
// ask for. The diff-viewer requests at most this many per click (a huge
// "expand whole gap" is served in slices; the response echoes the effective
// range so the client keeps the remainder collapsed).
const MaxContextRequestLines = 2000

// contextBlobMaxBytes caps the blob read backing a context expansion. It is
// deliberately larger than diffHighlightMaxBytes: past 512 KiB the lines are
// served plain (the highlighter declines), past this cap the file is not
// expandable at all.
const contextBlobMaxBytes = 2 * 1024 * 1024

// Errors returned by ComputeContextLines; the handler maps them to status
// codes (404 / 413 / 422 respectively).
var (
	ErrContextFileNotFound = errors.New("file not found at sha")
	ErrContextTooLarge     = errors.New("blob too large for context expansion")
	ErrContextBinary       = errors.New("binary blob has no context lines")
)

// ContextLines is the wire shape of
// GET /api/v1/repos/{ns}/{name}/diff-context?path=…&sha=…&start=…&end=…
// — a 1-based inclusive range of unchanged lines from path's blob at commit
// sha, used by the diff viewer to reveal collapsed context between hunks.
// Mirrors ContextLinesResponse in ui/widgets/diff-viewer/gaps.ts.
//
// Start/End are the effective range after clamping to the file (and, in block
// mode, to the block-derived reveal — the enclosing semantic block's overlap
// with the range, stepping out to the next block in the gap when that block
// does not reach it; see blockRevealRange); both are 0 with empty Lines when
// nothing is in range. Block reports whether a semantic-block clamp was
// applied (false when the language has no block query, the parse declines, or
// no block overlaps the range — those serve the full requested range).
type ContextLines struct {
	Path       string        `json:"path"`
	SHA        string        `json:"sha"`
	Start      int           `json:"start"`
	End        int           `json:"end"`
	TotalLines int           `json:"total_lines"`
	Block      bool          `json:"block"`
	Lines      []ContextLine `json:"lines"`
}

// ContextLine is one revealed line. Line numbers are implicit: Lines[i] is
// line Start+i on the new side. HTML follows the same contract as
// DiffLine.HTML (empty → client tokenizer fallback).
type ContextLine struct {
	Content string `json:"content"`
	HTML    string `json:"html,omitempty"`
}

// ContextETag is the ETag for a context-lines response. sha is a commit SHA,
// so within one response-semantics version (sha, path, start, end, anchor)
// uniquely and immutably identify the bytes; anchor is 0 outside block mode.
// The leading version segment must be bumped whenever the response for the
// same inputs changes meaning (e.g. block-mode selection changes, blocks.scm
// edits) — clients hold these bodies in HTTP caches and revalidate by ETag,
// so an unbumped version keeps serving the old body via 304.
func ContextETag(sha, path string, start, end, anchor int) string {
	h := sha256.New()
	for _, part := range []string{"diff-context/v2", sha, path,
		strconv.Itoa(start), strconv.Itoa(end), strconv.Itoa(anchor)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}

// ComputeContextLines reads lines [start,end] (1-based, inclusive) of
// sha:path in the bare repo and returns them with the same server-side
// highlighting as the diff hunks. The range is clamped to the file's length;
// a start past EOF returns an empty Lines with TotalLines still set so the
// client can drop stale expanders.
//
// blockAnchor > 0 selects block mode: the range is additionally clamped to
// the smallest semantic block (tree-sitter block query) enclosing the anchor
// line — the hunk-boundary line adjacent to the gap — so "expand to enclosing
// block" reveals only the block's overlap with the gap. When that block does
// not reach into the gap, the reveal steps outward to the next block that
// does (see blockRevealRange) so a block-mode click never no-ops while hidden
// lines remain. Block=true marks a block clamp as applied; when the language
// has no block query, the parse declines, or no block overlaps the gap, the
// full requested range is served with Block=false.
func ComputeContextLines(ctx context.Context, diffs gitserver.Diffs, repo gitserver.RepoID, sha, path string, start, end, blockAnchor int) (*ContextLines, error) {
	if start < 1 || end < start {
		return nil, fmt.Errorf("invalid range %d..%d", start, end)
	}
	if end-start+1 > MaxContextRequestLines {
		return nil, fmt.Errorf("range %d..%d exceeds %d lines", start, end, MaxContextRequestLines)
	}
	info, rc, err := diffs.DiffBlob(ctx, gitserver.BlobRequest{Repo: repo, Commit: sha, Path: path, MaxBytes: contextBlobMaxBytes})
	if errors.Is(err, gitserver.ErrPathNotFound) {
		return nil, ErrContextFileNotFound
	}
	var body []byte
	if err == nil {
		body, err = io.ReadAll(rc)
		if cerr := rc.Close(); err == nil {
			err = cerr
		}
	}
	if errors.Is(err, gitserver.ErrBlobTooLarge) {
		return nil, ErrContextTooLarge
	}
	if err != nil {
		// The git side found sha:path, so a read failure here is a
		// server-side fault (pipe/start/read/wait error), not a missing
		// file: surface it as a plain error (handler → 500), not a
		// permanent-looking 404.
		return nil, fmt.Errorf("read blob %s for %s at %s failed", info.BlobSHA, path, sha)
	}
	blobSHA := info.BlobSHA
	if codesearch.IsBinary(body) {
		return nil, ErrContextBinary
	}

	lines := splitBlobLines(body)
	res := &ContextLines{Path: path, SHA: sha, TotalLines: len(lines), Lines: []ContextLine{}}
	if blockAnchor > 0 {
		if s, e, ok := blockRevealRange(path, body, blockAnchor, start, end); ok {
			res.Block = true
			start, end = s, e
		}
	}
	if start > len(lines) {
		return res, nil
	}
	if end > len(lines) {
		end = len(lines)
	}
	// Highlight the whole blob once (cached by blob SHA) and slice the range;
	// ok=false → plain content, client tokenizer fallback (same as hunks).
	html, _ := SharedHighlightCache().HighlightLines(blobSHA, path, body)
	res.Start, res.End = start, end
	for n := start; n <= end; n++ {
		cl := ContextLine{Content: lines[n-1]}
		if html != nil {
			cl.HTML = lineAt(html, n)
		}
		res.Lines = append(res.Lines, cl)
	}
	return res, nil
}

// blockRevealRange resolves the sub-range of [start,end] a block-mode
// expansion anchored at the 1-based anchor line should reveal, via the
// language's tree-sitter block query. The smallest block containing the
// anchor that reaches into the range wins (stepping out through parent
// blocks when the innermost one does not); when no block containing the
// anchor reaches the range, the reveal steps to the nearest block inside
// the range on the anchor's side, served together with the padding lines
// between it and the anchor. ok=false (fall back to the plain range) when
// the language has no bundled grammar/block query, the blob is over the
// highlight cap, the parse fails, or no block overlaps the range at all —
// block expansion degrades to "expand whole gap", never errors and never
// yields an empty reveal.
func blockRevealRange(path string, body []byte, anchor, start, end int) (s, e int, ok bool) {
	if len(body) > diffHighlightMaxBytes {
		return 0, 0, false
	}
	name, ok := scopes.Language(path)
	if !ok {
		return 0, 0, false
	}
	ranges, hasQuery, err := treesitter.BlockRanges(treesitter.LangID(name), body)
	if err != nil || !hasQuery {
		return 0, 0, false
	}
	overlaps := func(r treesitter.LineRange) bool {
		return r.StartLine <= end && start <= r.EndLine
	}
	// Smallest block containing the anchor that reaches into the range.
	var best treesitter.LineRange
	found := false
	for _, r := range ranges {
		if anchor < r.StartLine || anchor > r.EndLine || !overlaps(r) {
			continue
		}
		if !found || r.EndLine-r.StartLine < best.EndLine-best.StartLine {
			best, found = r, true
		}
	}
	if found {
		return max(start, best.StartLine), min(end, best.EndLine), true
	}
	// Nearest block inside the range on the anchor's side; the reveal runs
	// from the block's far edge through the anchor-facing edge of the range,
	// so the block and any padding up to the anchor open in one click. Edge
	// ties between nested blocks pick the innermost one — same ethos as the
	// smallest-wins rule above, keeping the walk one block per click.
	switch {
	case end < anchor: // expanding upward from the hunk below the gap
		for _, r := range ranges {
			if !overlaps(r) {
				continue
			}
			if !found || r.EndLine > best.EndLine ||
				(r.EndLine == best.EndLine && r.StartLine > best.StartLine) {
				best, found = r, true
			}
		}
		if found {
			return max(start, best.StartLine), end, true
		}
	case start > anchor: // expanding downward from the hunk above the gap
		for _, r := range ranges {
			if !overlaps(r) {
				continue
			}
			if !found || r.StartLine < best.StartLine ||
				(r.StartLine == best.StartLine && r.EndLine < best.EndLine) {
				best, found = r, true
			}
		}
		if found {
			return start, min(end, best.EndLine), true
		}
	}
	return 0, 0, false
}

// splitBlobLines splits a text blob into lines the way the diff does: one
// entry per source line, with a trailing newline NOT producing a final empty
// line (so line N of `git diff` maps to lines[N-1]).
func splitBlobLines(body []byte) []string {
	if len(body) == 0 {
		return nil
	}
	lines := strings.Split(string(body), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

// countBlobLines returns len(splitBlobLines(body)) without allocating the
// split — callers that only need the line count (NewBlobLines) may be looking
// at blobs up to contextBlobMaxBytes.
func countBlobLines(body []byte) int {
	if len(body) == 0 {
		return 0
	}
	n := bytes.Count(body, []byte{'\n'})
	if body[len(body)-1] != '\n' {
		n++
	}
	return n
}
