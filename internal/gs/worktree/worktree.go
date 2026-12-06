// Package worktree implements `gs worktree` — linked-worktree management
// with gs-aware branch safety. `git worktree add -b` creates branches
// outside gs and `git worktree remove` reasons about safety with ancestry
// checks that squash-landing defeats; these verbs keep both inside the gs
// model: add creates the branch with the same semantics as `gs switch -c`,
// and remove decides "safe" from gitstack review state (content-based
// merge-tree check + the server's review status via cleanup), never from
// `git branch --merged`.
package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/cleanup"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

type AddOptions struct {
	Workdir string
	Branch  string
	// Base is an explicit start point for a new branch. Empty means the
	// fetched remote trunk, or local trunk when no origin is configured.
	Base string
	// Path is the worktree location. Empty means
	// <primary-checkout>/.worktrees/<branch> (added to the repo's
	// machine-local info/exclude automatically).
	Path string
	Out  io.Writer
}

type RemoveOptions struct {
	Workdir string
	// Target is a branch name or a worktree path.
	Target     string
	Force      bool
	KeepRemote bool
	Repo       string
	Config     *config.Config
	Remote     string
	Out        io.Writer
}

type cleanupFunc func(context.Context, cleanup.Options) error

// Add creates a new branch from the fetched remote trunk (or an explicit
// base), or checks out an existing branch, and adds a linked worktree for it.
func Add(ctx context.Context, opts AddOptions) error {
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	if opts.Branch == "" {
		return fmt.Errorf("usage: gs worktree add <branch> [--path <dir>] [--base <ref>]")
	}
	existing := branchExists(ctx, opts.Workdir, opts.Branch)
	if existing && opts.Base != "" {
		return fmt.Errorf("branch %s already exists; --base is only valid when creating a new branch", opts.Branch)
	}
	base := ""
	baseOID := ""
	if !existing {
		if !validBranch(ctx, opts.Workdir, opts.Branch) {
			return fmt.Errorf("invalid branch name %q", opts.Branch)
		}
		var err error
		base, err = addBase(ctx, opts.Workdir, opts.Base)
		if err != nil {
			return err
		}
		baseOID, err = resolveCommit(ctx, opts.Workdir, base)
		if err != nil {
			return err
		}
	}
	entries, err := worktrees(ctx, opts.Workdir)
	if err != nil {
		return err
	}
	primary := entries[0].Path
	path := opts.Path
	if path == "" {
		path = filepath.Join(primary, ".worktrees", opts.Branch)
	} else if !filepath.IsAbs(path) {
		path = filepath.Join(opts.Workdir, path)
	}
	// A destination in the primary checkout must not pass through a
	// symlink: a repo can commit .worktrees (or a folder in it) as one, and
	// the worktree would land wherever it points.
	rel, inPrimary := relToPrimary(path, primary)
	if inPrimary {
		if link := symlinkOnPath(primary, filepath.Join(primary, rel)); link != "" {
			return fmt.Errorf("refusing worktree destination %s: %s is a symlink", path, link)
		}
	}
	// Refuse a preexisting destination up front: neither the existing-branch
	// nor the new-branch path below may delete something they didn't create.
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("worktree destination %s already exists", path)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if inPrimary {
		if err := manifest.EnsureExcluded(primary, "/.worktrees/"); err != nil {
			return err
		}
	}

	if existing {
		if cout, err := exec.CommandContext(ctx, "git", "-C", opts.Workdir, "worktree", "add", path, opts.Branch).CombinedOutput(); err != nil {
			return fmt.Errorf("git worktree add: %w\n%s", err, strings.TrimSpace(string(cout)))
		}
		_, _ = fmt.Fprintf(out, "created worktree %s on existing branch %s\nnext: cd %s\n", path, opts.Branch, path)
		return nil
	}

	if err := addNewBranchWorktree(ctx, opts.Workdir, path, opts.Branch, baseOID); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "created worktree %s on new branch %s from %s\n", path, opts.Branch, base)
	// A --base that names a branch other than trunk makes that branch the
	// new stack's base: its first review lands into it, not into trunk. Any
	// other start point leaves the stack on trunk, and drops a stale entry a
	// deleted branch of the same name may have left.
	stackBase := baseBranchName(ctx, opts.Workdir, opts.Base)
	if stackBase == trunk.DefaultBranch(ctx, opts.Workdir, "origin") {
		stackBase = ""
	}
	if stackBase != "" {
		if err := stackbase.SetPending(opts.Workdir, opts.Branch, stackBase); err != nil {
			return fmt.Errorf("record the stack base for %s: %w", opts.Branch, err)
		}
		_, _ = fmt.Fprintf(out, "reviews on %s will land into %s (change it with --base on the first gs review create)\n", opts.Branch, stackBase)
	} else if err := stackbase.ClearPending(opts.Workdir, opts.Branch); err != nil {
		_, _ = fmt.Fprintf(out, "warning: could not clear a stale stack base for %s: %s\n", opts.Branch, render.Safe(err.Error()))
	}
	_, _ = fmt.Fprintf(out, "next: cd %s\n", path)
	return nil
}

