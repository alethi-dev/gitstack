package local

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// SeedRepo implements gitserver.Lifecycle. Its writes are the demo seed's:
// the same objects, refs and records come out, so the demo repo is
// byte-identical on every deploy. Each review's patchset is pinned
// (refs/gitstack/reviews/R<n>/patchsets/1), as a push pins it.
//
// The repo is made as CreateRepo makes it, with no seed commit, and the
// seed runs as one write (lockRepo) in the write's folder: the repo's
// cache, where each ref the seed moves goes through the commit step, which
// stores the objects it reaches, so a seeded repo is in the truth like any
// other.
func (s *Server) SeedRepo(ctx context.Context, req gitserver.SeedRepoRequest) (gitserver.SeedRepoResult, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.SeedRepo")
	defer endSpan()
	if _, _, ok := req.Repo.NamespaceName(); !ok {
		return gitserver.SeedRepoResult{}, gitserver.ErrRepoNotFound
	}
	p, err := s.path(req.Repo)
	if err != nil {
		return gitserver.SeedRepoResult{}, err
	}
	if err := s.makeSeedRepo(ctx, req.Repo, p); err != nil {
		return gitserver.SeedRepoResult{}, err
	}
	wl, err := lockRepo(ctx, req.Repo, p)
	if err != nil {
		return gitserver.SeedRepoResult{}, err
	}
	bare := wl.Dir()
	out, err := func() (_ gitserver.SeedRepoResult, err error) {
		defer endWrite(ctx, wl, &err)
		return seedLocked(wl.Context(ctx), bare, req)
	}()
	// The seed reports no size of its own: it is measured after the write
	// ends, as any other write's is (touchSize).
	s.touchSize(req.Repo, bare)
	if err != nil {
		return gitserver.SeedRepoResult{}, err
	}
	return out, nil
}

// makeSeedRepo makes the repo SeedRepo writes, in the truth as CreateRepo
// makes it (createInTruth), on its default branch, main. A repo that
// exists already is seeded as it is: a create that finds it is no error
// (that includes a deleted repo, whose write then fails as not found).
func (s *Server) makeSeedRepo(ctx context.Context, repo gitserver.RepoID, p string) error {
	err := s.createInTruth(ctx, gitserver.CreateRepoRequest{Repo: repo}, p)
	if errors.Is(err, gitserver.ErrRepoExists) {
		return nil
	}
	return err
}

// seedLocked writes req's commits and stacks into bare, the folder of the
// seed's write, under that write's ctx.
func seedLocked(ctx context.Context, bare string, req gitserver.SeedRepoRequest) (gitserver.SeedRepoResult, error) {
	var out gitserver.SeedRepoResult
	objs := newSeedObjects()
	for i, c := range req.Commits {
		sha, tree, err := seedCommit(ctx, bare, objs, c, out.Commits)
		if err != nil {
			return gitserver.SeedRepoResult{}, &gitserver.StepError{Step: "build commits", Err: fmt.Errorf("commit %d: %w", i, err)}
		}
		out.Commits = append(out.Commits, sha)
		out.Trees = append(out.Trees, tree)
	}
	for i := range req.Stacks {
		ids, err := seedStack(ctx, bare, req.Repo, &req.Stacks[i], out)
		if err != nil {
			return gitserver.SeedRepoResult{}, err
		}
		out.ReviewIDs = append(out.ReviewIDs, ids)
	}
	return out, nil
}

// seedStack writes st's reviews and, for an open stack, its manifest,
// branch and description.
func seedStack(ctx context.Context, bare string, repo gitserver.RepoID, st *gitserver.SeedStack, out gitserver.SeedRepoResult) ([]string, error) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return nil, &gitserver.StepError{Step: "build reviews", Err: err}
	}
	defer h.Close()
	ids, err := seedReviews(ctx, h, bare, repo, st, out)
	if err != nil {
		return nil, &gitserver.StepError{Step: "build reviews", Err: err}
	}
	if st.Landed != nil {
		return ids, nil
	}
	tip := out.Commits[st.Base]
	rows := make([]manifest.ManifestRow, len(ids))
	for i, id := range ids {
		rows[i] = manifest.ManifestRow{ReviewID: id, TipSHA: out.Commits[st.Reviews[i].Commit]}
		tip = rows[i].TipSHA
	}
	if err := seedManifest(ctx, h, bare, st.Branch, tip, rows); err != nil {
		return nil, &gitserver.StepError{Step: "write manifest", Err: err}
	}
	if err := refs.UpdateRef(ctx, bare, "refs/heads/"+st.Branch, tip, ""); err != nil {
		return nil, &gitserver.StepError{Step: "write branch ref", Err: err}
	}
	if st.Description != "" {
		if _, err := store.SaveBranchDescription(ctx, h, &store.BranchDescription{
			Branch:      st.Branch,
			Description: st.Description,
			UpdatedAt:   st.CreatedAt,
			UpdatedBy:   st.AuthorULID,
		}, ""); err != nil {
			return nil, &gitserver.StepError{Step: "write description", Err: err}
		}
	}
	return ids, nil
}

