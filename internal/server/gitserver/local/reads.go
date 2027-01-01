package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	lru "github.com/hashicorp/golang-lru/v2"
	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// Refs implements gitserver.Reads.
func (s *Server) Refs(ctx context.Context, repo gitserver.RepoID) (gitserver.Refs, error) {
	_, endSpan := tracing.Start(ctx, "gitserver.Refs", attribute.String("repo", repo.String()))
	defer endSpan()
	return readGit(ctx, s, repo, func(r *gogit.Repository, _ string) (gitserver.Refs, error) {
		var out gitserver.Refs
		if head, err := r.Head(); err == nil && head.Name().IsBranch() {
			out.DefaultBranch = head.Name().Short()
		}
		iter, err := r.Branches()
		if err != nil {
			return gitserver.Refs{}, err
		}
		defer iter.Close()
		if err := iter.ForEach(func(ref *plumbing.Reference) error {
			out.Branches = append(out.Branches, gitserver.Branch{Name: ref.Name().Short(), SHA: ref.Hash().String()})
			return nil
		}); err != nil {
			return gitserver.Refs{}, err
		}
		sort.Slice(out.Branches, func(i, j int) bool { return out.Branches[i].Name < out.Branches[j].Name })
		return out, nil
	})
}

// Tags implements gitserver.Reads.
func (s *Server) Tags(ctx context.Context, repo gitserver.RepoID) (map[string]string, error) {
	_, endSpan := tracing.Start(ctx, "gitserver.Tags", attribute.String("repo", repo.String()))
	defer endSpan()
	return readGit(ctx, s, repo, func(r *gogit.Repository, _ string) (map[string]string, error) {
		iter, err := r.Tags()
		if err != nil {
			return nil, err
		}
		defer iter.Close()
		out := map[string]string{}
		err = iter.ForEach(func(ref *plumbing.Reference) error {
			out[ref.Name().Short()] = ref.Hash().String()
			return nil
		})
		return out, err
	})
}

// ResolveRev implements gitserver.Reads.
func (s *Server) ResolveRev(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.ResolvedRev, error) {
	_, endSpan := tracing.Start(ctx, "gitserver.ResolveRev", attribute.String("repo", repo.String()))
	defer endSpan()
	return readGit(ctx, s, repo, func(r *gogit.Repository, bare string) (gitserver.ResolvedRev, error) {
		sha, branch, err := resolve(ctx, r, bare, rev)
		if err != nil {
			return gitserver.ResolvedRev{}, err
		}
		return gitserver.ResolvedRev{SHA: sha, Branch: branch}, nil
	})
}

// treeListingKey names one directory listing: a commit's tree never
// changes, so a listing cached under its commit never goes stale.
type treeListingKey struct {
	sha, path string
	sizes     bool
}

const (
	// treeListingCacheSize bounds how many listings the cache holds.
	treeListingCacheSize = 2048
	// treeListingCacheMaxEntries keeps huge directories out of the cache,
	// so its memory stays bounded by the count above.
	treeListingCacheMaxEntries = 2000
)

// treeListings caches directory listings across requests. Code browsing
// re-reads the same commit's root and open folders on every click (the
// sidebar lists each of them again), so after the first visit a click
// lists them from here instead of decoding tree objects.
var treeListings *lru.Cache[treeListingKey, []gitserver.TreeEntry]

func init() {
	c, err := lru.New[treeListingKey, []gitserver.TreeEntry](treeListingCacheSize)
	if err != nil {
		panic("gitserver/local: tree listing cache: " + err.Error())
	}
	treeListings = c
	gitcaches.Register(c.Purge)
}

