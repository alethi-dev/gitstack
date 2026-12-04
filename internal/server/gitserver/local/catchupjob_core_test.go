package local

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/oklog/ulid/v2"
)

// Under the storage core the catch-up job looks at the truth, not the
// volume, which the flip leaves behind: a push the core committed whose
// post-receive never recorded it is caught up although the volume never
// saw the branch. It looked at the volume, so under the core it missed
// every such push, logged a failed look every minute for a repo with no
// volume folder (made or imported under the core), and pruned push rows
// against the volume's stale manifests.
func TestCatchUpJobUnderTheStorageCoreLooksAtTheTruth(t *testing.T) {
	// The cache and the volume are one repo's two folders: its review
	// data is keyed by id alone, as in production. Its name, and so its
	// id, is the run's own: the review data and the truth's rows outlive
	// the test in the package's databases.
	reviewdbtest.KeyByID(t)
	name := "site-" + strings.ToLower(ulid.Make().String())
	root, bare, _, tips := unrecordedPushIn(t, "acme", name)
	ctx := context.Background()
	repo := repotest.RepoID("acme", name)
	core := repocachetest.New(t, repocachetest.Options{})
	quietSizes(t)
	core.Store(t, repo.ID, bare)
	core.Use(t)
	// The volume falls behind: the push is in the truth alone.
	for _, ref := range []string{"refs/heads/feat", "refs/gitstack/branches/feat/manifest"} {
		if out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", "-d", ref).CombinedOutput(); err != nil {
			t.Fatalf("update-ref -d %s: %v\n%s", ref, err, out)
		}
	}

	j := &catchUpJob{srv: New(root), cb: catchUpCallbacks{&fakeCallbacks{}}, now: time.Now}
	j.runOnce(ctx, []gitserver.RepoID{repo})
	for i, id := range []string{"R1", "R2"} {
		rec, _, err := storetest.LoadReview(ctx, bare, id)
		if err != nil {
			t.Fatalf("%s was not caught up: %v", id, err)
		}
		if len(rec.Patchsets) != 1 || rec.Patchsets[0].TipSHA != tips[i] || rec.Patchsets[0].PushedByULID != catchUpPusher {
			t.Errorf("%s = %+v", id, rec)
		}
	}
}
