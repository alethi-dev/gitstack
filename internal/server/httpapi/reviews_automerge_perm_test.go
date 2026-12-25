package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Auto-merge lands a stack unattended: only the review's author or a repo
// owner may turn it on or off, not every writer.
func TestAutomergeToggleIsForAuthorsAndOwners(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	// The fixture's database is private to it; the automerge store needs the
	// repo row in its own.
	db := dbtest.Open(t)
	rec, _ := f.srv.repos.Get(context.Background(), "alice", "demo")
	if err := registry.NewPostgresStore(db).Create(context.Background(), *rec); err != nil {
		t.Fatal(err)
	}
	f.srv.WithAutomerge(automerge.NewStore(db))
	id := f.review(t, f.bob)
	for _, c := range []struct {
		who   string
		token string
		want  int
	}{
		{"writer, not the author", eveToken, 403},
		{"author", bobToken, 200},
		{"repo owner", aliceToken, 200},
	} {
		if code := f.post(t, "/reviews/"+id+"/automerge", c.token, `{"enabled":false}`); code != c.want {
			t.Errorf("%s: status %d, want %d", c.who, code, c.want)
		}
	}
}
