package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// CommitFiles implements gitserver.Stacks: the git half of POST /commits.
// It runs the steps of a receive-pack push in the same order:
//
//  1. Before writing anything: the request's own checks and the push
//     path's cheap gates (socket.PrecheckServerPush), then the edits
//     against the base tree.
//  2. Before taking the lock: the blobs, tree and commit, written into an
//     object quarantine (socket.Quarantine) the way receive-pack holds a
//     pushed pack, and checked with index-pack --strict under the same
//     fsck rules a push gets.
//  3. Under the repo lock: the branch must still be at the base, the new
//     review's record is carved (as gs review create does before its
//     push), the manifest a client push would carry is written, and
//     socket.AcceptServerPush validates, migrates the objects, moves the
//     refs and records the push.
//
// The repo is the write's cache, which is current only under the write:
// the write is taken first, and steps 1 and 2 read and build there, so the
// quarantine migrates into the cache and the commit step uploads its
// objects with the ref move.
//
// A refused push leaves nothing behind: the quarantine is removed and a
// carved record deleted. Once the refs moved, the record stays even when
// recording the patchset failed, and the result says so in Warning.
func (st *Stacks) CommitFiles(ctx context.Context, req gitserver.CommitFilesRequest) (_ gitserver.CommitFilesResult, err error) {
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.CommitFilesResult{}, err
	}
	// The repo the write used: the cache the write moves bare to.
	defer func() { st.srv.touchSize(req.Repo, bare) }()
	// The events go out with the caller's context, never the write's: they
	// are published once the write has ended.
	caller := ctx

	// A refused push may still have recorded an earlier push its branch
	// owed (the catch-up in the push's pre-receive half); those events go
	// out once everything below is done, the lock and a carve's rollback
	// included.
	var refused socket.ServerPushResult
	defer func() { refused.Publish(caller) }()
	// So do the events of what the branch owed before this commit, which
	// the catch-up below records.
	var owed []gitserver.Event
	defer func() { st.srv.publishOwed(caller, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.CommitFilesResult{}, err
	}
	locked := true
	defer func() {
		if locked {
			endWrite(ctx, wl, &err)
		}
	}()
	ctx, bare = wl.Context(ctx), wl.Dir()

	if err := checkCommitRequest(ctx, bare, req); err != nil {
		return gitserver.CommitFilesResult{}, err
	}
	if req.Branch == req.DefaultBranch {
		// The push path refuses it too; saying so first beats calling the
		// default branch moved.
		return gitserver.CommitFilesResult{}, stackErr(409, "base_branch", fmt.Sprintf(
			"%s is the repo's default branch, which changes only by landing reviews; commit to another branch with a review", req.Branch), nil)
	}
	branchRef := refs.StackTipRef(req.Branch)
	tip, err := refs.ReadTip(ctx, bare, branchRef)
	if err != nil && !errors.Is(err, refs.ErrNoSuchRef) {
		return gitserver.CommitFilesResult{}, internalErr("read_branch", err)
	}
	if err := socket.PrecheckServerPush(ctx, st.cb, bare, req.Repo, req.ActorULID, req.ActorToken, branchRef, tip); err != nil {
		return gitserver.CommitFilesResult{}, pushErr(req, err)
	}
	r, err := openBare(bare)
	if err != nil {
		return gitserver.CommitFilesResult{}, err
	}
	root, err := rootTree(r, req.Base)
	if errors.Is(err, gitserver.ErrUnknownRev) {
		return gitserver.CommitFilesResult{}, stackErr(404, "unknown_base", "base "+req.Base+" names no commit in this repo", nil)
	}
	if err != nil {
		return gitserver.CommitFilesResult{}, internalErr("read_base", err)
	}
	changes, err := planEdits(r, root, req.Edits)
	if err != nil {
		return gitserver.CommitFilesResult{}, err
	}

	q, err := socket.NewQuarantine(bare)
	if err != nil {
		return gitserver.CommitFilesResult{}, internalErr("quarantine", err)
	}
	defer q.Remove()
	commit, err := buildCommit(ctx, bare, q, req, root.Hash.String(), changes)
	if err != nil {
		return gitserver.CommitFilesResult{}, err
	}

	// Catch the branch up before the carve below reads its stack and the
	// manifest is built: the push's own pre-receive half would catch up
	// too, but only after the carve planned from the records.
	if owed, err = catchUpBranchAlone(ctx, req.Repo, bare, req.DefaultBranch, req.Branch); err != nil {
		return gitserver.CommitFilesResult{}, catchUpStackErr(err)
	}
	if tip, err = refs.ReadTip(ctx, bare, branchRef); err != nil && !errors.Is(err, refs.ErrNoSuchRef) {
		return gitserver.CommitFilesResult{}, internalErr("read_branch", err)
	}
	oldBlob, mOld, err := readBranchManifest(ctx, bare, req.Branch)
	if err != nil {
		return gitserver.CommitFilesResult{}, internalErr("read_manifest", err)
	}
	if tip != "" && tip != req.Base {
		return gitserver.CommitFilesResult{}, branchMovedErr(req, tip, mOld)
	}

	// The manifest the push of commit would carry.
	stack := tip != "" && mOld != nil && len(mOld.Reviews) > 0
	var mNew *manifest.Manifest
	var newReview *store.Review
	if req.NewReview {
		newReview, err = carveForCommit(ctx, bare, req)
		if err != nil {
			return gitserver.CommitFilesResult{}, err
		}
		defer func() {
			if newReview != nil {
				dropCarve(context.WithoutCancel(ctx), req.Repo, bare, newReview.ReviewID)
			}
		}()
	}
	switch {
	case stack && newReview != nil:
		mNew = cloneManifest(mOld)
		mNew.Reviews = append(mNew.Reviews, manifest.ManifestRow{ReviewID: newReview.ReviewID, TipSHA: commit})
		mNew.BranchTip = commit
	case stack && mOld.Reviews[len(mOld.Reviews)-1].TipSHA == tip:
		mNew = cloneManifest(mOld)
		mNew.Reviews[len(mNew.Reviews)-1].TipSHA = commit
		mNew.BranchTip = commit
	case stack:
		// Commits above the top review stay uncovered, as a gs commit
		// there leaves them: the push moves only the branch.
	case newReview != nil:
		mNew = &manifest.Manifest{
			Branch:    refs.ManifestBranch(req.Branch),
			BranchTip: commit,
			Reviews:   []manifest.ManifestRow{{ReviewID: newReview.ReviewID, TipSHA: commit}},
		}
		if newReview.BaseBranch != req.DefaultBranch {
			mNew.Base = newReview.BaseBranch
		}
	}

	push := socket.ServerPush{
		Bare:        bare,
		Repo:        req.Repo,
		PusherULID:  req.ActorULID,
		PusherAgent: req.ActorAgent,
		PusherToken: req.ActorToken,
		Branch:      socket.Update{Ref: branchRef, Old: tip, New: commit},
		Quarantine:  q,
		Limits:      st.limits,
	}
	if mNew != nil {
		body, err := manifest.MarshalBlob(mNew)
		if err != nil {
			return gitserver.CommitFilesResult{}, internalErr("marshal_manifest", err)
		}
		blob, err := hashObjectIn(ctx, bare, q, body)
		if err != nil {
			return gitserver.CommitFilesResult{}, internalErr("hash_manifest", err)
		}
		manifestRef, err := refs.ManifestRef(req.Branch)
		if err != nil {
			return gitserver.CommitFilesResult{}, stackErr(400, "invalid_branch", err.Error(), nil)
		}
		push.Manifest = &socket.Update{Ref: manifestRef, Old: oldBlob, New: blob}
	}
	accepted, err := socket.AcceptServerPush(ctx, st.cb, push)
	var recordErr *socket.RecordError
	if err != nil && !errors.As(err, &recordErr) {
		refused = accepted
		return gitserver.CommitFilesResult{}, pushErr(req, err)
	}
	// The refs moved: the review's record stays, whatever else failed.
	created := newReview != nil
	newReview = nil
	locked = false
	endErr := wl.End(ctx)
	st.srv.publishOwed(caller, owed)
	owed = nil
	// The commit is authored as the actor (the app's CommitIdentity), named
	// before the push's moves.
	if req.Author.Email != "" && req.ActorULID != "" && !refs.Synthetic(req.ActorULID) {
		st.publishServerCommits(caller, req.Repo, []gitserver.ServerCommit{{SHA: commit, UserULID: req.ActorULID}})
	}
	accepted.Publish(caller)
	if endErr != nil {
		return gitserver.CommitFilesResult{}, lockErr(endErr)
	}

	res := gitserver.CommitFilesResult{Commit: commit, Branch: req.Branch, Base: req.Base, CreatedBranch: tip == ""}
	if recordErr != nil {
		res.Warning = recordErr.Error() + "; push the branch from a clone (gs sync, then gs push) to record it"
		return res, nil
	}
	if mNew != nil {
		top := mNew.Reviews[len(mNew.Reviews)-1]
		for _, ps := range accepted.Patchsets {
			if ps.ReviewID == top.ReviewID && top.TipSHA == commit {
				res.Review = &gitserver.CommittedReview{ReviewID: ps.ReviewID, Patchset: ps.Num, Kind: ps.Kind, Created: created}
			}
		}
	}
	return res, nil
}

