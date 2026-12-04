package server

import (
	"context"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The History path filter: commits that touch one repository path, and the
// reviews that landed as those commits.

// historyPathMax bounds a path's length.
const historyPathMax = 1024

// cleanHistoryPath validates a ?path= value: a clean, relative path inside
// the repository ("" for the repo root, which filters nothing). It rejects
// anything that could reach git as something other than a literal path: a
// leading "/" or "-", "." or ".." segments, backslashes, and control bytes.
func cleanHistoryPath(p string) (string, bool) {
	p = strings.Trim(p, "/")
	if p == "" || len(p) > historyPathMax || strings.HasPrefix(p, "-") || strings.Contains(p, "\\") {
		return "", false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	if path.Clean(p) != p {
		return "", false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return "", false
		}
	}
	return p, true
}

// pathCommits is the set of commits (up to max, newest first) reachable from
// branch that touch p (a literal path: no glob or other magic). An unknown
// branch yields an empty set.
func pathCommits(ctx context.Context, hist gitserver.History, repo gitserver.RepoID, branch, p string, max int) (map[string]bool, error) {
	shas, err := hist.PathCommits(ctx, repo, branch, p, max)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, sha := range shas {
		out[sha] = true
	}
	return out, nil
}

// withPath loads f's path commit set (a no-op without a path filter).
func (f historyFilter) withPath(ctx context.Context, hist gitserver.History, repo gitserver.RepoID, branch string) (historyFilter, error) {
	if f.Path == "" {
		return f, nil
	}
	shas, err := pathCommits(ctx, hist, repo, branch, f.Path, historyCommitsScanMax)
	if err != nil {
		return f, err
	}
	f.pathSHAs = shas
	return f, nil
}

// --- Path picker -------------------------------------------------------------

// historyPathSuggestMax caps how many paths the Path chip suggests.
const historyPathSuggestMax = 12

// historyPathEntry is one suggestable path: a file, or a directory derived
// from the file paths.
type historyPathEntry struct {
	path, lower string
	dir         bool
}

// historyPathEntries is the files and directories at one commit, directories
// first, cached like the navbar search's file index they come from.
var historyPathEntriesCache = newFingerprintCache[[]historyPathEntry](32)

func (s *Server) historyPathEntries(ctx context.Context, repo gitserver.RepoID, sha string) ([]historyPathEntry, error) {
	if es, ok := historyPathEntriesCache.get(repoKey(repo), sha); ok {
		return es, nil
	}
	idx, err := s.loadNavPathIndex(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	dirs := map[string]bool{}
	for _, p := range idx.paths {
		for i := strings.IndexByte(p, '/'); i >= 0; {
			dirs[p[:i]] = true
			next := strings.IndexByte(p[i+1:], '/')
			if next < 0 {
				break
			}
			i += next + 1
		}
	}
	out := make([]historyPathEntry, 0, len(dirs)+len(idx.paths))
	for d := range dirs {
		out = append(out, historyPathEntry{path: d, lower: strings.ToLower(d), dir: true})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	for _, p := range idx.paths {
		out = append(out, historyPathEntry{path: p, lower: strings.ToLower(p)})
	}
	historyPathEntriesCache.put(repoKey(repo), sha, out)
	return out, nil
}

// suggestHistoryPaths ranks entries against q: substring matches first
// (a match in the last segment ahead of one in a parent, then shorter
// paths, directories before files), then in-order fuzzy matches. An empty
// q suggests the top-level entries.
func suggestHistoryPaths(entries []historyPathEntry, q string, limit int) []historyPathEntry {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		var top []historyPathEntry
		for _, e := range entries {
			if !strings.Contains(e.path, "/") {
				top = append(top, e)
				if len(top) == limit {
					break
				}
			}
		}
		return top
	}
	type hit struct {
		e    historyPathEntry
		rank int // 0 last segment, 1 parent, 2 fuzzy
	}
	var hits []hit
	for _, e := range entries {
		switch {
		case strings.Contains(e.lower[strings.LastIndexByte(e.lower, '/')+1:], q):
			hits = append(hits, hit{e, 0})
		case strings.Contains(e.lower, q):
			hits = append(hits, hit{e, 1})
		case isSubsequence(q, e.lower):
			hits = append(hits, hit{e, 2})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if len(a.e.path) != len(b.e.path) {
			return len(a.e.path) < len(b.e.path)
		}
		if a.e.dir != b.e.dir {
			return a.e.dir
		}
		return a.e.path < b.e.path
	})
	out := make([]historyPathEntry, 0, min(limit, len(hits)))
	for _, h := range hits {
		if len(out) == limit {
			break
		}
		out = append(out, h.e)
	}
	return out
}

// isSubsequence reports whether every byte of q appears in s, in order.
func isSubsequence(q, s string) bool {
	i := 0
	for j := 0; j < len(s) && i < len(q); j++ {
		if s[j] == q[i] {
			i++
		}
	}
	return i == len(q)
}

// --- path: token -------------------------------------------------------------

// historyPathTokenRe finds `path:` tokens in the search text: path:dir or
// path:"dir with space".
var historyPathTokenRe = regexp.MustCompile(`(^|\s)path:("[^"]*"|\S*)`)

// splitPathToken takes the last `path:` token out of the search text. It
// returns the text without any path tokens, the token's path, and whether
// the token is finished (followed by more text) rather than still being
// typed at the end of the box.
func splitPathToken(q string) (rest, p string, finished bool) {
	locs := historyPathTokenRe.FindAllStringSubmatchIndex(q, -1)
	if len(locs) == 0 {
		return q, "", false
	}
	last := locs[len(locs)-1]
	p = strings.Trim(q[last[4]:last[5]], `"`)
	finished = last[1] < len(q)
	rest = strings.Join(strings.Fields(historyPathTokenRe.ReplaceAllString(q, " ")), " ")
	return rest, p, finished
}
