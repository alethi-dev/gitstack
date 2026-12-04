package local

import (
	"context"
	"fmt"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The in-process reads resolve a rev here, in gitserver.ParseRev's
// grammar, instead of with go-git's ResolveRevision: that one takes git's
// whole revision syntax (rev^{/text} walks every commit) and, for an id
// prefix, lists every object in the repo's pack indexes. Here a name is a
// ref lookup, a full id one object read, an abbreviated id git's own
// lookup (a search of the pack indexes, not a scan), and each ancestry
// step one commit read, at most gitserver.MaxRevDepth of them, with ctx
// checked before each.

// resolve resolves rev to a commit id: a branch name first, then the rest
// of the grammar (resolveCommit). branch reports that rev was a branch
// name, which resolves from its ref alone. ErrInvalidRev for a rev outside
// the grammar, ErrUnknownRev for one that names no commit.
func resolve(ctx context.Context, r *gogit.Repository, bare, rev string) (sha string, branch bool, err error) {
	p, ok := gitserver.ParseRev(rev)
	if !ok {
		return "", false, gitserver.ErrInvalidRev
	}
	if len(p.Steps) == 0 {
		if ref, err := r.Reference(plumbing.NewBranchReferenceName(rev), true); err == nil {
			return ref.Hash().String(), true, nil
		}
	}
	c, err := resolveParsed(ctx, r, bare, p)
	if err != nil {
		return "", false, err
	}
	return c.Hash.String(), false, nil
}

// resolveCommit resolves rev, which must be in the grammar, to its commit.
func resolveCommit(ctx context.Context, r *gogit.Repository, bare, rev string) (*object.Commit, error) {
	p, ok := gitserver.ParseRev(rev)
	if !ok {
		return nil, gitserver.ErrInvalidRev
	}
	return resolveParsed(ctx, r, bare, p)
}

// resolveParsed finds p's base commit, then walks its steps.
func resolveParsed(ctx context.Context, r *gogit.Repository, bare string, p gitserver.Rev) (*object.Commit, error) {
	c, err := baseCommit(ctx, r, bare, p.Base)
	if err != nil {
		return nil, err
	}
	for _, step := range p.Steps {
		if step.Op == '^' {
			if step.N == 0 {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if step.N > len(c.ParentHashes) {
				return nil, gitserver.ErrUnknownRev
			}
			if c, err = r.CommitObject(c.ParentHashes[step.N-1]); err != nil {
				return nil, gitserver.ErrUnknownRev
			}
			continue
		}
		for range step.N {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if len(c.ParentHashes) == 0 {
				return nil, gitserver.ErrUnknownRev
			}
			if c, err = r.CommitObject(c.ParentHashes[0]); err != nil {
				return nil, gitserver.ErrUnknownRev
			}
		}
	}
	return c, nil
}

// baseCommit is the commit base names, looked up in the order git's
// revision parser takes for a name that could be either: a branch, a full
// id, any other ref (a tag, HEAD, a full ref name), then an abbreviated
// id.
func baseCommit(ctx context.Context, r *gogit.Repository, bare, base string) (*object.Commit, error) {
	if ref, err := r.Reference(plumbing.NewBranchReferenceName(base), true); err == nil {
		return peelCommit(r, ref.Hash())
	}
	if len(base) == 2*len(plumbing.ZeroHash) && gitserver.IsHexID(base) {
		return peelCommit(r, plumbing.NewHash(strings.ToLower(base)))
	}
	if h, ok := lookupRef(r, base); ok {
		return peelCommit(r, h)
	}
	if !gitserver.IsHexID(base) {
		return nil, gitserver.ErrUnknownRev
	}
	sha, err := resolveCommitRev(ctx, bare, strings.ToLower(base))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, gitserver.ErrUnknownRev
	}
	return peelCommit(r, plumbing.NewHash(sha))
}

// lookupRef looks name up as git's rev-parse rules expand a name
// (refs/<name>, refs/tags/<name>, refs/heads/<name>, refs/remotes/...).
// The bare name itself is tried only for HEAD and a full ref name, so a
// name like "config" is never read from a file in the git dir.
func lookupRef(r *gogit.Repository, name string) (plumbing.Hash, bool) {
	for i, rule := range plumbing.RefRevParseRules {
		if i == 0 && name != "HEAD" && !strings.HasPrefix(name, "refs/") {
			continue
		}
		ref, err := storer.ResolveReference(r.Storer, plumbing.ReferenceName(fmt.Sprintf(rule, name)))
		if err == nil {
			return ref.Hash(), true
		}
	}
	return plumbing.ZeroHash, false
}

// peelCommit reads h as a commit, or as an annotated tag of one.
func peelCommit(r *gogit.Repository, h plumbing.Hash) (*object.Commit, error) {
	if c, err := r.CommitObject(h); err == nil {
		return c, nil
	}
	tag, err := r.TagObject(h)
	if err != nil {
		return nil, gitserver.ErrUnknownRev
	}
	c, err := tag.Commit()
	if err != nil {
		return nil, gitserver.ErrUnknownRev
	}
	return c, nil
}
