package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/repos/gitfile"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// The settings operations are the git half of review/proposal: settings
// edits become ordinary reviews on reserved branches, which the server
// creates without a client push. A policy edit's review is authored as the
// system user so the requesting owner is a non-author and their own LGTM
// counts; a vouch edit's is the asking writer's (the request's AuthorULID).

var _ gitserver.Settings = (*Server)(nil)

// proposalOrigin marks reviews materialized from repo settings
// (Review.Origin); review/proposal.Origin is the same value.
const proposalOrigin = "repo-settings"

// ReadConfig implements gitserver.Settings. A path absent at rev, or a rev
// that names no commit yet (an unborn branch), is left out. A rev outside
// the reads' grammar (gitserver.ParseRev) is ErrInvalidRev; "" reads as
// a rev with no commit.
func (s *Server) ReadConfig(ctx context.Context, repo gitserver.RepoID, rev string, paths []string) (gitserver.ConfigFiles, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ReadConfig", attribute.String("repo", repo.String()))
	defer endSpan()
	if rev != "" && !gitserver.ValidRev(rev) {
		return nil, gitserver.ErrInvalidRev
	}
	return readBare(ctx, s, repo, func(bare string) (gitserver.ConfigFiles, error) {
		bodies, err := gitfile.ReadAt(ctx, bare, rev, paths...)
		if err != nil {
			return nil, err
		}
		out := gitserver.ConfigFiles{}
		for i, p := range paths {
			if bodies[i] != nil {
				out[p] = bodies[i]
			}
		}
		return out, nil
	})
}

// PendingProposal implements gitserver.Settings. Base is "" when the base
// branch has no commits (Source too, unless a proposal is open).
func (s *Server) PendingProposal(ctx context.Context, repo gitserver.RepoID, branch, baseBranch string) (gitserver.Proposal, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.PendingProposal", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (gitserver.Proposal, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			return gitserver.Proposal{}, err
		}
		defer h.Close()
		return pendingProposal(ctx, h, bare, branch, baseBranch)
	})
}

func pendingProposal(ctx context.Context, h *store.Handle, bare, branch, baseBranch string) (gitserver.Proposal, error) {
	var p gitserver.Proposal
	base, err := refs.ReadTip(ctx, bare, "refs/heads/"+baseBranch)
	if err != nil && !errors.Is(err, refs.ErrNoSuchRef) {
		return gitserver.Proposal{}, fmt.Errorf("proposal: read base tip: %w", err)
	}
	p.Base, p.Source = base, base
	rev, ok, err := pendingReview(ctx, h, bare, branch)
	if err != nil {
		return gitserver.Proposal{}, err
	}
	if ok {
		p.Review = rev
		// Edits accumulate: an update starts from the pending proposal's
		// files, so the single replacement commit carries every
		// not-yet-landed change.
		if last := lastPatchset(rev); last != nil {
			p.Source = last.TipSHA
		}
	}
	return p, nil
}

// pendingReview returns the open proposal review on the reserved branch,
// if any.
func pendingReview(ctx context.Context, h *store.Handle, bare, branch string) (*store.Review, bool, error) {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, false, err
	}
	blobSHA, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("proposal: read manifest ref: %w", err)
	}
	body, err := readObject(ctx, bare, blobSHA)
	if err != nil {
		return nil, false, err
	}
	man, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return nil, false, fmt.Errorf("proposal: parse manifest: %w", err)
	}
	if len(man.Reviews) == 0 {
		return nil, false, nil
	}
	rev, _, err := h.LoadReview(ctx, man.Reviews[len(man.Reviews)-1].ReviewID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if rev.Status != store.StatusOpen {
		return nil, false, nil
	}
	return rev, true, nil
}

// fileChange is one path a commit writes (body) or deletes. mode is the
// written file's git mode, "" for a regular file (100644).
type fileChange struct {
	path   string
	body   []byte
	delete bool
	mode   string
}

