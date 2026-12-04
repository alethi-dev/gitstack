package automerge

import (
	"context"
	"os/exec"
	"testing"
)

func TestPendingLifecycle(t *testing.T) {
	ctx := context.Background()
	wd := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--initial-branch=main", wd).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	if Pending(ctx, wd, "feature/v1.2") {
		t.Fatal("pending before any request")
	}
	if err := ClearPending(ctx, wd, "feature/v1.2"); err != nil {
		t.Fatalf("clearing nothing should succeed: %v", err)
	}
	if err := SetPending(ctx, wd, "feature/v1.2"); err != nil {
		t.Fatal(err)
	}
	if !Pending(ctx, wd, "feature/v1.2") {
		t.Fatal("not pending after SetPending")
	}
	if Pending(ctx, wd, "feature/v1") {
		t.Fatal("a request for one branch leaked to another")
	}
	if err := ClearPending(ctx, wd, "feature/v1.2"); err != nil {
		t.Fatal(err)
	}
	if Pending(ctx, wd, "feature/v1.2") {
		t.Fatal("still pending after ClearPending")
	}
}