// baseBranchName returns the branch an explicit --base names: a local branch
// (<b> or refs/heads/<b>) or a remote-tracking one (origin/<b> or
// refs/remotes/origin/<b>). A commit id, HEAD (or origin/HEAD), or any other
// revision names no branch and returns "".
func baseBranchName(ctx context.Context, wd, ref string) string {
	if ref == "" || ref == "HEAD" {
		return ""
	}
	name := ref
	for _, prefix := range []string{"refs/heads/", "refs/remotes/origin/", "origin/"} {
		if rest, ok := strings.CutPrefix(ref, prefix); ok {
			name = rest
			break
		}
	}
	if name == "HEAD" || !manifest.ValidBranchName(name) {
		return ""
	}
	if branchExists(ctx, wd, name) || trunk.RefExists(ctx, wd, "refs/remotes/origin/"+name) {
		return name
	}
	return ""
}

// zeroOID is git's all-zero object id, used with `update-ref` to assert "this
// ref must not already exist" (the compare-and-swap old-value).
const zeroOID = "0000000000000000000000000000000000000000"

// addNewBranchWorktree creates path as a worktree on a brand new branch
// without ever exposing a half-made branch to the rest of the repo.
//
// `git worktree add -b <branch>` writes refs/heads/<branch> before checkout
// runs, so a checkout or smudge-filter failure can leave an orphan branch
// behind even though the command itself reports failure (issue #205; the
// destination path may or may not remain too, depending on git version and
// failure mode). Instead this creates the worktree detached at baseOID
// first — a checkout failure here can never touch any branch ref — then
// reserves the branch name on the new worktree's HEAD and only then creates
// refs/heads/<branch> atomically with `update-ref`'s compare-and-swap
// (oldOID=zero), so a concurrent direct creator of the same branch can never
// be clobbered. If that CAS loses the race (or any earlier step fails), the
// worktree this invocation created is torn back down and the branch is left
// exactly as whoever else is responsible for it left it.
//
// Ownership of path itself is established the same way: the caller's own
// os.Lstat check happens well before this runs (it can involve a network
// fetch to resolve baseOID in between), so two concurrent invocations
// targeting the same destination -- the same default path from a shared
// branch name, or two invocations passed the same explicit --path -- can
// both pass that check before either creates anything. `os.Mkdir` is an
// OS-guaranteed atomic exclusive create, so whichever invocation's Mkdir
// succeeds is path's sole owner from that point on; only its own failures
// are ever safe to clean up. A losing invocation's Mkdir fails with
// os.ErrExist and must return without touching path at all, since it may
// belong to the invocation that won -- calling bestEffortRemoveWorktree on
// a path we do not own would delete a concurrent creator's worktree.
func addNewBranchWorktree(ctx context.Context, wd, path, branch, baseOID string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("worktree destination %s already exists", path)
		}
		return fmt.Errorf("create %s: %w", path, err)
	}

	// From here path is exclusively ours: no other invocation's Mkdir could
	// have succeeded against it, so every failure below is safe to clean up.
	if cout, err := exec.CommandContext(ctx, "git", "-C", wd, "worktree", "add", "--detach", path, baseOID).CombinedOutput(); err != nil {
		addErr := fmt.Errorf("git worktree add: %w\n%s", err, strings.TrimSpace(string(cout)))
		return errors.Join(addErr, bestEffortRemoveWorktree(ctx, wd, path))
	}

	// From here the worktree at path is owned by this invocation: no branch
	// exists yet, so any failure below only ever has a worktree to clean up.
	ref := "refs/heads/" + branch
	if cout, err := exec.CommandContext(ctx, "git", "-C", path, "symbolic-ref", "HEAD", ref).CombinedOutput(); err != nil {
		symErr := fmt.Errorf("git symbolic-ref HEAD: %w\n%s", err, strings.TrimSpace(string(cout)))
		return errors.Join(symErr, bestEffortRemoveWorktree(ctx, wd, path))
	}

	cout, err := exec.CommandContext(ctx, "git", "-C", path, "update-ref", ref, baseOID, zeroOID).CombinedOutput()
	if err == nil {
		return nil
	}
	casErr := fmt.Errorf("git update-ref %s: %w\n%s", ref, err, strings.TrimSpace(string(cout)))
	var restoreErr error
	if rcout, rerr := exec.CommandContext(ctx, "git", "-C", path, "update-ref", "--no-deref", "HEAD", baseOID).CombinedOutput(); rerr != nil {
		restoreErr = fmt.Errorf("restore detached HEAD: %w\n%s", rerr, strings.TrimSpace(string(rcout)))
	}
	return errors.Join(casErr, restoreErr, bestEffortRemoveWorktree(ctx, wd, path))
}

