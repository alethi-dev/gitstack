package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// TestReviewerSpellingsMatchExactly pins how a reviewer removal picks the
// stored entries to drop: the spelling given, the target's ULID exactly,
// the target's handle in any case, and never an entry that is another
// user's ULID, even when that ULID lowercased is the target's handle (a
// user can pick such a handle).
func TestReviewerSpellingsMatchExactly(t *testing.T) {
	t.Parallel()
	st := users.NewPostgresStore(dbtest.Open(t))
	eve := eveUser()
	mallory := bobUser()
	mallory.Handle = strings.ToLower(eve.ULID)
	for _, u := range []users.User{eve, mallory} {
		if err := st.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	resolve := reviewpolicy.UserResolver(context.Background(), st)
	entries := []string{eve.ULID, "eve", "EVE", mallory.ULID, mallory.Handle, strings.ToUpper(mallory.Handle) + "x", "ghost"}

	for _, c := range []struct {
		spelled string
		want    []string
	}{
		// Removing mallory by handle keeps eve's ULID entry, though it
		// lowercases to mallory's handle.
		{mallory.Handle, []string{mallory.Handle, mallory.ULID}},
		{mallory.ULID, []string{mallory.ULID, mallory.Handle}},
		{eve.ULID, []string{eve.ULID, "eve", "EVE"}},
		{"Eve", []string{"Eve", eve.ULID, "eve", "EVE"}},
		{"ghost", []string{"ghost"}},
		{"nobody", []string{"nobody"}},
	} {
		got := reviewerSpellings(resolve, entries, c.spelled)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("remove %q drops %v; want %v", c.spelled, got, c.want)
		}
	}
}
