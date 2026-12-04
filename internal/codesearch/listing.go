package codesearch

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// Entry is one file in a commit's tree.
type Entry struct {
	Path string
	// Blob is the file's object id, hex-validated when parsed.
	Blob string
	Size int64
	// Mode is the git file mode: "100644", "100755" or "120000" (symlink).
	Mode string
}

// IsSymlink reports whether the entry is a symlink, whose blob is the link
// target rather than file content.
func (e Entry) IsSymlink() bool { return e.Mode == "120000" }

// Listing is every blob in a commit's tree, sorted by path. Submodules
// (gitlinks) are left out: they have no content in this repo.
type Listing struct {
	Entries []Entry
	// Truncated is set when the tree held more than MaxListingEntries
	// blobs; the rest are not listed.
	Truncated bool
}

type listingKey struct {
	gitDir string
	sha    string
}

// listingCache holds listings per (repo, commit). A commit's tree never
// changes, so an entry is only ever evicted, never invalidated.
type listingCache struct {
	lru    *lru[listingKey, *Listing]
	flight singleflight.Group
}

func newListingCache(limit int) *listingCache {
	return &listingCache{lru: newLRU[listingKey, *Listing](int64(limit))}
}

// Listing returns the files at commit sha in the bare repo at gitDir. sha
// must be a full commit id (ValidSHA); resolve branch names first.
func (e *Engine) Listing(ctx context.Context, gitDir, sha string) (*Listing, error) {
	if !ValidSHA(sha) {
		return nil, ErrBadRevision
	}
	key := listingKey{gitDir: gitDir, sha: sha}
	if l, ok := e.listings.lru.get(key); ok {
		return l, nil
	}
	// Concurrent misses for the same (repo, commit) share one ls-tree.
	// The shared call runs detached from any one caller's cancellation
	// so a caller that gives up does not fail the others; the timeout
	// bounds it instead.
	ch := e.listings.flight.DoChan(gitDir+"\x00"+sha, func() (any, error) {
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), listingTimeout)
		defer cancel()
		l, err := e.lsTree(lctx, gitDir, sha)
		if err != nil {
			return nil, err
		}
		e.listings.lru.put(key, l, 1)
		return l, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*Listing), nil
	}
}

// listingTimeout bounds one ls-tree.
const listingTimeout = 30 * time.Second

// maxLsTreeRecord bounds one ls-tree record (mode, type, id, size and
// path); git caps paths well below it.
const maxLsTreeRecord = 64 << 10

func (e *Engine) lsTree(ctx context.Context, gitDir, sha string) (*Listing, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// sha is validated hex, so it can never be read as an option; the
	// --end-of-options marker says so to git as well.
	cmd := e.opts.Command(ctx, gitcmd.Options{GitDir: gitDir},
		"ls-tree", "-r", "-z", "-l", "--end-of-options", sha)
	var errb bytes.Buffer
	cmd.Stderr = &limitedBuffer{buf: &errb, max: 4096}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("codesearch: ls-tree pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("codesearch: ls-tree start: %w", err)
	}
	l, perr := parseLsTree(stdout, e.opts.MaxListingEntries)
	if perr != nil || l.Truncated {
		// Stop reading a tree past the cap (or a malformed one) rather
		// than letting git stream the rest of it.
		cancel()
	}
	werr := cmd.Wait()
	if perr != nil {
		return nil, perr
	}
	if werr != nil && !l.Truncated {
		return nil, fmt.Errorf("codesearch: ls-tree %s: %w: %s", sha, werr, strings.TrimSpace(errb.String()))
	}
	return l, nil
}

// parseLsTree parses `ls-tree -r -z -l` output: NUL-terminated records of
// "<mode> SP <type> SP <oid> SP+ <size> TAB <path>". Paths may hold any
// byte but NUL, including newlines and tabs; the path is everything after
// the first tab, and the object id is taken positionally from before it,
// so no path can smuggle anything into the object-id field. Only blobs are
// kept. At most limit entries are returned; past that the listing is
// marked truncated and the rest of r is not read.
func parseLsTree(r io.Reader, limit int) (*Listing, error) {
	l := &Listing{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), maxLsTreeRecord)
	sc.Split(splitNUL)
	for sc.Scan() {
		rec := sc.Bytes()
		if len(rec) == 0 {
			continue
		}
		tab := bytes.IndexByte(rec, '\t')
		if tab < 0 {
			return nil, fmt.Errorf("codesearch: malformed ls-tree record %q", truncateForError(rec))
		}
		meta, path := strings.Fields(string(rec[:tab])), string(rec[tab+1:])
		if len(meta) != 4 {
			return nil, fmt.Errorf("codesearch: malformed ls-tree record %q", truncateForError(rec))
		}
		mode, typ, oid, sizeField := meta[0], meta[1], meta[2], meta[3]
		if typ != "blob" {
			continue
		}
		if !ValidSHA(oid) {
			return nil, fmt.Errorf("codesearch: ls-tree object id %q is not hex", truncateForError([]byte(oid)))
		}
		size, err := strconv.ParseInt(sizeField, 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("codesearch: ls-tree size %q: %w", sizeField, err)
		}
		if len(l.Entries) == limit {
			l.Truncated = true
			break
		}
		l.Entries = append(l.Entries, Entry{Path: path, Blob: oid, Size: size, Mode: mode})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("codesearch: read ls-tree: %w", err)
	}
	sort.Slice(l.Entries, func(i, j int) bool { return l.Entries[i].Path < l.Entries[j].Path })
	return l, nil
}

// splitNUL is a bufio.SplitFunc for NUL-terminated records.
func splitNUL(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func truncateForError(b []byte) string {
	if len(b) > 80 {
		b = b[:80]
	}
	return string(b)
}

// limitedBuffer keeps the first max bytes written and drops the rest, so a
// chatty stderr cannot grow without bound.
type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