// ProposeSettings implements gitserver.Settings: under the repo lock, it
// builds one commit on the current base tip carrying the files, moves
// refs/heads/<branch> to it, and creates the branch's review or appends a
// force-push patchset to the open one. A change set that leaves every path
// as it is at the source is ErrNoChange.
func (s *Server) ProposeSettings(ctx context.Context, req gitserver.ProposeSettingsRequest) (_ gitserver.ProposalResult, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ProposeSettings")
	defer endSpan()
	bare, err := s.path(req.Repo)
	if err != nil {
		return gitserver.ProposalResult{}, err
	}
	defer s.touchSize(req.Repo, bare)
	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.ProposalResult{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.ProposalResult{}, err
	}
	defer h.Close()
	// The proposal's branch takes pushes like any other: what one still
	// owes is recorded before its open review is read and its manifest
	// rewritten.
	if owed, err = catchUpFirst(ctx, h, req.Repo, bare, req.BaseBranch, req.Branch); err != nil {
		return gitserver.ProposalResult{}, catchUpRefusal(err)
	}

	p, err := pendingProposal(ctx, h, bare, req.Branch, req.BaseBranch)
	if err != nil {
		return gitserver.ProposalResult{}, err
	}
	if p.Base == "" {
		return gitserver.ProposalResult{}, gitserver.ErrNoBaseCommit
	}
	if p.Base != req.ExpectBase || p.Source != req.ExpectSource {
		return gitserver.ProposalResult{}, gitserver.ErrStale
	}
	author := req.AuthorULID
	if author == "" {
		author = refs.SystemULID
	}
	baseTip, sourceRev := p.Base, p.Source
	// The branch's tip is what the new commit replaces. With a proposal
	// open that is its last patchset. With none it is whatever the branch
	// still holds, usually the last proposal, which landed and left the
	// branch behind; only a branch that never existed is created.
	oldBranchTip := ""
	if p.Review != nil {
		if last := lastPatchset(p.Review); last != nil {
			oldBranchTip = last.TipSHA
		}
	} else {
		cur, err := refs.ReadTip(ctx, bare, "refs/heads/"+req.Branch)
		if err != nil && !errors.Is(err, refs.ErrNoSuchRef) {
			return gitserver.ProposalResult{}, fmt.Errorf("proposal: read branch tip: %w", err)
		}
		oldBranchTip = cur
	}

	paths := make([]string, 0, len(req.Files))
	for path := range req.Files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	changes := make([]fileChange, len(paths))
	for i, path := range paths {
		body := req.Files[path]
		changes[i] = fileChange{path: path, body: body, delete: body == nil}
	}
	blobs := make([]string, len(changes))
	same := true
	for i, c := range changes {
		cur, exists, err := blobAt(ctx, bare, sourceRev, c.path)
		if err != nil {
			return gitserver.ProposalResult{}, err
		}
		if c.delete {
			same = same && !exists
			continue
		}
		if blobs[i], err = refs.HashObject(ctx, bare, c.body); err != nil {
			return gitserver.ProposalResult{}, err
		}
		same = same && exists && cur == blobs[i]
	}
	if same {
		return gitserver.ProposalResult{}, gitserver.ErrNoChange
	}
	// The tree is always built on the CURRENT base tip, so updating a pending
	// proposal automatically re-parents it onto a moved default branch.
	treeSHA, err := writeTreeWithChanges(ctx, bare, baseTip, changes, blobs, nil)
	if err != nil {
		return gitserver.ProposalResult{}, err
	}
	commitSHA, err := landing.CommitTreeMessageWithOptions(ctx, bare, treeSHA, baseTip, req.Message, gitcmd.CommitOptions{})
	if err != nil {
		return gitserver.ProposalResult{}, err
	}
	if err := refs.UpdateRef(ctx, bare, "refs/heads/"+req.Branch, commitSHA, oldBranchTip); err != nil {
		return gitserver.ProposalResult{}, fmt.Errorf("proposal: update branch ref: %w", err)
	}

	res := gitserver.ProposalResult{
		Created: p.Review == nil,
		Move:    gitserver.BranchMove{Branch: req.Branch, Old: oldBranchTip, New: commitSHA},
	}
	if p.Review != nil {
		res.ReviewID = p.Review.ReviewID
		title := ""
		if req.Retitle {
			title = firstLine(req.Message)
		}
		if err := appendProposalPatchset(ctx, bare, h, p.Review, commitSHA, baseTip, title, author); err != nil {
			return gitserver.ProposalResult{}, err
		}
	} else {
		id, err := createProposalReview(ctx, bare, h, req.Repo.String(), req.Branch, req.BaseBranch, commitSHA, baseTip, firstLine(req.Message), author)
		if err != nil {
			return gitserver.ProposalResult{}, err
		}
		res.ReviewID = id
	}

	if err := writeProposalManifest(ctx, h, bare, req.Branch, res.ReviewID, commitSHA); err != nil {
		return gitserver.ProposalResult{}, err
	}
	return res, nil
}