// seedObjects remembers the blobs and trees one seed has written, so a file
// or directory a later commit leaves unchanged is not written again: each
// commit's Files is its whole tree.
type seedObjects struct {
	blobs map[string]string // contents -> blob id
	trees map[string]string // sorted entries -> tree id
}

func newSeedObjects() *seedObjects {
	return &seedObjects{blobs: map[string]string{}, trees: map[string]string{}}
}

// seedCommit writes c's tree and commit, and its branch when it names one.
// written are the ids of the commits before it, for its parent.
func seedCommit(ctx context.Context, bare string, objs *seedObjects, c gitserver.SeedCommit, written []string) (sha, tree string, err error) {
	var entries []pathEntry
	for path, body := range c.Files {
		blob, ok := objs.blobs[body]
		if !ok {
			blob, err = refs.HashObject(ctx, bare, []byte(body))
			if err != nil {
				return "", "", fmt.Errorf("hash-object %s: %w", path, err)
			}
			objs.blobs[body] = blob
		}
		entries = append(entries, pathEntry{path: path, sha: blob})
	}
	tree, err = makeNestedTree(ctx, bare, objs, entries)
	if err != nil {
		return "", "", fmt.Errorf("mktree: %w", err)
	}
	parent := ""
	if c.Parent >= 0 {
		if c.Parent >= len(written) {
			return "", "", fmt.Errorf("parent %d is not an earlier commit", c.Parent)
		}
		parent = written[c.Parent]
	}
	sha, err = refs.CommitTree(ctx, bare, refs.CommitTreeArgs{
		Tree:           tree,
		Parent:         parent,
		AuthorName:     c.AuthorName,
		AuthorEmail:    c.AuthorEmail,
		AuthorWhen:     c.AuthorWhen,
		CommitterName:  c.CommitterName,
		CommitterEmail: c.CommitterEmail,
		CommitterWhen:  c.CommitterWhen,
		Message:        c.Message,
	})
	if err != nil {
		return "", "", fmt.Errorf("commit-tree: %w", err)
	}
	if c.Branch == "" {
		return sha, tree, nil
	}
	if err := refs.UpdateRef(ctx, bare, "refs/heads/"+c.Branch, sha, ""); err != nil {
		// A branch an earlier, partial seed left stands; its tip stands in
		// for the commit.
		if !errors.Is(err, refs.ErrNonFastForward) {
			return "", "", fmt.Errorf("update-ref %s: %w", c.Branch, err)
		}
		existing, readErr := refs.ReadTip(ctx, bare, "refs/heads/"+c.Branch)
		if readErr != nil {
			return "", "", fmt.Errorf("read existing %s tip: %w", c.Branch, readErr)
		}
		sha = existing
	}
	return sha, tree, nil
}

