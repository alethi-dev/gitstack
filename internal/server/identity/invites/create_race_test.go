package invites

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// Two invites to one address at once: the duplicate check and the insert
// share a transaction, so exactly one is created and the other refused.
func TestCreateConcurrentDuplicatesCreateOne(t *testing.T) {
	ctx := context.Background()
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", true)
	for i := range 20 {
		email := "friend" + string(rune('a'+i)) + "@example.com"
		var errs [2]error
		dbtest.Together(
			func() { _, _, errs[0] = svc.Create(ctx, alice, email) },
			func() { _, _, errs[1] = svc.Create(ctx, alice, email) },
		)
		created := 0
		for _, err := range errs {
			switch {
			case err == nil:
				created++
			case !errors.Is(err, ErrDuplicatePending):
				t.Fatalf("round %d: Create: %v", i, err)
			}
		}
		if created != 1 {
			t.Fatalf("round %d: created %d invites for one address; want 1", i, created)
		}
	}
}