// buildCommit writes the edits' blobs, the tree and the commit into q and
// checks them as receive-pack checks a pushed pack. It returns the
// commit's id.
func buildCommit(ctx context.Context, bare string, q *socket.Quarantine, req gitserver.CommitFilesRequest, baseTree string, changes []fileChange) (string, error) {
	blobs, err := hashBlobsIn(ctx, bare, q, changes)
	if err != nil {
		return "", internalErr("hash_object", err)
	}
	tree, err := writeTreeWithChanges(ctx, bare, req.Base, changes, blobs, q.Env())
	if err != nil {
		return "", internalErr("write_tree", err)
	}
	if tree == baseTree {
		return "", stackErr(422, "no_change", "every file already matches the base", nil)
	}
	commit, err := commitTreeIn(ctx, bare, q, tree, req.Base, req.Message, req.Author)
	if err != nil {
		return "", internalErr("commit_tree", err)
	}
	if err := fsckNewObjects(ctx, bare, q, commit, req.Base); err != nil {
		return "", err
	}
	return commit, nil
}

// hashBlobsIn writes each non-delete change's body as a blob into q with
// one git process, returning the ids in change order ("" for a delete).
func hashBlobsIn(ctx context.Context, bare string, q *socket.Quarantine, changes []fileChange) ([]string, error) {
	blobs := make([]string, len(changes))
	dir, err := os.MkdirTemp("", "gitstack-commit-blobs-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	var paths strings.Builder
	var order []int
	for i, c := range changes {
		if c.delete {
			continue
		}
		p := filepath.Join(dir, strconv.Itoa(i))
		if err := os.WriteFile(p, c.body, 0o600); err != nil {
			return nil, err
		}
		paths.WriteString(p + "\n")
		order = append(order, i)
	}
	if len(order) == 0 {
		return blobs, nil
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Env: q.Env()}, "hash-object", "-w", "--no-filters", "--stdin-paths")
	cmd.Stdin = strings.NewReader(paths.String())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("hash-object: %w\n%s", err, stderr.String())
	}
	ids := strings.Fields(string(out))
	if len(ids) != len(order) {
		return nil, fmt.Errorf("hash-object: %d ids for %d files", len(ids), len(order))
	}
	for k, i := range order {
		blobs[i] = ids[k]
	}
	return blobs, nil
}