func createProposalReview(ctx context.Context, bare string, h *store.Handle, repoQual, branch, baseBranch, commitSHA, baseTip, title, author string) (string, error) {
	num, err := store.AllocateReviewID(ctx, h)
	if err != nil {
		return "", fmt.Errorf("proposal: allocate review id: %w", err)
	}
	reviewID := fmt.Sprintf("R%d", num)
	ps, err := buildProposalPatchset(ctx, bare, h, reviewID, 1, store.PatchsetKindInitial, commitSHA, baseTip, "", author)
	if err != nil {
		return "", err
	}
	rev := &store.Review{
		ReviewID:         reviewID,
		Repo:             repoQual,
		BranchName:       branch,
		BaseBranch:       baseBranch,
		PositionInStack:  1,
		AuthorULID:       author,
		Title:            title,
		Status:           store.StatusOpen,
		CreatedAt:        nowRFC3339(),
		DefaultMergeKind: store.MergeKindSquash,
		Origin:           proposalOrigin,
		Patchsets:        []store.Patchset{ps},
	}
	if _, err := store.SaveReview(ctx, h, rev, ""); err != nil {
		return "", fmt.Errorf("proposal: save review: %w", err)
	}
	if err := store.WritePatchsetPin(ctx, bare, reviewID, 1, commitSHA); err != nil {
		return "", fmt.Errorf("proposal: write patchset pin: %w", err)
	}
	return reviewID, nil
}

// appendProposalPatchset adds a force-push patchset, pushed by pusher, to
// the pending review, withdrawing its LGTMs, and, when title is not empty,
// retitles it.
func appendProposalPatchset(ctx context.Context, bare string, h *store.Handle, pending *store.Review, commitSHA, baseTip, title, pusher string) error {
	last := lastPatchset(pending)
	num := 1
	oldTip := ""
	if last != nil {
		num = last.Num + 1
		oldTip = last.TipSHA
	}
	ps, err := buildProposalPatchset(ctx, bare, h, pending.ReviewID, num, store.PatchsetKindForcePush, commitSHA, baseTip, oldTip, pusher)
	if err != nil {
		return err
	}
	if err := socket.AppendServerPatchset(ctx, h, pending.ReviewID, ps); err != nil {
		return fmt.Errorf("proposal: append patchset: %w", err)
	}
	if title != "" && title != pending.Title {
		if err := store.Mutate(ctx, h, pending.ReviewID, func(r *store.Review) error {
			r.Title = title
			return nil
		}); err != nil {
			return fmt.Errorf("proposal: retitle: %w", err)
		}
	}
	if err := store.WritePatchsetPin(ctx, bare, pending.ReviewID, num, commitSHA); err != nil {
		return fmt.Errorf("proposal: write patchset pin: %w", err)
	}
	return nil
}

func buildProposalPatchset(ctx context.Context, bare string, h *store.Handle, reviewID string, num int, kind, tipSHA, baseSHA, oldTip, pusher string) (store.Patchset, error) {
	tipTree, err := treeOf(ctx, bare, tipSHA)
	if err != nil {
		return store.Patchset{}, err
	}
	baseTree, err := treeOf(ctx, bare, baseSHA)
	if err != nil {
		return store.Patchset{}, err
	}
	pid, err := store.AllocatePushID(ctx, h)
	if err != nil {
		return store.Patchset{}, fmt.Errorf("proposal: allocate push id: %w", err)
	}
	ps := store.Patchset{
		Num:          num,
		Kind:         kind,
		TipSHA:       tipSHA,
		TipTreeSHA:   tipTree,
		BaseSHA:      baseSHA,
		BaseTreeSHA:  baseTree,
		CommitSHAs:   []string{tipSHA},
		OldTipSHA:    oldTip,
		BranchPushID: fmt.Sprintf("P%d", pid),
		CreatedAt:    nowRFC3339(),
		PushedByULID: pusher,
	}
	if num > 1 {
		ps.Predecessor = fmt.Sprintf("%s/%d", reviewID, num-1)
	}
	return ps, nil
}

