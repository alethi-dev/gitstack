package reporead

// The API's answers, as the server sends them (internal/server/httpapi
// repo_*.go and ui/server types_tree.go). gs --json prints them as is.

// Tree is a folder listing.
type Tree struct {
	Path        string      `json:"path"`
	Rev         string      `json:"rev"`
	ResolvedSHA string      `json:"resolved_sha"`
	Entries     []TreeEntry `json:"entries"`
}

// TreeEntry is one name in a folder.
type TreeEntry struct {
	Name string `json:"name"`
	// Kind is "tree" for a folder, "blob" for anything else.
	Kind string `json:"kind"`
	Size int64  `json:"size,omitempty"`
	Mode string `json:"mode"`
	// SHA is the entry's object id (a file's blob id).
	SHA string `json:"sha,omitempty"`
}

// SearchResult is a code search's matches, grouped by file.
type SearchResult struct {
	Rev           string       `json:"rev"`
	ResolvedSHA   string       `json:"resolved_sha"`
	Query         string       `json:"query"`
	Files         []SearchFile `json:"files"`
	MatchCount    int          `json:"match_count"`
	FileCount     int          `json:"file_count"`
	Truncated     bool         `json:"truncated"`
	TimedOut      bool         `json:"timed_out"`
	SearchedFiles int          `json:"searched_files"`
	SkippedFiles  int          `json:"skipped_files"`
}

// SearchFile is one file's matching lines.
type SearchFile struct {
	Path      string `json:"path"`
	Lines     []Line `json:"lines"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Line is one line of a file.
type Line struct {
	Line   int      `json:"line"`
	Text   string   `json:"text"`
	Ranges [][2]int `json:"ranges"`
}

// Symbols is a symbol lookup's answer.
type Symbols struct {
	Rev         string   `json:"rev"`
	ResolvedSHA string   `json:"resolved_sha"`
	Query       string   `json:"query"`
	Symbols     []Symbol `json:"symbols"`
	Total       int      `json:"total"`
	Truncated   bool     `json:"truncated"`
}

// Symbol is one declaration.
type Symbol struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Path string `json:"path"`
	Line int    `json:"line"`
}

// References is where a name is defined and used.
type References struct {
	Rev              string       `json:"rev"`
	ResolvedSHA      string       `json:"resolved_sha"`
	Name             string       `json:"name"`
	Definitions      []Definition `json:"definitions"`
	OtherDefinitions []Definition `json:"other_definitions,omitempty"`
	External         string       `json:"external,omitempty"`
	ExternalLikely   bool         `json:"external_likely,omitempty"`
	Files            []RefFile    `json:"files"`
	DefinitionCount  int          `json:"definition_count"`
	UseCount         int          `json:"use_count"`
	FileCount        int          `json:"file_count"`
	Truncated        bool         `json:"truncated"`
	TimedOut         bool         `json:"timed_out"`
}

// Definition is one definition line.
type Definition struct {
	Path string `json:"path"`
	Kind string `json:"kind,omitempty"`
	Line
}

// RefFile is one file's uses of a name.
type RefFile struct {
	Path string `json:"path"`
	Uses []Line `json:"uses"`
}

// Log is a page of history.
type Log struct {
	Rev         string      `json:"rev"`
	ResolvedSHA string      `json:"resolved_sha"`
	Path        string      `json:"path,omitempty"`
	Commits     []LogCommit `json:"commits"`
	More        bool        `json:"more"`
}

// LogCommit is one commit.
type LogCommit struct {
	SHA         string `json:"sha"`
	AuthorName  string `json:"author_name"`
	CommittedAt string `json:"committed_at"`
	Subject     string `json:"subject"`
}

// Compare is a compare's changed files and their diffs.
type Compare struct {
	Base      string        `json:"base"`
	Head      string        `json:"head"`
	BaseSHA   string        `json:"base_sha"`
	HeadSHA   string        `json:"head_sha"`
	ThreeDot  bool          `json:"three_dot"`
	DiffBase  string        `json:"diff_base"`
	Files     []CompareFile `json:"files"`
	Truncated bool          `json:"truncated"`
}

// CompareFile is one changed file.
type CompareFile struct {
	Path           string `json:"path"`
	OldPath        string `json:"old_path,omitempty"`
	Status         string `json:"status"`
	Added          int    `json:"added"`
	Removed        int    `json:"removed"`
	Binary         bool   `json:"binary"`
	Patch          string `json:"patch,omitempty"`
	PatchTruncated bool   `json:"patch_truncated,omitempty"`
	PatchOmitted   bool   `json:"patch_omitted,omitempty"`
}