// hashObjectIn writes body as a blob into q.
func hashObjectIn(ctx context.Context, bare string, q *socket.Quarantine, body []byte) (string, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Env: q.Env()}, "hash-object", "-w", "--stdin")
	cmd.Stdin = bytes.NewReader(body)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("hash-object: %w\n%s", err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// commitTreeIn writes the commit of tree on parent into q, authored and
// committed by author, now.
func commitTreeIn(ctx context.Context, bare string, q *socket.Quarantine, tree, parent, message string, author gitserver.CommitAuthor) (string, error) {
	id := gitcmd.Identity{AuthorName: author.Name, AuthorEmail: author.Email, CommitterName: author.Name, CommitterEmail: author.Email}.
		WithFallback(landCommitIdentity)
	now := time.Now().UTC().Format(time.RFC3339)
	env := append(q.Env(),
		"GIT_AUTHOR_NAME="+id.AuthorName, "GIT_AUTHOR_EMAIL="+id.AuthorEmail, "GIT_AUTHOR_DATE="+now,
		"GIT_COMMITTER_NAME="+id.CommitterName, "GIT_COMMITTER_EMAIL="+id.CommitterEmail, "GIT_COMMITTER_DATE="+now)
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Env: env}, "commit-tree", tree, "-p", parent)
	cmd.Stdin = strings.NewReader(message)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("commit-tree: %w\n%s", err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// fsckNewObjects checks the objects commit adds over base the way
// receive-pack checks a pushed pack with receive.fsckObjects: packed and
// fed to index-pack --strict, with the same message downgrades a push
// gets (gitcmd.ReceiveFsckConfig). A file a clone must not receive (a
// .gitmodules with an option-shaped url or a path escaping the work tree,
// a .git spelled to slip past case or Unicode folding, an oversized
// .gitattributes) is refused as invalid_objects.
func fsckNewObjects(ctx context.Context, bare string, q *socket.Quarantine, commit, base string) error {
	// The checked pack is scratch, outside the quarantine: the objects
	// already sit there loose, and migrating the pack too would store
	// every commit twice until gc.
	dir, err := os.MkdirTemp("", "gitstack-commit-fsck-*")
	if err != nil {
		return internalErr("fsck_scratch", err)
	}
	defer os.RemoveAll(dir)
	packPath := filepath.Join(dir, "check.pack")
	packFile, err := os.Create(packPath)
	if err != nil {
		return internalErr("fsck_scratch", err)
	}
	pack := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Env: q.Env()}, "pack-objects", "--revs", "--stdout", "-q")
	pack.Stdin = strings.NewReader(commit + "\n^" + base + "\n")
	var packErr bytes.Buffer
	pack.Stdout, pack.Stderr = packFile, &packErr
	runErr := pack.Run()
	if err := packFile.Close(); runErr == nil {
		runErr = err
	}
	if runErr != nil {
		return internalErr("pack_objects", fmt.Errorf("pack-objects: %w\n%s", runErr, packErr.String()))
	}
	// index-pack of a named pack writes only the index it is given (-o);
	// the quarantine's objects and the repo's, as its alternate, are what
	// the new objects' links are checked against.
	check := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Env: q.Env()},
		"index-pack", gitcmd.ReceiveStrictArg(), "-o", filepath.Join(dir, "check.idx"), packPath)
	var checkErr bytes.Buffer
	check.Stdout, check.Stderr = io.Discard, &checkErr
	if err := check.Run(); err != nil {
		return stackErr(422, "invalid_objects", "the commit holds content a clone must not receive: "+fsckReason(checkErr.String()), nil)
	}
	return nil
}