func writeProposalManifest(ctx context.Context, h *store.Handle, bare, branch, reviewID, tipSHA string) error {
	man := &manifest.Manifest{
		Branch:    branch,
		BranchTip: tipSHA,
		Reviews:   []manifest.ManifestRow{{ReviewID: reviewID, TipSHA: tipSHA}},
	}
	body, err := manifest.MarshalBlob(man)
	if err != nil {
		return fmt.Errorf("proposal: marshal manifest: %w", err)
	}
	blobSHA, err := refs.HashObject(ctx, bare, body)
	if err != nil {
		return err
	}
	if err := socket.ForceRewriteManifestRef(ctx, h, bare, branch, blobSHA); err != nil {
		return fmt.Errorf("proposal: update manifest ref: %w", err)
	}
	return nil
}

// writeTreeWithChanges returns the SHA of a tree equal to baseCommit's tree
// with each change applied: changes[i].path set to blobs[i] with its mode,
// or removed when the change is a delete (blobs[i] is then unused). A
// throwaway index keeps the bare repo's real state untouched. objEnv, when
// set, points git at an object quarantine (CommitFiles); settings
// proposals pass nil. Both build their trees here.
func writeTreeWithChanges(ctx context.Context, bare, baseCommit string, changes []fileChange, blobs []string, objEnv []string) (string, error) {
	dir, err := os.MkdirTemp("", "gitstack-commit-idx-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	env := append([]string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}, objEnv...)
	run := func(stdin string, args ...string) (string, error) {
		cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Env: env}, args...)
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("%s: %w\n%s", args[0], err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := run("", "read-tree", baseCommit+"^{tree}"); err != nil {
		return "", err
	}
	// --index-info rather than --cacheinfo/--force-remove: it takes every
	// change in one process, and mode 0 removes a path without the work
	// tree a bare repo lacks.
	var info strings.Builder
	for i, c := range changes {
		if c.delete {
			info.WriteString("0 " + zeroSHA + "\t" + c.path + "\n")
		} else {
			mode := c.mode
			if mode == "" {
				mode = "100644"
			}
			info.WriteString(mode + " " + blobs[i] + "\t" + c.path + "\n")
		}
	}
	if _, err := run(info.String(), "update-index", "--index-info"); err != nil {
		return "", err
	}
	return run("", "write-tree")
}

// zeroSHA is the null object id --index-info reads as "remove this path".
const zeroSHA = "0000000000000000000000000000000000000000"

// blobAt resolves the blob SHA of path at rev; exists is false when rev
// has no such path.
func blobAt(ctx context.Context, bare, rev, path string) (sha string, exists bool, err error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "ls-tree", "-z", rev, "--", path)
	out, err := cmd.Output()
	if err != nil {
		return "", false, fmt.Errorf("ls-tree %s %s: %w", rev, path, err)
	}
	// "<mode> <type> <sha>\t<path>\x00"; empty when the path is absent.
	line := strings.TrimSuffix(string(out), "\x00")
	meta, _, ok := strings.Cut(line, "\t")
	if !ok {
		return "", false, nil
	}
	fields := strings.Fields(meta)
	if len(fields) != 3 || fields[1] != "blob" {
		return "", false, nil
	}
	return fields[2], true, nil
}

// readObject returns the raw content of spec (any cat-file -p'able object).
func readObject(ctx context.Context, bare, spec string) ([]byte, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "-p", spec)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("cat-file %s: %w", spec, err)
	}
	return out, nil
}

// treeOf resolves rev's tree SHA.
func treeOf(ctx context.Context, bare, rev string) (string, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "rev-parse", rev+"^{tree}")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("rev-parse %s^{tree}: %w", rev, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func firstLine(msg string) string {
	line, _, _ := strings.Cut(msg, "\n")
	return line
}

func lastPatchset(r *store.Review) *store.Patchset {
	if r == nil || len(r.Patchsets) == 0 {
		return nil
	}
	return &r.Patchsets[len(r.Patchsets)-1]
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }
