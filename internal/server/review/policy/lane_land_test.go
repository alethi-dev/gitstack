package policy

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Any writer may land a contributor's lane (its author cannot: they have no
// write); an owner branch's review stays its author's or an owner's to land.
func TestCanLandReviewLane(t *testing.T) {
	rec := &registry.Repo{OwnerULID: "OWNER", WriteCollabs: []string{"BOB"}}
	lane := &store.Review{ReviewID: "R1", AuthorULID: "EVE", BranchName: "@01HPABCDEFGHJKMNPQRSTVWXYZ/fix"}
	owned := &store.Review{ReviewID: "R2", AuthorULID: "CAROL", BranchName: "fix"}
	if !CanLandReview(rec, lane, &users.User{ULID: "BOB"}, true) {
		t.Error("a writer may not land a lane")
	}
	if CanLandReview(rec, lane, &users.User{ULID: "EVE"}, false) {
		t.Error("a lane's author without write may land it")
	}
	if CanLandReview(rec, owned, &users.User{ULID: "BOB"}, true) {
		t.Error("a writer may land another writer's owner-branch review")
	}
}