// fsckReason is index-pack's complaint, one line.
func fsckReason(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "error:"))
		if line != "" && !strings.HasPrefix(line, "fatal:") {
			return redact.OneLine(line, 300)
		}
	}
	return redact.OneLine(strings.TrimSpace(stderr), 300)
}

// checkCommitRequest refuses a request that could never be committed,
// before the lock: a bad branch name or base id, no edits, a path git
// would refuse, a path named twice or under a file the same request
// writes, or an empty message.
func checkCommitRequest(ctx context.Context, bare string, req gitserver.CommitFilesRequest) error {
	if err := refs.ValidStackKey(req.Branch); err != nil {
		return stackErr(400, "invalid_branch", err.Error(), nil)
	}
	if _, err := gitBytes(ctx, bare, "check-ref-format", refs.StackTipRef(req.Branch)); err != nil {
		return stackErr(400, "invalid_branch", fmt.Sprintf("invalid branch %q", req.Branch), nil)
	}
	if _, err := refs.ManifestRef(req.Branch); err != nil {
		return stackErr(400, "invalid_branch", err.Error(), nil)
	}
	if !plumbing.IsHash(req.Base) {
		return stackErr(400, "invalid_base", "base must be a full commit id", nil)
	}
	if strings.TrimSpace(req.Message) == "" {
		return stackErr(400, "bad_request", "a commit message is required", nil)
	}
	if len(req.Edits) == 0 {
		return stackErr(400, "bad_request", "no file edits", nil)
	}
	if req.NewReview {
		if e := textErr(map[string]string{"title": commitReviewTitle(req)}); e != nil {
			return e
		}
	}
	seen := make(map[string]bool, len(req.Edits))
	for _, e := range req.Edits {
		if err := gitserver.ValidateCommitPath(e.Path); err != nil {
			return stackErr(400, "invalid_path", fmt.Sprintf("%q: %v", e.Path, err), map[string]any{"path": e.Path})
		}
		if seen[e.Path] {
			return stackErr(400, "invalid_path", fmt.Sprintf("%q is named twice", e.Path), map[string]any{"path": e.Path})
		}
		seen[e.Path] = true
	}
	for _, e := range req.Edits {
		for dir := parentDir(e.Path); dir != ""; dir = parentDir(dir) {
			if seen[dir] {
				return stackErr(422, "path_conflict", fmt.Sprintf("%q is under %q, which this commit also writes as a file", e.Path, dir), map[string]any{"path": e.Path})
			}
		}
	}
	return nil
}

