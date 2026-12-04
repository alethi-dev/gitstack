package policy

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/policyscript/policygit"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ReviewChange is what a review changes, as its policy.star sees it.
type ReviewChange struct {
	// Change is the latest patchset's files, diffs and commits against its
	// base, and the files from the base branch to its tip.
	policyscript.Change
	// TouchesScript: the slice adds, changes, deletes or renames
	// policyscript.Path (either side of a rename).
	TouchesScript bool
	// NewScript is the review's own policy.star, its body at the tip,
	// when TouchesScript and the file is there; nil otherwise.
	NewScript []byte
}

// ReviewPolicyChange reads what the review's latest patchset changes for
// its policy.star: the slice of latestSlice, and the stack from the merge
// base of its tip with its base branch. A review with nothing to diff has
// an empty change. A patchset that records its base is memoized by its
// range and stack base. The result is the caller's own.
func ReviewPolicyChange(ctx context.Context, bare string, rev *store.Review) (ReviewChange, error) {
	base, tip, memoable, err := latestSlice(ctx, bare, rev)
	if err != nil || tip == "" {
		return ReviewChange{}, err
	}
	stackBase := ""
	if rev.BaseBranch != "" {
		// As in latestSlice: the base branch is a bare name from the
		// review record, read only as a ref.
		stackBase, err = gitOut(ctx, bare, "merge-base", "--end-of-options", tip, "refs/heads/"+rev.BaseBranch)
		if err != nil {
			return ReviewChange{}, fmt.Errorf("resolve stack base for %s: %w", rev.ReviewID, err)
		}
	}
	memoKey := ""
	if memoable {
		memoKey = bare + "\x00" + base + "\x00" + tip + "\x00" + stackBase
		if rc, ok := changeMemo.get(memoKey); ok {
			return rc.clone(), nil
		}
	}
	c, err := policygit.Build(ctx, bare, base, tip, stackBase)
	if err != nil {
		return ReviewChange{}, fmt.Errorf("policy facts for %s: %w", rev.ReviewID, err)
	}
	rc := ReviewChange{Change: c}
	for _, f := range c.Files {
		if f.Path == policyscript.Path || f.OldPath == policyscript.Path {
			rc.TouchesScript = true
			break
		}
	}
	if rc.TouchesScript {
		bodies, err := readFilesAt(ctx, bare, tip, policyscript.Path)
		if err != nil {
			return ReviewChange{}, fmt.Errorf("read %s for %s: %w", policyscript.Path, rev.ReviewID, err)
		}
		rc.NewScript = bodies[0]
	}
	if memoKey != "" {
		changeMemo.put(memoKey, rc)
	}
	return rc.clone(), nil
}

// Paths lists the paths rc's slice changes, each once, both sides of a
// rename.
func (rc ReviewChange) Paths() []string {
	var out []string
	for _, f := range rc.Files {
		out = append(out, f.Path)
		if f.OldPath != "" && f.OldPath != f.Path {
			out = append(out, f.OldPath)
		}
	}
	return out
}

// clone copies rc deeply, so a memoized change can't be changed through a
// copy handed out.
func (rc ReviewChange) clone() ReviewChange {
	out := rc
	out.Files = slices.Clone(rc.Files)
	out.StackFiles = slices.Clone(rc.StackFiles)
	out.NewScript = bytes.Clone(rc.NewScript)
	if rc.Commits != nil {
		out.Commits = make([]policyscript.Commit, len(rc.Commits))
		for i, c := range rc.Commits {
			out.Commits[i] = c
			if c.Trailers != nil {
				out.Commits[i].Trailers = make(map[string][]string, len(c.Trailers))
				for k, v := range c.Trailers {
					out.Commits[i].Trailers[k] = slices.Clone(v)
				}
			}
		}
	}
	if rc.Diffs != nil {
		out.Diffs = make(map[string]policyscript.Diff, len(rc.Diffs))
		for k, d := range rc.Diffs {
			out.Diffs[k] = policyscript.Diff{Added: slices.Clone(d.Added), Removed: slices.Clone(d.Removed)}
		}
	}
	return out
}

// size estimates the bytes rc holds, for the memo's bound.
func (rc ReviewChange) size() int {
	n := len(rc.NewScript)
	for _, fs := range [][]policyscript.File{rc.Files, rc.StackFiles} {
		for _, f := range fs {
			n += 64 + len(f.Path) + len(f.OldPath)
		}
	}
	for _, c := range rc.Commits {
		n += 64 + len(c.SHA) + len(c.Subject) + len(c.Message) + len(c.AuthorEmail)
		for k, vs := range c.Trailers {
			n += len(k)
			for _, v := range vs {
				n += 16 + len(v)
			}
		}
	}
	for k, d := range rc.Diffs {
		n += len(k)
		for _, l := range d.Added {
			n += 16 + len(l)
		}
		for _, l := range d.Removed {
			n += 16 + len(l)
		}
	}
	return n
}

// changeMemoMaxBytes bounds the policy change memo by the bytes it holds
// (ReviewChange.size). One review's diffs alone can be a MiB, so a count
// of entries or paths would not bound it. It is cleared wholesale when
// full, which only costs a rebuild per review on the next read.
const changeMemoMaxBytes = 64 << 20

type changeMemoT struct {
	mu    sync.Mutex
	m     map[string]ReviewChange
	bytes int
}

var changeMemo = &changeMemoT{m: map[string]ReviewChange{}}

func (c *changeMemoT) get(key string) (ReviewChange, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	return v, ok
}

func (c *changeMemoT) put(key string, rc ReviewChange) {
	n := rc.size()
	if n > changeMemoMaxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.m[key]; ok {
		c.bytes -= old.size()
	}
	if c.bytes+n > changeMemoMaxBytes {
		c.m, c.bytes = map[string]ReviewChange{}, 0
	}
	c.m[key] = rc
	c.bytes += n
}