// seedReviews allocates a review id per stack review and saves its record,
// with one initial patchset over the review below it (the base for the
// first), pinned as a push pins it. A landed stack's reviews are saved
// landed.
func seedReviews(ctx context.Context, h *store.Handle, bare string, repo gitserver.RepoID, st *gitserver.SeedStack, res gitserver.SeedRepoResult) ([]string, error) {
	var ids []string
	prev := res.Commits[st.Base]
	for i, sr := range st.Reviews {
		id, err := store.AllocateReviewID(ctx, h)
		if err != nil {
			return nil, fmt.Errorf("allocate review id slice %d: %w", i, err)
		}
		rid := fmt.Sprintf("R%d", id)
		tip := res.Commits[sr.Commit]
		created := sr.CreatedAt
		if created == "" {
			created = st.CreatedAt
		}
		r := &store.Review{
			ReviewID:         rid,
			Repo:             repo.String(),
			BranchName:       st.Branch,
			BaseBranch:       st.BaseBranch,
			PositionInStack:  i + 1,
			AuthorULID:       st.AuthorULID,
			Title:            sr.Title,
			Status:           store.StatusOpen,
			CreatedAt:        created,
			DefaultMergeKind: store.MergeKindSquash,
			ReviewerULIDs:    sr.ReviewerULIDs,
			Patchsets: []store.Patchset{{
				Num:          1,
				Kind:         store.PatchsetKindInitial,
				TipSHA:       tip,
				TipTreeSHA:   res.Trees[sr.Commit],
				BaseSHA:      prev,
				CommitSHAs:   []string{tip},
				BranchPushID: sr.PushID,
				CreatedAt:    created,
				PushedByULID: st.AuthorULID,
			}},
		}
		if l := st.Landed; l != nil {
			r.Status = store.StatusLanded
			r.LandedAt = l.At
			r.LandedMergeKind = store.MergeKindSquash
			r.LandedCommitSHA = tip
			r.LandedByULID = l.ByULID
			r.LandID = l.LandID
		}
		// Pinned as a push pins it, before its record, so the patchset's
		// commit is held by a ref of its own and the review audit finds no
		// patchset without a pin where the records are in Postgres.
		if err := store.WritePatchsetPin(ctx, bare, rid, 1, tip); err != nil {
			return nil, fmt.Errorf("pin review %s: %w", rid, err)
		}
		if _, err := store.SaveReview(ctx, h, r, ""); err != nil {
			return nil, fmt.Errorf("save review %s: %w", rid, err)
		}
		ids = append(ids, rid)
		prev = tip
	}
	return ids, nil
}

// seedManifest writes branch's manifest through the socket primitive, so
// the pre-receive gate's record for the branch is invalidated with the
// write (every server-side manifest-ref rewrite goes through it).
func seedManifest(ctx context.Context, h *store.Handle, bare, branch, tip string, rows []manifest.ManifestRow) error {
	blob, err := manifest.MarshalBlob(&manifest.Manifest{Branch: branch, BranchTip: tip, Reviews: rows})
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	blobSHA, err := refs.HashObject(ctx, bare, blob)
	if err != nil {
		return fmt.Errorf("hash manifest blob: %w", err)
	}
	return socket.RewriteManifestRef(ctx, h, bare, branch, blobSHA, "")
}

// pathEntry is a file at a path that may name subdirectories.
type pathEntry struct {
	path string
	sha  string
}

// makeNestedTree builds a git tree that supports subdirectories (e.g.
// auth/user.go): it groups entries by their top-level directory, builds the
// sub-trees recursively, then the root tree.
func makeNestedTree(ctx context.Context, bare string, objs *seedObjects, entries []pathEntry) (string, error) {
	subDirs := map[string][]pathEntry{}
	var rootEntries []refs.TreeEntry
	for _, e := range entries {
		dir, base, nested := strings.Cut(e.path, "/")
		if !nested {
			rootEntries = append(rootEntries, refs.TreeEntry{Name: dir, SHA: e.sha})
			continue
		}
		subDirs[dir] = append(subDirs[dir], pathEntry{path: base, sha: e.sha})
	}
	for dirName, subEntries := range subDirs {
		subTree, err := makeNestedTree(ctx, bare, objs, subEntries)
		if err != nil {
			return "", err
		}
		rootEntries = append(rootEntries, refs.TreeEntry{Name: dirName, SHA: subTree, Type: refs.TreeEntryTree})
	}
	if len(rootEntries) == 0 {
		return "", fmt.Errorf("makeNestedTree: empty entry set")
	}
	slices.SortFunc(rootEntries, func(a, b refs.TreeEntry) int { return strings.Compare(a.Name, b.Name) })
	var key strings.Builder
	for _, e := range rootEntries {
		fmt.Fprintf(&key, "%s %s %s\n", e.Type, e.SHA, e.Name)
	}
	if id, ok := objs.trees[key.String()]; ok {
		return id, nil
	}
	id, err := refs.MakeTree(ctx, bare, rootEntries)
	if err != nil {
		return "", err
	}
	objs.trees[key.String()] = id
	return id, nil
}
