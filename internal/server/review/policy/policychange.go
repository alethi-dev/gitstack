package policy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	// Full, when set, reads the whole change: Change was handed over
	// without its Diffs (gitserver.PolicyChange.WithoutDiffs), and a
	// script run whose result is not memoized by Change.Key needs them.
	Full func() (policyscript.Change, error)
}

// ReviewPolicyChange is ReviewPolicyChangeAt with the base branch's tip
// left to git.
func ReviewPolicyChange(ctx context.Context, bare string, rev *store.Review) (ReviewChange, error) {
	return ReviewPolicyChangeAt(ctx, bare, rev, "")
}

// ReviewPolicyChangeAt reads what the review's latest patchset changes
// for its policy.star: the slice from its recorded base (else from its
// stack base) to its tip, and the stack from the stack base, the merge
// base of its tip with its base branch. baseTip is the base branch's tip
// as the caller read it (in process, say), "" to have git resolve the
// ref; with it the stack base is memoized by the tip and baseTip, so a
// review whose patchset and base branch have not moved runs no git. A
// review with nothing to diff has an empty change. The change is
// memoized by its range and stack base, which its Key names. The result
// is the caller's own.
func ReviewPolicyChangeAt(ctx context.Context, bare string, rev *store.Review, baseTip string) (ReviewChange, error) {
	if bare == "" || rev == nil || len(rev.Patchsets) == 0 {
		return ReviewChange{}, nil
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]
	tip, base := ps.TipSHA, ps.BaseSHA
	if tip == "" || (base == "" && rev.BaseBranch == "") {
		return ReviewChange{}, nil
	}
	stackBase := ""
	if rev.BaseBranch != "" {
		var err error
		if stackBase, err = stackBaseOf(ctx, bare, rev, baseTip); err != nil {
			return ReviewChange{}, err
		}
	}
	if base == "" {
		// latestSlice's base: the merge base with the base branch.
		base = stackBase
	}
	memoKey := bare + "\x00" + base + "\x00" + tip + "\x00" + stackBase
	if rc, ok := changeMemo.get(memoKey); ok {
		return rc.clone(), nil
	}
	c, err := policygit.Build(ctx, bare, base, tip, stackBase)
	if err != nil {
		return ReviewChange{}, fmt.Errorf("policy facts for %s: %w", rev.ReviewID, err)
	}
	// Commit ids fix everything Build reads, so they name the change.
	key := sha256.Sum256([]byte("policychange/1\x00" + memoKey))
	c.Key = hex.EncodeToString(key[:])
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
		// Over the cap it only has to read as over it (the self-check's
		// error), so the memo keeps no more than that.
		if len(rc.NewScript) > policyscript.MaxScriptBytes {
			rc.NewScript = rc.NewScript[: policyscript.MaxScriptBytes+1 : policyscript.MaxScriptBytes+1]
		}
	}
	changeMemo.put(memoKey, rc)
	return rc.clone(), nil
}

// stackBaseOf is the merge base of rev's latest tip with its base branch:
// with baseTip ("" to have git resolve the branch), memoized by both.
func stackBaseOf(ctx context.Context, bare string, rev *store.Review, baseTip string) (string, error) {
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	// As in latestSlice: the base branch is a bare name from the review
	// record, read only as a ref.
	against := "refs/heads/" + rev.BaseBranch
	memoKey := ""
	if baseTip != "" {
		against = baseTip
		memoKey = bare + "\x00" + tip + "\x00" + baseTip
		if mb, ok := stackBaseMemo.get(memoKey); ok {
			return mb, nil
		}
	}
	mb, err := gitOut(ctx, bare, "merge-base", "--end-of-options", tip, against)
	if err != nil {
		return "", fmt.Errorf("resolve stack base for %s: %w", rev.ReviewID, err)
	}
	if memoKey != "" {
		stackBaseMemo.put(memoKey, mb)
	}
	return mb, nil
}

// stackBaseMemoMax bounds the stack base memo; it is cleared wholesale
// when full, which only costs a merge-base per review on the next read.
const stackBaseMemoMax = 8192

var stackBaseMemo = &stringMemo{m: map[string]string{}}

type stringMemo struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *stringMemo) get(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok
}

func (s *stringMemo) put(key, v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.m) >= stackBaseMemoMax {
		s.m = map[string]string{}
	}
	s.m[key] = v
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
func (rc ReviewChange) size() int { return len(rc.NewScript) + rc.Size() }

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