// ListTrees implements gitserver.Reads. The commit and its root tree are
// read only when a listing is not already cached, so a request whose
// listings are all cached reads no objects at all.
func (s *Server) ListTrees(ctx context.Context, req gitserver.ListTreesRequest) ([]gitserver.TreeListing, error) {
	_, endSpan := tracing.Start(ctx, "gitserver.ListTrees")
	defer endSpan()
	return readGit(ctx, s, req.Repo, func(r *gogit.Repository, _ string) ([]gitserver.TreeListing, error) {
		var err error
		if !plumbing.IsHash(req.Commit) {
			return nil, gitserver.ErrUnknownRev
		}
		var root *object.Tree
		out := make([]gitserver.TreeListing, 0, len(req.Paths))
		for _, path := range req.Paths {
			path = strings.Trim(path, "/")
			listing := gitserver.TreeListing{Path: path, State: gitserver.TreeListed}
			key := treeListingKey{sha: req.Commit, path: path, sizes: req.WithSizes}
			entries, ok := treeListings.Get(key)
			if !ok {
				if root == nil {
					if root, err = rootTree(r, req.Commit); err != nil {
						return nil, err
					}
				}
				entries, err = readListing(r, root, path, req.WithSizes)
				switch {
				case errors.Is(err, gitserver.ErrPathNotFound):
					listing.State = gitserver.TreeMissing
				case errors.Is(err, gitserver.ErrNotATree):
					listing.State = gitserver.TreeNotADir
				case err != nil:
					return nil, err
				case len(entries) <= treeListingCacheMaxEntries:
					treeListings.Add(key, entries)
				}
			}
			// A copy: the cached slice is shared across requests.
			listing.Entries = slices.Clone(entries)
			out = append(out, listing)
		}
		return out, nil
	})
}

// rootTree reads the root tree of the commit sha.
func rootTree(r *gogit.Repository, sha string) (*object.Tree, error) {
	commit, err := commitObject(r, sha)
	if err != nil {
		return nil, err
	}
	root, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("load root tree: %w", err)
	}
	return root, nil
}

// readListing decodes path's tree object into sorted entries.
func readListing(r *gogit.Repository, tree *object.Tree, path string, withSizes bool) ([]gitserver.TreeEntry, error) {
	if path != "" {
		sub, err := tree.Tree(path)
		if err != nil {
			// tree.Tree answers ErrDirectoryNotFound both for a missing
			// path and for one that names a file, so a file is told apart
			// by finding its entry.
			if !errors.Is(err, object.ErrDirectoryNotFound) {
				return nil, err
			}
			if e, ferr := tree.FindEntry(path); ferr == nil && e.Mode != filemode.Dir {
				return nil, gitserver.ErrNotATree
			}
			return nil, gitserver.ErrPathNotFound
		}
		tree = sub
	}
	entries := make([]gitserver.TreeEntry, 0, len(tree.Entries))
	for _, e := range tree.Entries {
		kind := gitserver.EntryBlob
		if e.Mode == filemode.Dir {
			kind = gitserver.EntryTree
		}
		te := gitserver.TreeEntry{Name: e.Name, Kind: kind, Mode: modeString(e.Mode), SHA: e.Hash.String()}
		if withSizes && kind == gitserver.EntryBlob {
			if size, err := r.Storer.EncodedObjectSize(e.Hash); err == nil {
				te.Size = size
			}
		}
		entries = append(entries, te)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind == gitserver.EntryTree
		}
		return entries[i].Name < entries[j].Name
	})
	return entries, nil
}

func modeString(m filemode.FileMode) string {
	return fmt.Sprintf("%06o", uint32(m))
}

// StatBlob implements gitserver.Reads: the size comes from the object
// header, so the body is never read.
func (s *Server) StatBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, error) {
	_, endSpan := tracing.Start(ctx, "gitserver.StatBlob")
	defer endSpan()
	return readGit(ctx, s, req.Repo, func(r *gogit.Repository, _ string) (gitserver.BlobInfo, error) {
		entry, err := blobEntry(r, req)
		if err != nil {
			return gitserver.BlobInfo{}, err
		}
		return blobInfo(r, entry)
	})
}

// OpenBlob implements gitserver.Reads. The blob streams from the repo's
// read view, which the reader closes.
func (s *Server) OpenBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	_, endSpan := tracing.Start(ctx, "gitserver.OpenBlob")
	defer endSpan()
	v, err := s.viewRepo(ctx, req.Repo)
	if err != nil {
		return gitserver.BlobInfo{}, nil, err
	}
	info, rd, err := openBlob(v.Dir(), req)
	if err != nil && v.Recover(ctx, err) {
		info, rd, err = openBlob(v.Dir(), req)
	}
	if err != nil {
		v.Close()
		return gitserver.BlobInfo{}, nil, err
	}
	return info, viewReader{ReadCloser: rd, v: v}, nil
}

// openBlob opens req's blob in the bare repo at bare. The reader gives the
// open repo back when it is closed.
func openBlob(bare string, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	r, err := borrowRepo(bare)
	if err != nil {
		return gitserver.BlobInfo{}, nil, err
	}
	info, rd, err := openBlobIn(r.Repository, req)
	if err != nil {
		return gitserver.BlobInfo{}, nil, err
	}
	return info, &repoReader{ReadCloser: rd, r: r}, nil
}

// repoReader is a blob read through a borrowed repo.
type repoReader struct {
	io.ReadCloser
	r *openRepo
}

func (rd *repoReader) Close() error {
	err := rd.ReadCloser.Close()
	if rd.r != nil && err == nil {
		rd.r.giveBack()
	}
	rd.r = nil // a second Close must not give it to two readers
	return err
}

func openBlobIn(r *gogit.Repository, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	entry, err := blobEntry(r, req)
	if err != nil {
		return gitserver.BlobInfo{}, nil, err
	}
	info, err := blobInfo(r, entry)
	if err != nil {
		return gitserver.BlobInfo{}, nil, err
	}
	if req.MaxBytes > 0 && info.Size > req.MaxBytes {
		return gitserver.BlobInfo{}, nil, gitserver.ErrBlobTooLarge
	}
	blob, err := r.BlobObject(entry.Hash)
	if err != nil {
		return gitserver.BlobInfo{}, nil, fmt.Errorf("load blob: %w", err)
	}
	rd, err := blob.Reader()
	if err != nil {
		return gitserver.BlobInfo{}, nil, fmt.Errorf("blob reader: %w", err)
	}
	return info, rd, nil
}

// blobEntry returns req.Path's tree entry: ErrPathNotFound when there is
// none, ErrNotABlob when it is a directory.
func blobEntry(r *gogit.Repository, req gitserver.BlobRequest) (*object.TreeEntry, error) {
	path := strings.Trim(req.Path, "/")
	if path == "" {
		return nil, gitserver.ErrNotABlob
	}
	root, err := rootTree(r, req.Commit)
	if err != nil {
		return nil, err
	}
	entry, err := root.FindEntry(path)
	if err != nil {
		if errors.Is(err, object.ErrEntryNotFound) || errors.Is(err, object.ErrDirectoryNotFound) {
			return nil, gitserver.ErrPathNotFound
		}
		return nil, err
	}
	if entry.Mode == filemode.Dir {
		return nil, gitserver.ErrNotABlob
	}
	return entry, nil
}

func blobInfo(r *gogit.Repository, entry *object.TreeEntry) (gitserver.BlobInfo, error) {
	size, err := r.Storer.EncodedObjectSize(entry.Hash)
	if err != nil {
		return gitserver.BlobInfo{}, fmt.Errorf("blob size: %w", err)
	}
	return gitserver.BlobInfo{BlobSHA: entry.Hash.String(), Mode: modeString(entry.Mode), Size: size}, nil
}

// Commits implements gitserver.Reads.
func (s *Server) Commits(ctx context.Context, repo gitserver.RepoID, revs []string) ([]gitserver.Commit, error) {
	_, endSpan := tracing.Start(ctx, "gitserver.Commits", attribute.String("repo", repo.String()))
	defer endSpan()
	return readGit(ctx, s, repo, func(r *gogit.Repository, bare string) ([]gitserver.Commit, error) {
		out := make([]gitserver.Commit, len(revs))
		tips := branchTips(r, revs)
		for i, rev := range revs {
			sha, ok := tips[rev]
			if !ok {
				var err error
				if sha, _, err = resolve(ctx, r, bare, rev); err != nil {
					if errors.Is(err, gitserver.ErrUnknownRev) {
						continue
					}
					return nil, err
				}
			}
			c, err := commitObject(r, sha)
			if err != nil {
				continue
			}
			out[i] = commitFrom(c)
		}
		return out, nil
	})
}

// branchTips is the tip of each of revs that names a branch, as resolve
// would find it, read in one walk of the refs. go-git looks a ref up in
// its loose file and then by scanning packed-refs, where a cache keeps
// every ref it was filled with (the patchset pins included), so for a
// read of many revs one walk costs less than a scan each. A symbolic
// branch is left to resolve, and so is any rev when there are too few to
// pay for the walk.
func branchTips(r *gogit.Repository, revs []string) map[string]string {
	if len(revs) < 3 {
		return nil
	}
	want := make(map[plumbing.ReferenceName]string, len(revs))
	for _, rev := range revs {
		want[plumbing.NewBranchReferenceName(rev)] = rev
	}
	iter, err := r.References()
	if err != nil {
		return nil
	}
	defer iter.Close()
	out := make(map[string]string, len(revs))
	_ = iter.ForEach(func(ref *plumbing.Reference) error {
		if rev, ok := want[ref.Name()]; ok && ref.Type() == plumbing.HashReference {
			out[rev] = ref.Hash().String()
		}
		return nil
	})
	return out
}

