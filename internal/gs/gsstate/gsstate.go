// Package gsstate owns .git/gs-state.json: the persistent record of an
// in-flight gs operation (edit / amend rebase paused on conflict / sync rebase
// paused on conflict). The path is resolved via `git rev-parse --git-dir` so
// worktrees and submodules behave correctly.
package gsstate

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type Kind string

const (
	KindEdit             Kind = "edit"
	KindRebaseInProgress Kind = "rebase-in-progress"
)

// OperationKind enumerates the commit-op flavor an interrupted rebase came
// from (see internal/gs/commitop). One of "commit_insert" or "amend_replace".
type OperationKind string

const (
	OpCommitInsert OperationKind = "commit_insert"
	OpAmendReplace OperationKind = "amend_replace"
	// OpSyncRestack marks a paused `gs sync` rebase of the whole stack onto a
	// moved base. Resume/unwind is `gs sync --continue` / `gs sync --abort`.
	OpSyncRestack OperationKind = "sync_restack"
	// OpRevert marks a paused `gs revert`: a sequence of `git revert`s
	// carving forward-revert reviews stopped on a conflict. Resume/unwind is
	// `gs revert --continue` / `gs revert --abort`.
	OpRevert OperationKind = "revert"
	// OpPick marks a `gs pick` paused before it could record a commit: the
	// apply stopped on a conflict, or a hook refused the commit. Resume /
	// unwind is `gs pick --continue` / `gs pick --abort`. A pick paused in
	// the restack above a mid-stack insert keeps commitop's OpCommitInsert
	// state and carries the pick in State.Pick.
	OpPick OperationKind = "pick"
)

// PickedCommit is one recorded pick: From is the commit picked, SHA the
// commit it became on the stack.
type PickedCommit struct {
	From string `json:"from"`
	SHA  string `json:"sha"`
}

// PickSnapshot is the resumable state of a `gs pick`: the commits still to
// apply, and where the branch, HEAD and manifest stood before the first one,
// so --abort can put everything back.
type PickSnapshot struct {
	// Commits are the commits to pick, in order.
	Commits []string `json:"commits"`
	// Done counts the commits recorded (or skipped as already present);
	// Commits[Done] is the one paused, if any.
	Done int `json:"done"`
	// Applied reports that Commits[Done] is applied to the index and
	// working tree, so --continue records it rather than applying it again.
	Applied bool `json:"applied,omitempty"`
	// Picked holds each recorded pick and the commit it became, in order.
	Picked []PickedCommit `json:"picked,omitempty"`
	// Skipped holds the picks whose change was already present.
	Skipped []string `json:"skipped,omitempty"`
	// RecordOrigin is -x: append "(cherry picked from commit <sha>)".
	RecordOrigin bool `json:"record_origin,omitempty"`
	// NoVerify is --no-verify: skip the pre-commit and commit-msg hooks.
	NoVerify bool `json:"no_verify,omitempty"`

	Branch        string            `json:"branch"`
	OrigBranchTip string            `json:"orig_branch_tip"`
	OrigHead      string            `json:"orig_head"`
	OrigAttached  bool              `json:"orig_attached"`
	Manifest      *ManifestSnapshot `json:"manifest_snapshot,omitempty"`
}

// RevertTarget is one landed review being reverted, in application order
// (top-most landed first).
type RevertTarget struct {
	ReviewID  string `json:"review_id"`
	Title     string `json:"title"`
	MergeKind string `json:"merge_kind"` // "squash" | "merge" | "rebase"
	LandedSHA string `json:"landed_sha"` // the review's landed commit on the base branch
	// LandedBaseSHA is, for a rebase land, the commit its landed commits
	// sit on; the revert undoes LandedBaseSHA..LandedSHA as one commit.
	LandedBaseSHA string `json:"landed_base_sha,omitempty"`
}

// RevertSnapshot is the resumable state of a paused `gs revert`: enough to
// finish the remaining reverts and carve reviews, or to unwind the operation
// back to where it started.
type RevertSnapshot struct {
	RepoName         string         `json:"repo_name"`
	RevertBranch     string         `json:"revert_branch"`
	OriginalBranch   string         `json:"original_branch"`
	OriginalTip      string         `json:"original_tip"`
	OriginalAttached bool           `json:"original_attached"`
	Targets          []RevertTarget `json:"targets"`
	// Done counts targets already reverted into commits; it also indexes the
	// target currently paused on a conflict (Targets[Done]) until Continue
	// finishes it.
	Done int `json:"done"`
	// CommitSHAs holds the revert commit for each completed target, in creation
	// (bottom-up) order; carved into reviews once every target is reverted.
	CommitSHAs []string `json:"commit_shas"`
}

// ManifestSnapshot is a deep copy of the manifest taken at the start of a
// commit / amend so Abort can restore the prior client-side state.
type ManifestSnapshot struct {
	Body []byte `json:"body"`
}