// bestEffortRemoveWorktree removes path as a linked worktree of wd. It
// tolerates a path git already cleaned up itself on a failed `worktree add`
// (version- and failure-mode dependent, per issue #205) and a path that
// git's own administrative state never got far enough to register: it falls
// back to `worktree prune` plus a direct removal so nothing is left on disk
// or in `git worktree list` either way.
func bestEffortRemoveWorktree(ctx context.Context, wd, path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	if cout, err := exec.CommandContext(ctx, "git", "-C", wd, "worktree", "remove", "--force", path).CombinedOutput(); err != nil {
		_, _ = exec.CommandContext(ctx, "git", "-C", wd, "worktree", "prune").CombinedOutput()
		if rmErr := os.RemoveAll(path); rmErr != nil {
			return fmt.Errorf("cleanup partial worktree %s: %w\n%s (and: %v)", path, err, strings.TrimSpace(string(cout)), rmErr)
		}
	}
	return nil
}

// resolveCommit resolves ref to a commit OID in wd, so the detached
// worktree-add step and the atomic branch creation that follows it both
// pin the same object even if ref itself moves in between.
func resolveCommit(ctx context.Context, wd, ref string) (string, error) {
	out, err := gitOutput(ctx, wd, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", ref, err)
	}
	return out, nil
}

// addBase resolves and validates the start point before Add creates either a
// path or branch. Explicit bases are local git revisions by design. The
// default is stricter: when origin exists its trunk must fetch successfully,
// so a network failure cannot silently create a branch from a stale local ref.
func addBase(ctx context.Context, wd, explicit string) (string, error) {
	if explicit != "" {
		if !trunk.RefExists(ctx, wd, explicit) {
			return "", fmt.Errorf("invalid --base %q: ref does not resolve to a commit", explicit)
		}
		return explicit, nil
	}

	const remote = "origin"
	remoteConfigured := exec.CommandContext(ctx, "git", "-C", wd, "remote", "get-url", remote).Run() == nil
	if remoteConfigured {
		base, err := discoverOriginDefault(ctx, wd)
		if err != nil {
			return "", err
		}
		if err := trunk.Fetch(ctx, wd, remote, base); err != nil {
			return "", originDefaultError(fmt.Errorf("fetch %s/%s before creating worktree: %w", remote, base, err))
		}
		remoteRef := "refs/remotes/" + remote + "/" + base
		if !trunk.RefExists(ctx, wd, remoteRef) {
			return "", originDefaultError(fmt.Errorf("fetched %s/%s but %s does not resolve to a commit", remote, base, remoteRef))
		}
		return remoteRef, nil
	}

	base := trunk.DefaultBranch(ctx, wd, remote)
	localRef := "refs/heads/" + base
	if !trunk.RefExists(ctx, wd, localRef) {
		return "", fmt.Errorf("cannot choose a worktree base: no %s remote and local branch %s does not exist; pass --base <ref>", remote, base)
	}
	return localRef, nil
}

func discoverOriginDefault(ctx context.Context, wd string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "ls-remote", "--symref", "origin", "HEAD").CombinedOutput()
	if err != nil {
		return "", originDefaultError(fmt.Errorf("git ls-remote: %w: %s", err, strings.TrimSpace(string(out))))
	}
	branch, err := parseRemoteDefault(string(out))
	if err != nil {
		return "", originDefaultError(err)
	}
	if !validBranch(ctx, wd, branch) {
		return "", originDefaultError(fmt.Errorf("remote default branch %q is invalid", branch))
	}
	return branch, nil
}

