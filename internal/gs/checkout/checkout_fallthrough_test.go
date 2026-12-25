package checkout

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
)

// A stack-shaped ref (R<n>, r<n>, c<n>) that fails review resolution must
// error, not silently create a branch with that name.
func TestCheckoutStackShapedRefDoesNotCreateBranch(t *testing.T) {
	for _, ref := range []string{"R999", "r2", "c3"} {
		t.Run(ref, func(t *testing.T) {
			wd, _ := setupWorktree(t)
			_, err := CheckoutWithOptions(context.Background(), wd, ref, CheckoutOpts{})
			if err == nil {
				t.Fatalf("checkout %s with no resolvable review must error", ref)
			}
			if got := gitOutAllowErr(t, wd, "rev-parse", "--verify", "--quiet", "refs/heads/"+ref); got != "" {
				t.Fatalf("checkout %s created branch %s at %s", ref, ref, got)
			}
			if got := gittest.Git(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "main" {
				t.Fatalf("HEAD moved to %q; must stay on main", got)
			}
		})
	}
}

// The refusal names an existing branch when one shadows the stack-shaped
// name, so the user knows --branch switches rather than creates.
func TestCheckoutStackShapedRefNamesExistingBranch(t *testing.T) {
	wd, _ := setupWorktree(t)
	gittest.Git(t, wd, "checkout", "-q", "-b", "r2")
	gittest.Git(t, wd, "checkout", "-q", "main")
	_, err := CheckoutWithOptions(context.Background(), wd, "r2", CheckoutOpts{})
	if err == nil {
		t.Fatal("checkout r2 with no resolvable review must error even when branch r2 exists")
	}
	if !strings.Contains(err.Error(), `a branch named "r2" exists`) {
		t.Fatalf("error should name the existing branch; got %q", err)
	}
}

// A suffixed stack ref (R2~1) is not a valid branch name; the refusal must
// not suggest a dead-end 'gs checkout --branch R2~1'.
func TestCheckoutStackShapedSuffixedRefNoBranchHint(t *testing.T) {
	wd, _ := setupWorktree(t)
	_, err := CheckoutWithOptions(context.Background(), wd, "R2~1", CheckoutOpts{})
	if err == nil {
		t.Fatal("checkout R2~1 with no manifest must error")
	}
	if strings.Contains(err.Error(), "--branch") {
		t.Fatalf("no --branch hint for an invalid branch name; got %q", err)
	}
	// The manifest error must not double its prefix.
	if strings.Contains(err.Error(), "manifest: manifest:") {
		t.Fatalf("doubled manifest prefix in %q", err)
	}
}
