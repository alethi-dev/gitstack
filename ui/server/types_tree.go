package server

// TreeEntryKind discriminates entries inside a TreeResponse.
type TreeEntryKind string

const (
	TreeEntryKindTree TreeEntryKind = "tree"
	TreeEntryKindBlob TreeEntryKind = "blob"
)

// TreeEntry is one row in a single directory listing.
type TreeEntry struct {
	Name string        `json:"name"`
	Kind TreeEntryKind `json:"kind"`
	// Size is only set for blob entries. Omitted for trees.
	Size int64 `json:"size,omitempty"`
	// Mode is the git mode (e.g. "100644", "040000"), as a 6-char string.
	Mode string `json:"mode"`
	// SHA is the entry's git object id (a file's blob id), which
	// `gs repo commit` compares local files against.
	SHA string `json:"sha"`
}

// TreeResponse is the JSON body of
// GET /api/v1/repos/{ns}/{name}/tree/{rev}/{path...}. Entries are sorted
// with trees before blobs, then by name (matches `git ls-tree`).
type TreeResponse struct {
	// Path is the path requested (empty string for repo root).
	Path string `json:"path"`
	// Rev is the rev as supplied by the caller (branch name or SHA).
	Rev string `json:"rev"`
	// ResolvedSHA is the commit SHA the tree was read from.
	ResolvedSHA string      `json:"resolved_sha"`
	Entries     []TreeEntry `json:"entries"`
}
