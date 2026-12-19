package server

// FileDiff is one file's diff as served by
// GET /api/v1/repos/{ns}/{name}/reviews/{id}/diff?file=…&patchset=…
//
// Wire shape is snake_case (spec §New JSON endpoints) and mirrors
// ui/widgets/diff-viewer/types.ts — contract_diff_test.go pins parity.
// old_num/new_num are null (not 0) when a line is absent on that side;
// old_path is null unless the file was renamed.
type FileDiff struct {
	Path        string     `json:"path"`
	OldPath     *string    `json:"old_path"`      // non-null only for renames
	Status      string     `json:"status"`        // added|modified|deleted|renamed
	Binary      bool       `json:"binary"`        // true → Hunks is null
	TooLarge    bool       `json:"too_large"`     // true → Hunks is null (size-guard tripped)
	Hunks       []DiffHunk `json:"hunks"`         // null when binary || too_large
	TipSHA      string     `json:"tip_sha"`       // patchset tip the diff was computed against
	BaseSHA     string     `json:"base_sha"`      // patchset base
	BaseTreeSHA string     `json:"base_tree_sha"` // base tree, part of the ETag identity
	// NewBlobLines is the line count of the file's blob at TipSHA, used by the
	// diff viewer to offer context expansion below the last hunk. 0 when
	// unknown: deleted files (no new blob), blobs over the context-expansion
	// cap, or binary/too-large diffs that skip highlighting.
	NewBlobLines int `json:"new_blob_lines,omitempty"`
	// Image is true when either side of the file is an image the raw blob
	// endpoint can serve inline (png/jpg/jpeg/gif/webp/svg, per isImagePath),
	// so the viewer can show a preview via /blob/{sha}/{path}?raw=1. It does
	// not change Binary: a PNG stays binary=true with null hunks, and an SVG
	// keeps its text hunks alongside the preview. Omitted when false.
	Image bool `json:"image,omitempty"`
	// Incomplete is true when a blob read failed, so highlighting or the
	// expander's line count is missing. Such a diff is never cached.
	Incomplete bool `json:"-"`
}

// DiffHunk corresponds to one @@ … @@ block in unified diff output.
type DiffHunk struct {
	OldStart int        `json:"old_start"`
	OldLines int        `json:"old_lines"`
	NewStart int        `json:"new_start"`
	NewLines int        `json:"new_lines"`
	Lines    []DiffLine `json:"lines"`
}

// DiffLine is one rendered row inside a hunk.
//
// Kind: "context" → present both sides; "add" → new side only; "del" → old
// side only. OldNum is null on add lines, NewNum is null on del lines.
type DiffLine struct {
	Kind    string `json:"kind"`
	Content string `json:"content"`
	OldNum  *int   `json:"old_num"`
	NewNum  *int   `json:"new_num"`
	// HTML is Content rendered by the server-side tree-sitter highlighter (the
	// same engine the blob/tree view uses), one balanced fragment per line.
	// Empty when the file's language has no bundled grammar or the blob is too
	// large; the client then falls back to its lightweight tokenizer. Omitted
	// from the wire when empty.
	HTML string `json:"html,omitempty"`
}
