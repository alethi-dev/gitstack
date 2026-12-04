package storagecore

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
)

// The core's checks and compaction wait while the server's disk lacks
// twice the repo's packs plus the margin, and run otherwise; a disk whose
// free space cannot be read holds nothing back.
func TestRoomForPacks(t *testing.T) {
	ctx := context.Background()
	refs, err := refstore.Open(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer refs.Close()
	repo := ulid.Make().String()
	if err := refs.CreateRepo(ctx, repo, "main"); err != nil {
		t.Fatal(err)
	}
	free := func(n uint64, err error) func(string) (uint64, error) {
		return func(string) (uint64, error) { return n, err }
	}
	o := JobOptions{Refs: refs, Checks: t.TempDir()}
	o.FreeSpace = free(scratchMargin-1, nil)
	if err := o.roomForPacks(ctx, repo); !errors.Is(err, errNoRoom) {
		t.Fatalf("a disk under the margin: %v, want errNoRoom", err)
	}
	o.FreeSpace = free(scratchMargin+1, nil)
	if err := o.roomForPacks(ctx, repo); err != nil {
		t.Fatalf("a disk with room: %v", err)
	}
	o.FreeSpace = free(0, errors.New("statfs failed"))
	if err := o.roomForPacks(ctx, repo); err != nil {
		t.Fatalf("a disk that cannot be read: %v, want no hold", err)
	}
}