func commitFrom(c *object.Commit) gitserver.Commit {
	parents := make([]string, 0, len(c.ParentHashes))
	for _, p := range c.ParentHashes {
		parents = append(parents, p.String())
	}
	return gitserver.Commit{
		SHA:           c.Hash.String(),
		Parents:       parents,
		Subject:       strings.TrimSpace(strings.Split(c.Message, "\n")[0]),
		Message:       c.Message,
		AuthorName:    c.Author.Name,
		AuthorEmail:   c.Author.Email,
		AuthorTime:    c.Author.When,
		CommitterTime: c.Committer.When,
	}
}

// logFields is the number of NUL-separated fields logFormat writes per
// commit; the message is last, so it may hold anything but NUL.
const (
	logFormat = "--format=%H%x00%P%x00%an%x00%ae%x00%aI%x00%cI%x00%B"
	logFields = 7
)

// Log implements gitserver.Reads with git log, which simplifies history
// for a path the way the rest of git does.
func (s *Server) Log(ctx context.Context, req gitserver.LogRequest) ([]gitserver.Commit, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Log")
	defer endSpan()
	return readBare(ctx, s, req.Repo, func(bare string) ([]gitserver.Commit, error) {
		args := []string{"log", "-z", logFormat}
		if req.Limit > 0 {
			args = append(args, "--max-count="+strconv.Itoa(req.Limit))
		}
		// --end-of-options guards the revision so an option-shaped value
		// cannot be read as a git flag; the pathspec is isolated after "--".
		args = append(args, "--end-of-options", req.From, "--")
		if path := strings.Trim(req.Path, "/"); path != "" {
			args = append(args, ":(literal)"+path)
		}
		out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).Output()
		if err != nil {
			return nil, fmt.Errorf("git log: %w", err)
		}
		return parseLog(out)
	})
}

func parseLog(out []byte) ([]gitserver.Commit, error) {
	out = bytes.TrimSuffix(out, []byte{0})
	if len(out) == 0 {
		return nil, nil
	}
	fields := strings.Split(string(out), "\x00")
	if len(fields)%logFields != 0 {
		return nil, fmt.Errorf("git log: %d fields, want a multiple of %d", len(fields), logFields)
	}
	commits := make([]gitserver.Commit, 0, len(fields)/logFields)
	for f := fields; len(f) > 0; f = f[logFields:] {
		authored, err := time.Parse(time.RFC3339, f[4])
		if err != nil {
			return nil, fmt.Errorf("git log author date: %w", err)
		}
		committed, err := time.Parse(time.RFC3339, f[5])
		if err != nil {
			return nil, fmt.Errorf("git log committer date: %w", err)
		}
		commits = append(commits, gitserver.Commit{
			SHA:           f[0],
			Parents:       strings.Fields(f[1]),
			AuthorName:    f[2],
			AuthorEmail:   f[3],
			AuthorTime:    authored,
			CommitterTime: committed,
			Subject:       strings.TrimSpace(strings.Split(f[6], "\n")[0]),
			Message:       f[6],
		})
	}
	return commits, nil
}

// CountCommits implements gitserver.Reads with one rev-list per range.
func (s *Server) CountCommits(ctx context.Context, repo gitserver.RepoID, ranges []gitserver.CommitRange) ([]int, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CountCommits", attribute.String("repo", repo.String()))
	defer endSpan()
	return readGit(ctx, s, repo, func(r *gogit.Repository, bare string) ([]int, error) {
		out := make([]int, len(ranges))
		for i, rg := range ranges {
			out[i] = countRange(ctx, r, bare, rg)
		}
		return out, nil
	})
}

// countRange counts one range, or -1 when it cannot be counted.
func countRange(ctx context.Context, r *gogit.Repository, bare string, rg gitserver.CommitRange) int {
	include, _, err := resolve(ctx, r, bare, rg.Include)
	if err != nil {
		return -1
	}
	args := []string{"rev-list", "--count", "--end-of-options", include}
	if rg.Exclude != "" {
		exclude, _, err := resolve(ctx, r, bare, rg.Exclude)
		if err != nil {
			return -1
		}
		args = append(args, "^"+exclude)
	}
	body, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).Output()
	if err != nil {
		return -1
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil {
		return -1
	}
	return n
}