func validBranch(ctx context.Context, wd, branch string) bool {
	return exec.CommandContext(ctx, "git", "-C", wd, "check-ref-format", "--branch", branch).Run() == nil
}

func parseRemoteDefault(raw string) (string, error) {
	var branch string
	for line := range strings.Lines(raw) {
		line = strings.TrimSuffix(line, "\n")
		if !strings.HasPrefix(line, "ref:") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 2 || parts[1] != "HEAD" || !strings.HasPrefix(parts[0], "ref: ") {
			return "", fmt.Errorf("malformed origin HEAD symref record")
		}
		target := strings.TrimPrefix(parts[0], "ref: ")
		name, ok := strings.CutPrefix(target, "refs/heads/")
		if !ok || name == "" {
			return "", fmt.Errorf("origin HEAD symref target %q is not a branch", target)
		}
		if branch != "" {
			return "", fmt.Errorf("conflicting origin HEAD symref records")
		}
		branch = name
	}
	if branch == "" {
		return "", fmt.Errorf("origin did not advertise a HEAD symref")
	}
	return branch, nil
}

func originDefaultError(cause error) error {
	return fmt.Errorf("unable to discover origin default: %w; use --base <ref>", cause)
}

// Remove removes the worktree for a branch (or at a path) and, when the
// branch's content is fully landed, deletes the branch too — composing with
// `gs cleanup <branch>` so the remote branch is cleaned up under the same
// server-confirmed rules.
func Remove(ctx context.Context, opts RemoveOptions) error {
	return remove(ctx, opts, cleanup.Run)
}

func remove(ctx context.Context, opts RemoveOptions, runCleanup cleanupFunc) error {
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	remote := opts.Remote
	if remote == "" {
		remote = "origin"
	}
	if opts.Target == "" {
		return fmt.Errorf("usage: gs worktree remove <branch|path>")
	}
	entries, err := worktrees(ctx, opts.Workdir)
	if err != nil {
		return err
	}
	primary := entries[0].Path
	entry, ok := findWorktree(entries, opts.Target, opts.Workdir)
	if !ok {
		return fmt.Errorf("no worktree found for %q (see gs worktree list)", opts.Target)
	}
	if samePath(entry.Path, primary) {
		return fmt.Errorf("%s is the primary checkout, not a linked worktree; refusing to remove it", entry.Path)
	}
	if top, terr := gitOutput(ctx, opts.Workdir, "rev-parse", "--show-toplevel"); terr == nil && samePath(top, entry.Path) {
		return fmt.Errorf("cannot remove the worktree you are inside; run this from %s", primary)
	}

	if !opts.Force {
		if err := ensureCleanWorktree(ctx, entry.Path); err != nil {
			return fmt.Errorf("%w\nnext: gs worktree remove %s --force   (discards them)", err, opts.Target)
		}
	}

	branch := entry.Branch
	base := trunk.DefaultBranch(ctx, opts.Workdir, remote)

	// Landed-safety comes from content, not ancestry: a squash-landed branch
	// has different SHAs than the base, so `git branch --merged` (and git's
	// own worktree safety check) report false "would lose work" negatives.
	landed := true
	if branch != "" && branch != base {
		if err := trunk.Fetch(ctx, opts.Workdir, remote, base); err != nil {
			return fmt.Errorf("fetch %s/%s: %w", remote, base, err)
		}
		// Judge against the branch the stack landed into (a release branch
		// whose content trunk lacks), not the trunk cleanup returns to.
		contentBase := cleanup.ContentBase(ctx, opts.Config, opts.Repo, entry.Path, branch, base)
		if contentBase != base {
			if err := trunk.Fetch(ctx, opts.Workdir, remote, contentBase); err != nil {
				return fmt.Errorf("fetch %s/%s: %w", remote, contentBase, err)
			}
		}
		baseRef := "refs/remotes/" + remote + "/" + contentBase
		if !trunk.RefExists(ctx, opts.Workdir, baseRef) {
			baseRef = "refs/heads/" + contentBase
		}
		landed = trunk.StackChangesLanded(ctx, opts.Workdir, branch, baseRef, stackbase.ForkRefs(ctx, opts.Workdir, remote, branch)...)
		if !landed && !opts.Force {
			return fmt.Errorf("branch %s has commits whose content is not on %s; refusing to remove its worktree\nnext: gs worktree remove %s --force   (removes the worktree, keeps the branch)", branch, contentBase, opts.Target)
		}
	}

	// Our own checks passed; pass --force to git so its ancestry-based
	// safety check (and the untracked .gitstack/ sidecar) can't veto.
	if cout, err := exec.CommandContext(ctx, "git", "-C", opts.Workdir,
		"worktree", "remove", "--force", entry.Path).CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree remove: %w\n%s", err, strings.TrimSpace(string(cout)))
	}
	_, _ = fmt.Fprintf(out, "removed worktree %s\n", entry.Path)

	if branch == "" || branch == base {
		return nil
	}
	if !landed {
		_, _ = fmt.Fprintf(out, "kept branch %s (unlanded commits)\n", branch)
		return nil
	}
	if err := runCleanup(ctx, cleanup.Options{
		Workdir:    primary,
		Repo:       opts.Repo,
		Config:     opts.Config,
		Remote:     remote,
		Branch:     branch,
		KeepRemote: opts.KeepRemote,
		Out:        out,
	}); err != nil {
		return fmt.Errorf("worktree removed, but branch cleanup failed: %w\nnext: gs cleanup %s", err, branch)
	}
	return nil
}

