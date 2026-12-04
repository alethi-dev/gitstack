package server

import "github.com/alethi-dev/gitstack/internal/syntax/scopes"

// BlobResponse is the JSON body of
// GET /api/v1/repos/{ns}/{name}/blob/{rev}/{path...}. The wire ships
// rendered content_html only (no raw text body) — callers fetch raw
// bytes via ?raw=1.
type BlobResponse struct {
	Path string `json:"path"`
	Rev  string `json:"rev"`
	// ResolvedSHA is the commit SHA the blob was read from.
	ResolvedSHA string `json:"resolved_sha"`
	// BlobSHA is the blob object SHA. Used (quoted) as the ETag.
	BlobSHA string `json:"blob_sha"`
	// Mode is the git file mode (e.g. "100644").
	Mode string `json:"mode"`
	// LastCommitSHA/LastCommitAt describe the newest commit at or before the
	// requested revision that changed this blob path.
	LastCommitSHA string `json:"last_commit_sha,omitempty"`
	LastCommitAt  string `json:"last_commit_at,omitempty"`
	// Size is the blob size in bytes.
	Size int64 `json:"size"`
	// Binary is true when the blob looks binary (NUL in the first 8 KiB).
	// Binary blobs carry no content_html; the UI links to ?raw=1.
	Binary bool `json:"binary"`
	// TooLarge is true when the blob exceeds BlobMaxRenderSize or
	// BlobMaxRenderLines. When true, content_html is empty and the UI
	// renders a "view raw" link.
	TooLarge bool `json:"too_large"`
	// Lang is the chroma-detected language name (e.g. "Go", "TypeScript").
	// Empty for binary or too-large blobs.
	Lang string `json:"lang,omitempty"`
	// LineCount is the line count for rendered utf-8 blobs. 0 for binary
	// or too-large blobs.
	LineCount int `json:"line_count"`
	// ContentHTML is the chroma-rendered <pre>…</pre> body for utf-8
	// blobs. Empty for binary or too-large blobs.
	ContentHTML string `json:"content_html,omitempty"`

	body []byte
}

// BlobMaxRenderSize is the largest blob (in bytes) that gets highlighted and
// rendered inline, and BlobMaxRenderLines the most lines. Above either, the
// response sets TooLarge=true and omits content_html. The blob page puts
// every line in the DOM at once, each wrapped in ~120 bytes of gutter and
// line markup before its tokens, so the page grows several times the size
// of the file: the byte cap bounds that, and the line cap bounds files of
// many short lines, whose wrappers outweigh their text.
const (
	BlobMaxRenderSize  = scopes.MaxBytes // 256 KiB
	BlobMaxRenderLines = 10000
)
