package proposal

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// TestProposeConcurrentEditsAccumulate: two settings edits racing on the
// same repo both land in the one pending proposal, neither overwriting the
// other, and neither fails.
func TestProposeConcurrentEditsAccumulate(t *testing.T) {
	ctx := context.Background()
	bare := seedBareFiles(t, map[string]string{seedPath: "seed = 1\n"})
	const branch = "settings/test"

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, line := range []string{"a", "b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := propose(ctx, gitFor(bare), fixtureRepo(), branch, false, appendLine(ctx, t, bare, line))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent propose: %v", err)
		}
	}
	pending, ok, err := PendingReview(ctx, gitFor(bare), fixtureRepo(), branch)
	if err != nil || !ok {
		t.Fatalf("PendingReview: ok=%v err=%v", ok, err)
	}
	if len(pending.Patchsets) != 2 {
		t.Fatalf("patchsets = %d; want one review with 2", len(pending.Patchsets))
	}
	body := gitOut(t, bare, "cat-file", "-p", "refs/heads/"+branch+":"+listPath)
	if !strings.Contains(body, "a") || !strings.Contains(body, "b") {
		t.Fatalf("an edit was lost:\n%s", body)
	}
}
