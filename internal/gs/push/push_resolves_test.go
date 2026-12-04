package push

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestPushAdvancesMirrorWithoutTransientResolves pins the mirror-ref contract:
// drained --resolves ids ride the blob PUSHED to the server (whose hook
// consumes them) but must not reach the local mirror ref. The mirror is the
// baseline ManifestMirrored byte-compares against the on-disk manifest, which
// never persists resolves — a resolves-bearing mirror makes every post-land
// sync/cleanup read the manifest as an unpushed carve and wedge.
func TestPushAdvancesMirrorWithoutTransientResolves(t *testing.T) {
	wd := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(wd, "init", "-q", "-b", "feature")
	git(wd, "config", "user.email", "t@t")
	git(wd, "config", "user.name", "t")
	git(wd, "commit", "--allow-empty", "-m", "c1")
	tip := git(wd, "rev-parse", "HEAD")

	bare := t.TempDir()
	git(bare, "init", "-q", "--bare")
	git(wd, "remote", "add", "origin", bare)

	m := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: tip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SavePendingResolves(wd, &manifest.PendingResolves{
		Resolves: []string{"01KX8GE1G25VSXBTZP21R68WF9"},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := Push(context.Background(), Opts{Workdir: wd}); err != nil {
		t.Fatalf("push: %v", err)
	}

	// The server-side ref received the transient payload.
	remoteBody := git(bare, "cat-file", "-p", "refs/gitstack/branches/feature/manifest")
	remoteM, err := manifest.UnmarshalBlob([]byte(remoteBody))
	if err != nil {
		t.Fatalf("unmarshal remote manifest: %v", err)
	}
	if len(remoteM.Resolves) != 1 {
		t.Errorf("pushed blob resolves = %v, want the drained id", remoteM.Resolves)
	}

	// The local mirror did not: it must byte-match the persisted manifest.
	mirrorBody := git(wd, "cat-file", "-p", "refs/gitstack/branches/feature/manifest")
	mirrorM, err := manifest.UnmarshalBlob([]byte(mirrorBody))
	if err != nil {
		t.Fatalf("unmarshal mirror manifest: %v", err)
	}
	if len(mirrorM.Resolves) != 0 {
		t.Errorf("mirror blob resolves = %v, want none", mirrorM.Resolves)
	}
	fileBlob, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	if mirrorBody != strings.TrimSpace(string(fileBlob)) {
		t.Errorf("mirror blob does not match the on-disk manifest:\n%s\n---\n%s", mirrorBody, fileBlob)
	}
}