// planEdits checks each edit against the base tree and returns the changes
// to apply, sorted by path, leaving out edits that change nothing. A
// modified file keeps its mode; a new file is 100644. Refused: a path whose
// parent is a file, a path that is a folder, an edit to a symlink or
// submodule, and a delete of a path the base lacks.
func planEdits(r *gogit.Repository, root *object.Tree, edits []gitserver.FileEdit) ([]fileChange, error) {
	sorted := slices.Clone(edits)
	slices.SortFunc(sorted, func(a, b gitserver.FileEdit) int { return strings.Compare(a.Path, b.Path) })
	var out []fileChange
	for _, e := range sorted {
		entry, blockedBy, err := lookupEntry(r, root, e.Path)
		if err != nil {
			return nil, internalErr("read_base", err)
		}
		details := map[string]any{"path": e.Path}
		switch {
		case blockedBy != "":
			return nil, stackErr(422, "path_conflict", fmt.Sprintf("%q is under %q, which is a file in the base", e.Path, blockedBy), details)
		case entry != nil && entry.Mode == filemode.Dir:
			return nil, stackErr(422, "path_is_folder", fmt.Sprintf("%q is a folder in the base; name the files in it", e.Path), details)
		case entry != nil && (entry.Mode == filemode.Symlink || entry.Mode == filemode.Submodule):
			return nil, stackErr(422, "unsupported_file", fmt.Sprintf("%q is a symlink or submodule; edit it from a clone", e.Path), details)
		case e.Delete && entry == nil:
			return nil, stackErr(404, "path_not_found", fmt.Sprintf("cannot delete %q: the base has no such file", e.Path), details)
		case e.Delete:
			out = append(out, fileChange{path: e.Path, delete: true})
		case entry != nil && entry.Hash == plumbing.ComputeHash(plumbing.BlobObject, e.Content):
			// Unchanged: nothing to write.
		default:
			mode := "100644"
			if entry != nil && entry.Mode == filemode.Executable {
				mode = "100755"
			}
			out = append(out, fileChange{path: e.Path, body: e.Content, mode: mode})
		}
	}
	if len(out) == 0 {
		return nil, stackErr(422, "no_change", "every file already matches the base", nil)
	}
	return out, nil
}

// lookupEntry finds p in root. entry is nil when p is absent; blockedBy
// names the first parent of p that is not a folder, when one is.
func lookupEntry(r *gogit.Repository, root *object.Tree, p string) (entry *object.TreeEntry, blockedBy string, err error) {
	segs := strings.Split(p, "/")
	tree := root
	for i, seg := range segs {
		var found *object.TreeEntry
		for j := range tree.Entries {
			if tree.Entries[j].Name == seg {
				found = &tree.Entries[j]
				break
			}
		}
		if found == nil {
			return nil, "", nil
		}
		if i == len(segs)-1 {
			return found, "", nil
		}
		if found.Mode != filemode.Dir {
			return nil, strings.Join(segs[:i+1], "/"), nil
		}
		if tree, err = r.TreeObject(found.Hash); err != nil {
			return nil, "", fmt.Errorf("read tree %s: %w", strings.Join(segs[:i+1], "/"), err)
		}
	}
	return nil, "", nil
}

func parentDir(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return ""
	}
	return p[:i]
}