// List is a passthrough to `git worktree list`.
func List(ctx context.Context, workdir string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "worktree", "list")
	cmd.Stdout = out
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

type wtEntry struct {
	Path   string
	Branch string // short name; "" when detached
}

// worktrees parses `git worktree list --porcelain`. The primary checkout is
// always the first entry.
func worktrees(ctx context.Context, wd string) ([]wtEntry, error) {
	raw, err := gitOutput(ctx, wd, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("git worktree list: %w", err)
	}
	var entries []wtEntry
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "worktree "); ok {
			entries = append(entries, wtEntry{Path: rest})
			continue
		}
		if rest, ok := strings.CutPrefix(line, "branch "); ok && len(entries) > 0 {
			entries[len(entries)-1].Branch = strings.TrimPrefix(rest, "refs/heads/")
		}
	}
	if len(entries) == 0 {
		return nil, errors.New("git worktree list returned no worktrees")
	}
	return entries, nil
}

// findWorktree matches target against the entries, first as a branch name,
// then as a path (relative paths resolve against wd).
func findWorktree(entries []wtEntry, target, wd string) (wtEntry, bool) {
	for _, e := range entries {
		if e.Branch != "" && e.Branch == target {
			return e, true
		}
	}
	p := target
	if !filepath.IsAbs(p) {
		p = filepath.Join(wd, p)
	}
	for _, e := range entries {
		if samePath(e.Path, p) {
			return e, true
		}
	}
	return wtEntry{}, false
}

// ensureCleanWorktree refuses when the worktree has uncommitted changes.
// gs bookkeeping is exempt (see manifest.HasUserChanges), matching cleanup's
// dirty check.
func ensureCleanWorktree(ctx context.Context, path string) error {
	dirty, err := manifest.HasUserChanges(ctx, path)
	if err != nil {
		return err
	}
	if dirty {
		return fmt.Errorf("worktree %s has uncommitted changes", path)
	}
	return nil
}

// symlinkOnPath returns the first existing folder between base and path
// (base itself excluded, path included) that is a symlink, or "" if there
// is none. path must be inside base.
func symlinkOnPath(base, path string) string {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return ""
	}
	cur := base
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			return ""
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return cur
		}
	}
	return ""
}

// relToPrimary returns path relative to primary when one of path's
// existing ancestors (or path itself) is the same folder as primary,
// however either is spelled: the cwd keeps a symlinked spelling (a
// symlinked home, /tmp on macOS) while git prints primary resolved. Each
// ancestor is matched with os.Stat, so a symlinked .worktrees resolves
// elsewhere and is not taken for primary; the caller then walks the
// remainder from primary with Lstat. The outermost match wins, so a
// .worktrees linked to primary itself stays in the remainder and the walk
// still finds it.
func relToPrimary(path, primary string) (string, bool) {
	pfi, err := os.Stat(primary)
	if err != nil {
		return "", false
	}
	match := ""
	for cur := path; ; {
		if fi, err := os.Stat(cur); err == nil && os.SameFile(fi, pfi) {
			match = cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	if match == "" {
		return "", false
	}
	rel, err := filepath.Rel(match, path)
	return rel, err == nil
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		ra = filepath.Clean(a)
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		rb = filepath.Clean(b)
	}
	return ra == rb
}

func branchExists(ctx context.Context, wd, branch string) bool {
	return exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
}

func gitOutput(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
