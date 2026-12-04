// Package stackbase answers which branch a stack lands into: its base. Most
// stacks land into the remote's default branch; a stack created with
// `--base <branch>` (or on a branch made by `gs worktree add --base
// <branch>`) lands into that branch instead, and every verb that rebases or
// measures the stack against its base asks here rather than assuming trunk.
//
// The order is: the manifest's base (the server keeps it with the stack),
// else the pending base `gs worktree add` recorded for a branch with no
// reviews yet, else the remote's default branch.
package stackbase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// pendingFile holds the pending bases, inside the repository's common git
// dir: like the auth profile pin, it is machine-local and shared by every
// worktree of the clone, so a base recorded by `gs worktree add` in the main
// checkout is seen from the new worktree.
const pendingFile = "gs-stack-bases.json"

// Resolve returns the base of the stack on branch, loading the branch's
// manifest from wd (a foreign or absent manifest counts as none).
func Resolve(ctx context.Context, wd, remote, branch string) string {
	m, err := manifest.LoadForBranch(wd, branch)
	if err != nil {
		m = nil
	}
	return ForManifest(ctx, wd, remote, branch, m)
}

// ForManifest is Resolve for a caller that already holds the manifest.
func ForManifest(ctx context.Context, wd, remote, branch string, m *manifest.Manifest) string {
	if b := Explicit(wd, branch, m); b != "" {
		return b
	}
	if remote == "" {
		remote = "origin"
	}
	return trunk.DefaultBranch(ctx, wd, remote)
}

// Explicit returns the base the stack names itself: the manifest's base,
// else (only while the stack has no review yet) the pending base for branch.
// "" means the stack follows the remote's default branch.
func Explicit(wd, branch string, m *manifest.Manifest) string {
	if m != nil && (m.Base != "" || len(m.Reviews) > 0) {
		return m.Base
	}
	return Pending(wd, branch)
}

// Pending returns the base recorded for branch by SetPending, or "".
func Pending(wd, branch string) string {
	p, err := pendingPath(wd)
	if err != nil {
		return ""
	}
	all, err := readPending(p)
	if err != nil {
		return ""
	}
	return all[branch]
}

// SetPending records base as the base of the stack branch will carry once
// its first review is created.
func SetPending(wd, branch, base string) error {
	if !manifest.ValidBranchName(branch) || !manifest.ValidBranchName(base) {
		return fmt.Errorf("invalid branch or base: %q -> %q", branch, base)
	}
	return updatePending(wd, func(all map[string]string) bool {
		if all[branch] == base {
			return false
		}
		all[branch] = base
		return true
	})
}

// ClearPending drops the pending base for branch: its first review carried
// the base into the manifest, which keeps it from then on, or the branch is
// gone (or new) and an entry for its name would be stale.
func ClearPending(wd, branch string) error {
	return updatePending(wd, func(all map[string]string) bool {
		if _, ok := all[branch]; !ok {
			return false
		}
		delete(all, branch)
		return true
	})
}

// ForkRefs returns the remote-tracking refs of the branches the stack on
// branch may be built on: origin/<trunk> and origin/<b> for each of bases
// (the stack's base, before and after a retarget). It skips empty names,
// duplicates, branch itself, and refs that do not resolve locally. Commits
// they reach are on the server already, so they are never the stack's own
// work at risk; see trunk.ForkPoint and trunk.StackChangesLanded.
func ForkRefs(ctx context.Context, wd, remote, branch string, bases ...string) []string {
	if remote == "" {
		remote = "origin"
	}
	var refs []string
	seen := map[string]bool{branch: true}
	for _, b := range append([]string{trunk.DefaultBranch(ctx, wd, remote)}, bases...) {
		if b == "" || seen[b] {
			continue
		}
		seen[b] = true
		if ref := "refs/remotes/" + remote + "/" + b; trunk.RefExists(ctx, wd, ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}

// CheckBuiltOn refuses base as the base of the stack at head when head is
// built on trunk past the point base forked from it: the merge-base with
// origin/<trunk> is a strict descendant of the merge-base with
// origin/<base>. Such a stack would carry trunk's newer commits into base.
// A ref that does not resolve skips the check (the server's guard still
// refuses those commits).
func CheckBuiltOn(ctx context.Context, wd, head, base, trunkBranch string) error {
	if base == trunkBranch {
		return nil
	}
	forkTrunk, err := gitLine(ctx, wd, "merge-base", head, "refs/remotes/origin/"+trunkBranch)
	if err != nil {
		return nil
	}
	forkBase, err := gitLine(ctx, wd, "merge-base", head, "refs/remotes/origin/"+base)
	if err != nil || forkTrunk == forkBase {
		return nil
	}
	if exec.CommandContext(ctx, "git", "-C", wd, "merge-base", "--is-ancestor", forkBase, forkTrunk).Run() != nil {
		return nil
	}
	return fmt.Errorf("this branch is built on %s, so its reviews would carry %s commits into %s; start the branch from %s with gs worktree add <branch> --base origin/%s",
		trunkBranch, trunkBranch, base, base, base)
}

func gitLine(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func pendingPath(wd string) (string, error) {
	out, err := exec.Command("git", "-C", wd, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		return "", fmt.Errorf("not inside a git repository: %w", err)
	}
	dir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(wd, dir)
	}
	return filepath.Join(dir, pendingFile), nil
}

// updatePending runs a read-modify-write of the pending file under its lock:
// every worktree of the clone shares the file, so two gs processes must not
// interleave. edit reports whether it changed anything.
func updatePending(wd string, edit func(map[string]string) bool) error {
	p, err := pendingPath(wd)
	if err != nil {
		return err
	}
	unlock, err := lockFile(p + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	all, err := readPending(p)
	if err != nil {
		return err
	}
	if !edit(all) {
		return nil
	}
	return writePending(p, all)
}

// Lock timing: a holder only does one small read and write, so a lock older
// than lockStale is left by a killed process and is taken over.
const (
	lockWait  = 2 * time.Second
	lockStale = 10 * time.Second
)

// lockFile takes an O_EXCL lockfile, waiting up to lockWait.
func lockFile(path string) (func(), error) {
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if fi, serr := os.Stat(path); serr == nil && time.Since(fi.ModTime()) > lockStale {
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s is locked by another gs process; retry, or remove it if no gs is running", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readPending(p string) (map[string]string, error) {
	body, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", pendingFile, err)
	}
	return out, nil
}

// writePending replaces the file through a uniquely named temp file and a
// rename, so a reader never sees a partial write.
func writePending(p string, all map[string]string) error {
	if len(all) == 0 {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	body, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), pendingFile+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op after the rename
	if _, err := tmp.Write(append(body, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}
