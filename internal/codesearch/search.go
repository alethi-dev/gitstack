package codesearch

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
)

// ErrBusy is returned when the engine is already running its cap of
// concurrent searches and none finished before the query's deadline.
var ErrBusy = errors.New("codesearch: too many concurrent searches")

const (
	// DefaultMaxResults is the line cap when Query.MaxResults is zero.
	DefaultMaxResults = 500
	// MaxResultsCap is the most lines one query may ask for.
	MaxResultsCap = 2000
	// DefaultMaxPerFile is the per-file line cap when Query.MaxPerFile
	// is zero.
	DefaultMaxPerFile = 50
	// MaxPerFileCap is the most lines per file one query may ask for.
	MaxPerFileCap = 500
	// maxSearchWorkers bounds one search's matching goroutines.
	maxSearchWorkers = 4
)

// Query is one search.
type Query struct {
	// Pattern is a literal, or an RE2 regular expression when Regex is
	// set. At most MaxPatternBytes; no line breaks.
	Pattern       string
	CaseSensitive bool
	// WholeWord requires the match not to touch a letter, number or
	// underscore on either side.
	WholeWord bool
	Regex     bool
	// Paths, when set, limits the search to files matching any of these
	// globs (see glob).
	Paths []string
	// ExcludePaths leaves out files matching any of these globs, even
	// ones Paths lets in.
	ExcludePaths []string
	// MaxResults caps the lines returned (default DefaultMaxResults, at
	// most MaxResultsCap).
	MaxResults int
	// MaxPerFile caps the lines returned per file (default
	// DefaultMaxPerFile, at most MaxPerFileCap).
	MaxPerFile int
}

// Result is a search's matches, grouped by file in path order.
type Result struct {
	SHA   string        `json:"sha"`
	Files []FileMatches `json:"files"`
	// MatchCount is the number of matching lines returned.
	MatchCount int `json:"matchCount"`
	// FileCount is the number of files returned.
	FileCount int `json:"fileCount"`
	// Truncated is set when more matches may exist than were returned: a
	// result or per-file cap was hit, the listing was capped, or the
	// search ran out of time.
	Truncated bool `json:"truncated"`
	// TimedOut is set when the search deadline passed before every file
	// was searched.
	TimedOut bool `json:"timedOut"`
	// SearchedFiles counts the text files searched; SkippedFiles counts
	// those skipped as binary or too large.
	SearchedFiles int `json:"searchedFiles"`
	SkippedFiles  int `json:"skippedFiles"`
}

// FileMatches is one file's matching lines.
type FileMatches struct {
	Path  string      `json:"path"`
	Lines []LineMatch `json:"lines"`
	// Truncated is set when the file had more matching lines than the
	// per-file cap.
	Truncated bool `json:"truncated,omitempty"`
}

func clampLimit(v, def, hi int) int {
	if v <= 0 {
		return def
	}
	return min(v, hi)
}

// acquireSearch takes one of the engine's concurrent-search slots,
// waiting until ctx is done.
func (e *Engine) acquireSearch(ctx context.Context) (release func(), err error) {
	select {
	case e.searches <- struct{}{}:
		return func() { <-e.searches }, nil
	case <-ctx.Done():
		return nil, ErrBusy
	}
}

// errEnough stops a blob walk once the result cap is reached.
var errEnough = errors.New("codesearch: result cap reached")

// Search runs q over the files at commit sha (a full commit id) in the bare
// repo at gitDir. It returns ErrBadRevision, ErrBadPattern or ErrBadGlob
// for invalid input and ErrBusy when no search slot frees up in time. A
// search that runs out of time returns what it found with TimedOut set.
func (e *Engine) Search(ctx context.Context, gitDir, sha string, q Query) (*Result, error) {
	if !ValidSHA(sha) {
		return nil, ErrBadRevision
	}
	m, err := compileMatcher(q.Pattern, q.CaseSensitive, q.WholeWord, q.Regex)
	if err != nil {
		return nil, err
	}
	filter, err := compilePathFilter(q.Paths, q.ExcludePaths)
	if err != nil {
		return nil, err
	}
	return e.search(ctx, gitDir, sha, m, filter,
		clampLimit(q.MaxResults, DefaultMaxResults, MaxResultsCap),
		clampLimit(q.MaxPerFile, DefaultMaxPerFile, MaxPerFileCap))
}

type fileResult struct {
	lines     []LineMatch
	truncated bool
}

func (e *Engine) search(parent context.Context, gitDir, sha string, m *matcher, filter pathFilter, maxResults, perFile int) (*Result, error) {
	ctx, cancel := context.WithTimeout(parent, e.opts.SearchTimeout)
	defer cancel()
	release, err := e.acquireSearch(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	res := &Result{SHA: sha, Files: []FileMatches{}}
	// timedOut reports whether err is this search's own deadline (as
	// opposed to the caller going away), which yields a partial result.
	timedOut := func(err error) bool {
		return errors.Is(err, context.DeadlineExceeded) && parent.Err() == nil
	}
	l, err := e.Listing(ctx, gitDir, sha)
	if err != nil {
		if timedOut(err) {
			res.TimedOut, res.Truncated = true, true
			return res, nil
		}
		return nil, err
	}
	res.Truncated = l.Truncated

	cands := make([]Entry, 0, len(l.Entries))
	for _, ent := range l.Entries {
		if ent.IsSymlink() || !filter.allows(ent.Path) {
			continue
		}
		if ent.Size > e.opts.MaxBlobBytes {
			res.SkippedFiles++
			continue
		}
		cands = append(cands, ent)
	}

	// Blobs stream in path order into a few matching workers. Dispatch
	// stops once the lines found reach the cap, so the files searched are
	// always a prefix of cands, and the first maxResults lines in path
	// order are the same whichever worker finished first.
	results := make([]fileResult, len(cands))
	type job struct {
		i    int
		data []byte
	}
	jobs := make(chan job, maxSearchWorkers*2)
	var found atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), maxSearchWorkers) {
		wg.Go(func() {
			for j := range jobs {
				lines, trunc := m.collectLines(ctx, j.data, perFile)
				results[j.i] = fileResult{lines: lines, truncated: trunc}
				found.Add(int64(len(lines)))
			}
		})
	}
	walkErr := e.readBlobs(ctx, gitDir, cands, func(i int, b blob) error {
		if found.Load() >= int64(maxResults) {
			return errEnough
		}
		if b.binary {
			res.SkippedFiles++
			return nil
		}
		res.SearchedFiles++
		select {
		case jobs <- job{i: i, data: b.data}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	close(jobs)
	wg.Wait()
	switch {
	case walkErr == nil:
	case errors.Is(walkErr, errEnough):
		res.Truncated = true
	case timedOut(walkErr):
		res.TimedOut, res.Truncated = true, true
	default:
		return nil, walkErr
	}
	// A deadline that passed after the last dispatch may still have cut a
	// regex scan short.
	if timedOut(ctx.Err()) {
		res.TimedOut, res.Truncated = true, true
	}

	for i, r := range results {
		if len(r.lines) == 0 {
			continue
		}
		room := maxResults - res.MatchCount
		if room <= 0 {
			res.Truncated = true
			break
		}
		fm := FileMatches{Path: cands[i].Path, Lines: r.lines, Truncated: r.truncated}
		if len(fm.Lines) > room {
			fm.Lines, fm.Truncated = fm.Lines[:room], true
		}
		if fm.Truncated {
			res.Truncated = true
		}
		res.Files = append(res.Files, fm)
		res.MatchCount += len(fm.Lines)
	}
	res.FileCount = len(res.Files)
	return res, nil
}
