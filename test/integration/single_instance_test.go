//go:build integration

package integration_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The suite's TestMain already runs one gitstack-server with
// GITSTACK_ENV_FILE's settings. A second `serve` with the same settings,
// and so the same storage core folder, must fail fast with the
// single-instance refusal instead of starting up (which would share the
// repo caches and the lease holder id the folder keeps). This exercises
// the real enforcement path end to end: real binary, real flock, same
// folder.
func TestSecondServerInstanceRefusesToStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Inherits GITSTACK_ENV_FILE (and thus the shared scratch folder) from
	// the suite environment, as a second server started by mistake would.
	out, err := exec.CommandContext(ctx, binServer, "serve").CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("second instance did not exit before the deadline; output:\n%s", out)
	}
	if err == nil {
		t.Fatalf("second instance exited 0; want startup refusal. output:\n%s", out)
	}
	for _, want := range []string{
		"exactly one active instance",
		"gitstack-server.lock",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("refusal output missing %q; output:\n%s", want, out)
		}
	}
}