type State struct {
	Kind            Kind   `json:"kind"`
	ChangeID        string `json:"change_id,omitempty"`
	OriginalBranch  string `json:"original_branch,omitempty"`
	OriginalTip     string `json:"original_tip,omitempty"`
	EditedSHABefore string `json:"edited_sha_before,omitempty"`
	NewAmendSHA     string `json:"new_amend_sha,omitempty"`
	From            string `json:"from,omitempty"`
	// Review-centric extensions (T15 / T16).
	Operation OperationKind     `json:"operation,omitempty"`
	NewSHA    string            `json:"new_sha,omitempty"`
	Manifest  *ManifestSnapshot `json:"manifest_snapshot,omitempty"`
	// Fields persisted so commitop.Continue can replay the manifest update
	// that runOp would have performed had the rebase not stopped on conflict.
	ReviewID    string `json:"review_id,omitempty"`
	BranchName  string `json:"branch_name,omitempty"`
	WasAttached bool   `json:"was_attached,omitempty"`
	// CommitsAbove maps review_id → number of commits between that review's
	// tip and the branch tip at the time the operation started. Used after a
	// rebase (inline or via --continue) to remap each review's TipSHA in the
	// local manifest, including intermediates whose commits were rewritten.
	CommitsAbove map[string]int `json:"commits_above,omitempty"`
	// The restack's shape, so Continue can check the rebase kept every
	// commit before it trusts the positional remap, and Abort can put the
	// branch back once git's own rebase state is gone: Onto is the commit
	// the rebase replays onto, Replayed how many commits it replays,
	// OrigBranchTip the branch ref and OrigHead HEAD before the operation.
	Onto          string `json:"onto,omitempty"`
	Replayed      int    `json:"replayed,omitempty"`
	OrigBranchTip string `json:"orig_branch_tip,omitempty"`
	OrigHead      string `json:"orig_head,omitempty"`
	// Resolves carries the --resolves thread ids of an interrupted commit /
	// amend. runOp appends them to the pending-resolves sidecar only after a
	// clean rebase, so on conflict they live here until commitop.Continue
	// appends them; Abort discards them with the rest of the operation.
	Resolves []string `json:"resolves,omitempty"`
	// Revert is set when Operation == OpRevert: the resumable state of a paused
	// `gs revert`.
	Revert *RevertSnapshot `json:"revert,omitempty"`
	// Pick is set while a `gs pick` is paused, whichever step paused it.
	Pick *PickSnapshot `json:"pick,omitempty"`
}

// PausedBranch returns the branch the paused operation is working on, ""
// when the state records none. A rebase paused on a conflict detaches HEAD,
// so this is where gs status learns the branch.
func (s *State) PausedBranch() string {
	switch {
	case s == nil:
		return ""
	case s.Pick != nil && s.Pick.Branch != "":
		return s.Pick.Branch
	case s.Revert != nil && s.Revert.RevertBranch != "":
		return s.Revert.RevertBranch
	}
	return s.BranchName
}

func ResolveGitDir(cwd string) (string, error) {
	cmd := exec.Command("git", "-C", cwd, "rev-parse", "--git-dir")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	gd := strings.TrimSpace(string(out))
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(cwd, gd)
	}
	return gd, nil
}

func filePath(cwd string) (string, error) {
	gd, err := ResolveGitDir(cwd)
	if err != nil {
		return "", err
	}
	return filepath.Join(gd, "gs-state.json"), nil
}

func Read(cwd string) (*State, error) {
	p, err := filePath(cwd)
	if err != nil {
		return nil, err
	}
	body, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(body, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func Write(cwd string, s *State) error {
	p, err := filePath(cwd)
	if err != nil {
		return err
	}
	body, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, body, 0o644)
}

func Delete(cwd string) error {
	p, err := filePath(cwd)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RebaseInProgress checks both rebase-merge/ and rebase-apply/ since different
// rebase strategies use different paths.
func RebaseInProgress(cwd string) bool {
	gd, err := ResolveGitDir(cwd)
	if err != nil {
		return false
	}
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if fi, err := os.Stat(filepath.Join(gd, d)); err == nil && fi.IsDir() {
			return true
		}
	}
	return false
}

// RevertInProgress reports whether git is mid-revert: a single `git revert`
// paused on a conflict leaves REVERT_HEAD; a multi-commit revert uses the
// sequencer/ directory. Either means the working tree still has an unfinished
// revert to resolve.
func RevertInProgress(cwd string) bool {
	gd, err := ResolveGitDir(cwd)
	if err != nil {
		return false
	}
	if fi, err := os.Stat(filepath.Join(gd, "REVERT_HEAD")); err == nil && !fi.IsDir() {
		return true
	}
	if fi, err := os.Stat(filepath.Join(gd, "sequencer")); err == nil && fi.IsDir() {
		return true
	}
	return false
}

// BisectStart reports whether a `git bisect` is in progress (BISECT_START
// in the git dir) and what it started from: the branch name, or the commit
// when it started detached. A bisect detaches HEAD at commits it picks, so
// gs write verbs refuse until `gs bisect reset` returns to that start.
func BisectStart(cwd string) (start string, ok bool) {
	gd, err := ResolveGitDir(cwd)
	if err != nil {
		return "", false
	}
	body, err := os.ReadFile(filepath.Join(gd, "BISECT_START"))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(body)), true
}
