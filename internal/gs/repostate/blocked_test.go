package repostate

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// A push refused by a block is no local-versus-remote drift: it does not
// latch the clone into gs sync, so the next push asks the server again
// (which repeats the block, or goes through once it is lifted).
func TestBlockedPushIsNoOutOfSyncLatch(t *testing.T) {
	wd := initRepo(t)
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "the maintainers of acme/site blocked you", Code: "blocked"}); err != nil {
		t.Fatal(err)
	}
	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.PushRejected || s.MustBeClean() != nil {
		t.Fatalf("state = %+v, %v; want no push-rejected latch for a block", s, s.MustBeClean())
	}
	if s.Blocked != "the maintainers of acme/site blocked you" {
		t.Fatalf("Blocked = %q", s.Blocked)
	}
}
