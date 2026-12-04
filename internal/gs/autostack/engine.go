package autostack

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
)

type decomposed struct {
	cut     decompose.Cut
	changed []decompose.FileChange // changed files between base and head
	stack   *decompose.Stack
	unionOK bool
	cleanup func()
}

// decomposeBranch runs the engine over base..head: propose a cut, materialize
// it, and verify the invariants. buildCmd is the per-prefix build command
// (e.g. []string{"go","build","./..."}). The caller MUST call cleanup().
func decomposeBranch(ctx context.Context, wd, base, head, intent string, proposer decompose.Proposer, buildCmd []string) (*decomposed, error) {
	changed, err := decompose.ChangedFiles(ctx, wd, base, head)
	if err != nil {
		return nil, err
	}
	if len(changed) == 0 {
		return nil, fmt.Errorf("no changes between %s and %s", base, head)
	}
	diff, err := decompose.FullDiff(ctx, wd, base, head)
	if err != nil {
		return nil, err
	}
	cut, err := proposer.Propose(ctx, decompose.ProposeRequest{
		Intent: intent, Base: base, Head: head, Diff: diff, Changed: changed,
	})
	if err != nil {
		return nil, fmt.Errorf("propose cut: %w", err)
	}
	if err := cut.Validate(changed); err != nil {
		// Degrade: everything in one unit (worst-case valid stack).
		all := make([]string, len(changed))
		for i, fc := range changed {
			all[i] = fc.Path
		}
		cut = decompose.Cut{Units: []decompose.Unit{{Title: "all changes", Files: all}}}
	}
	stack, cleanup, err := decompose.Materialize(ctx, wd, base, head, changed, cut)
	if err != nil {
		return nil, err
	}
	tip := stack.Commits[len(stack.Commits)-1]
	unionOK, err := decompose.VerifyUnion(ctx, wd, tip, head)
	if err != nil {
		cleanup()
		return nil, err
	}
	if !unionOK {
		cleanup()
		return nil, fmt.Errorf("union diff != original: refusing to rewrite branch")
	}
	if _, err := decompose.CheckPrefixes(ctx, stack, cut, buildCmd); err != nil {
		cleanup()
		return nil, err
	}
	return &decomposed{cut: cut, changed: changed, stack: stack, unionOK: unionOK, cleanup: cleanup}, nil
}
