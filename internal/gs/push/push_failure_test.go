package push

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestPushFailureLeavesMirrorRefUntouched reproduces issue #121: a failed
// git push must not leave refs/gitstack/branches/<branch>/manifest advanced
// to the new manifest blob. That ref is the divergence baseline
// ensureCleanForPush compares against the server; advancing it before the
// push succeeds makes every retry read as "another client pushed".
func TestPushFailureLeavesMirrorRefUntouched(t *testing.T) {
	wd := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", wd}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "feature")
	git("config", "user.email", "t@t")
	git("config", "user.name", "t")
	git("commit", "--allow-empty", "-m", "c1")
	tip := git("rev-parse", "HEAD")

	// origin points somewhere that cannot accept a push.
	git("remote", "add", "origin", filepath.Join(wd, "no-such-remote"))

	m := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: tip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}

	// Simulate an existing "view of the server": the mirror ref points at a
	// blob for a previous manifest state (what the server actually has).
	prev := &manifest.Manifest{
		Branch:  "feature",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: "0000000000000000000000000000000000000000"}},
	}
	prevBlob, err := manifest.MarshalBlob(prev)
	if err != nil {
		t.Fatal(err)
	}
	hash := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	hash.Stdin = strings.NewReader(string(prevBlob))
	prevSHAOut, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	prevSHA := strings.TrimSpace(string(prevSHAOut))
	git("update-ref", "refs/gitstack/branches/feature/manifest", prevSHA)

	if _, err := Push(context.Background(), Opts{Workdir: wd}); err == nil {
		t.Fatal("expected push to fail against a nonexistent remote")
	}

	got := git("rev-parse", "refs/gitstack/branches/feature/manifest")
	if got != prevSHA {
		t.Errorf("failed push moved the manifest mirror ref: got %s, want %s (the pre-push server view)", got, prevSHA)
	}

	// Re-point origin at a reachable bare repo: the same push now succeeds
	// and only then may the mirror ref advance to the new manifest blob.
	bare := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	git("remote", "set-url", "origin", bare)
	if _, err := Push(context.Background(), Opts{Workdir: wd}); err != nil {
		t.Fatalf("push to reachable remote: %v", err)
	}
	newBlob, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	wantSHA := gitHashBlob(t, wd, newBlob)
	if got := git("rev-parse", "refs/gitstack/branches/feature/manifest"); got != wantSHA {
		t.Errorf("successful push should advance the mirror ref to the pushed blob: got %s, want %s", got, wantSHA)
	}
	if err := exec.Command("git", "-C", wd, "rev-parse", "--verify", "--quiet", "refs/gitstack/push-staging/feature").Run(); err == nil {
		t.Error("staging ref should be deleted after the push")
	}
}

func gitHashBlob(t *testing.T, wd string, body []byte) string {
	t.Helper()
	cmd := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	cmd.Stdin = strings.NewReader(string(body))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