// readBranchManifest returns the branch's manifest blob and its parsed
// manifest; "" and nil when the branch has none.
func readBranchManifest(ctx context.Context, bare, branch string) (string, *manifest.Manifest, error) {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return "", nil, err
	}
	blob, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", blob)
	if err != nil {
		return "", nil, err
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return "", nil, err
	}
	return blob, m, nil
}

// cloneManifest copies m for the next push. Resolves are left out: a
// push's resolves are its own, and the stored manifest still carries the
// last push's.
func cloneManifest(m *manifest.Manifest) *manifest.Manifest {
	out := *m
	out.Reviews = slices.Clone(m.Reviews)
	out.Fixes = slices.Clone(m.Fixes)
	out.Resolves = nil
	return &out
}

// branchMovedErr is the refusal for a branch no longer at the request's
// base: mid_stack when the base is the tip of a review below the top (an
// edit there needs a clone), else branch_moved.
func branchMovedErr(req gitserver.CommitFilesRequest, tip string, m *manifest.Manifest) error {
	details := map[string]any{"branch": req.Branch, "branch_tip": tip, "base": req.Base}
	if m != nil {
		for _, row := range m.Reviews[:max(len(m.Reviews)-1, 0)] {
			if row.TipSHA == req.Base {
				details["review_id"] = row.ReviewID
				return stackErr(409, "mid_stack", fmt.Sprintf(
					"%s is the tip of %s, below the top of the stack on %s; edit it from a clone (gs checkout %s, then gs amend or gs commit)",
					req.Base, row.ReviewID, req.Branch, strings.ToLower(row.ReviewID)), details)
			}
		}
	}
	return stackErr(409, "branch_moved", fmt.Sprintf(
		"%s is at %s, not %s, the commit the files came from", req.Branch, tip, req.Base), details)
}

// commitReviewTitle is the title of the review a commit opens: the
// request's, or the commit message's first line.
func commitReviewTitle(req gitserver.CommitFilesRequest) string {
	if req.Title != "" {
		return req.Title
	}
	return firstLine(strings.TrimSpace(req.Message))
}

// carveForCommit writes the record of the review a commit opens, with no
// patchset yet, as CarveReview does for gs review create; the push records
// its first patchset. The caller holds the repo lock.
func carveForCommit(ctx context.Context, bare string, req gitserver.CommitFilesRequest) (*store.Review, error) {
	title := commitReviewTitle(req)
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return nil, err
	}
	defer h.Close()
	rec, _, err := carveLocked(ctx, bare, h, gitserver.CarveRequest{
		Repo:          req.Repo,
		Branch:        req.Branch,
		Title:         title,
		DefaultBranch: req.DefaultBranch,
		AuthorULID:    req.ActorULID,
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// dropCarve deletes the record carveForCommit wrote for a commit whose push
// was refused, through a handle of its own: the carve's and the push's
// handles are closed by then. Best effort, as the push's refusal is the
// error the caller sees. The caller holds the repo lock.
func dropCarve(ctx context.Context, repo gitserver.RepoID, bare, reviewID string) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return
	}
	defer h.Close()
	_ = store.DeleteReview(ctx, h, bare, reviewID)
}

// pushErr maps a refused server push to its refusal.
func pushErr(req gitserver.CommitFilesRequest, err error) error {
	var refused *socket.PushRefusal
	switch {
	case errors.Is(err, socket.ErrRefMoved):
		return stackErr(409, "branch_moved", req.Branch+" moved while the commit was being written",
			map[string]any{"branch": req.Branch, "base": req.Base})
	case errors.As(err, &refused):
		status := 409
		switch refused.Code {
		case "plan_readonly":
			status = 403
		case "push_refused":
			status = 403
		case "invalid_push":
			status = 400
		case "push_authorization":
			status = 503
		case "repo_policy":
			return internalErr("repo_policy", err)
		case gitserver.CodeReviewStorageUnavailable:
			// Pre-receive could not open the repo's review data; transient.
			return &gitserver.StackError{Status: 503, Code: refused.Code, Message: refused.Message}
		}
		if refused.Status >= 400 && refused.Status < 500 {
			status = refused.Status
		}
		return stackErr(status, refused.Code, refused.Message, nil)
	}
	return internalErr("commit_files", err)
}
