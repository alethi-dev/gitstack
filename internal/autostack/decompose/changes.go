// Package decompose is the spike-quality engine behind `gs autostack`: it
// turns a base..head diff into an ordered stack of commits and checks two
// invariants (every prefix builds; the union diff equals the original).
package decompose

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gs/commithooks"
)

// Status is the kind of change to a single file between base and head.
type Status string

const (
	Added    Status = "A"
	Modified Status = "M"
	Deleted  Status = "D"
)

// FileChange is one changed path between base and head.
type FileChange struct {
	Path   string
	Status Status
}

// gitRun runs `git -C dir args...` and returns trimmed combined output. Hooks
// are off: the commits it materializes are gs's, not ones the user authors.
func gitRun(ctx context.Context, dir string, args ...string) (string, error) {
	full := append(append([]string{"-C", dir}, commithooks.OffArgs()...), args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return strings.TrimSpace(string(out)), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// ChangedFiles returns the files changed between base and head, with renames
// decomposed into delete+add (--no-renames) so each path maps to exactly one
// add/modify/delete — which is what materialization needs. -z lists every
// path as it is, so materialization can hand it back to git.
func ChangedFiles(ctx context.Context, repoDir, base, head string) ([]FileChange, error) {
	full := append(append([]string{"-C", repoDir}, commithooks.OffArgs()...),
		"diff", "--no-renames", "--name-status", "-z", base, head)
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff --name-status %s %s: %w: %s", base, head, err, strings.TrimSpace(stderr.String()))
	}
	rows, err := gitcmd.ParseNameStatusZ(out)
	if err != nil {
		return nil, err
	}
	var changes []FileChange
	for _, r := range rows {
		st := Status(r.Status[:1])
		switch st {
		case Added, Modified, Deleted:
		default:
			return nil, fmt.Errorf("unexpected status %q for %q", r.Status, r.Path)
		}
		changes = append(changes, FileChange{Path: r.Path, Status: st})
	}
	return changes, nil
}

// FullDiff returns the unified diff between base and head (renames off, for
// consistency with ChangedFiles).
func FullDiff(ctx context.Context, repoDir, base, head string) (string, error) {
	return gitRun(ctx, repoDir, "diff", "--no-renames", base, head)
}
