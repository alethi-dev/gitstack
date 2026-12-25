package registry

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/tally"
)

func newGrantsTestStore(t *testing.T) *PostgresStore {
	t.Helper()
	sqlDB := dbtest.Open(t)
	for _, u := range [][2]string{{"O1", "olivia"}, {"A1", "alice"}, {"B1", "bob"}} {
		if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle) VALUES ($1, $2)`, u[0], u[1]); err != nil {
			t.Fatal(err)
		}
	}
	s := NewPostgresStore(sqlDB)
	if err := s.Create(context.Background(), Repo{ID: repotest.ID("olivia", "app"), Namespace: "olivia", Name: "app", OwnerULID: "O1"}); err != nil {
		t.Fatal(err)
	}
	return s
}

// Grants come back on every read path, change in place, and go away.
func TestGrantsFillRecords(t *testing.T) {
	s := newGrantsTestStore(t)
	if err := s.SetGrant(context.Background(), "olivia", "app", "A1", RoleWrite, "O1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrant(context.Background(), "olivia", "app", "B1", RoleRead, "O1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrant(context.Background(), "olivia", "app", "A1", RoleOwner, "O1"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(context.Background(), "olivia", "app")
	listed := s.List(context.Background())
	byIDs, err := s.ByIDs(context.Background(), []string{repotest.ID("olivia", "app")})
	if err != nil || len(byIDs) != 1 {
		t.Fatalf("ByIDs = %+v, %v", byIDs, err)
	}
	for _, rec := range []Repo{*got, listed[0], byIDs[0]} {
		if !slices.Equal(rec.OwnerCollabs, []string{"A1"}) || len(rec.WriteCollabs) != 0 || !slices.Equal(rec.ReadCollabs, []string{"B1"}) {
			t.Fatalf("grants = %+v", rec)
		}
		if rec.GrantRole("A1") != RoleOwner || rec.GrantRole("O1") != "" {
			t.Fatalf("GrantRole wrong on %+v", rec)
		}
	}
	if ok, err := s.RemoveGrant(context.Background(), "olivia", "app", "B1"); !ok || err != nil {
		t.Fatalf("RemoveGrant = %v, %v", ok, err)
	}
	if ok, _ := s.RemoveGrant(context.Background(), "olivia", "app", "B1"); ok {
		t.Fatal("second RemoveGrant reported a removal")
	}
	if got, _ := s.Get(context.Background(), "olivia", "app"); len(got.ReadCollabs) != 0 {
		t.Fatalf("removed grant still read: %+v", got)
	}
}

func TestSetGrantRefusals(t *testing.T) {
	s := newGrantsTestStore(t)
	for _, tc := range []struct {
		repo, user string
		role       Role
		want       error
	}{
		{"app", "O1", RoleWrite, ErrOwnerGrant},
		{"app", "A1", "admin", ErrInvalidRole},
		{"missing", "A1", RoleWrite, ErrNotFound},
	} {
		if err := s.SetGrant(context.Background(), "olivia", tc.repo, tc.user, tc.role, "O1"); !errors.Is(err, tc.want) {
			t.Errorf("SetGrant(%s, %s, %s) = %v; want %v", tc.repo, tc.user, tc.role, err, tc.want)
		}
	}
}

// Grants go with a deleted repo, so a repo recreated under the name
// starts with none.
func TestGrantsGoWithDeletedRepo(t *testing.T) {
	s := newGrantsTestStore(t)
	if err := s.SetGrant(context.Background(), "olivia", "app", "A1", RoleWrite, "O1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(context.Background(), "olivia", "app"); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(context.Background(), Repo{ID: repotest.ID("olivia", "app"), Namespace: "olivia", Name: "app", OwnerULID: "O1"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(context.Background(), "olivia", "app"); len(got.WriteCollabs) != 0 {
		t.Fatalf("recreated repo inherited grants: %+v", got)
	}
}

// TestGrantReadsAreOneQuery pins the reads that come with grants: a repo
// is one query with its grants, by name or by GitHub id, and a namespace's
// repos two however many repos and grants it has. A grant to a user with
// no account still reads as none.
func TestGrantReadsAreOneQuery(t *testing.T) {
	ctx := context.Background()
	count := func(read func(context.Context)) int64 {
		cctx, totals := tally.With(ctx)
		read(cctx)
		return totals.Count(tally.Postgres)
	}
	listed := map[int]int64{}
	for _, n := range []int{2, 6} {
		s := newGrantsTestStore(t)
		if _, err := s.sqlDB.Exec(`INSERT INTO repo_grants (namespace, name, user_ulid, role, created_at, created_by)
			VALUES ('olivia', 'app', 'GONE', 'write', 't', 'O1')`); err != nil {
			t.Fatal(err)
		}
		for i := 1; i < n; i++ {
			name := fmt.Sprintf("app%d", i)
			if err := s.Create(ctx, Repo{ID: repotest.ID("olivia", name), Namespace: "olivia", Name: name, OwnerULID: "O1"}); err != nil {
				t.Fatal(err)
			}
			if err := s.SetGrant(ctx, "olivia", name, "A1", RoleWrite, "O1"); err != nil {
				t.Fatal(err)
			}
			if err := s.SetGrant(ctx, "olivia", name, "B1", RoleRead, "O1"); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.SetGrant(ctx, "olivia", "app", "A1", RoleOwner, "O1"); err != nil {
			t.Fatal(err)
		}
		var got *Repo
		if q := count(func(ctx context.Context) { got, _ = s.Get(ctx, "olivia", "app") }); q != 1 {
			t.Errorf("Get made %d queries, want 1", q)
		}
		if got == nil || !slices.Equal(got.OwnerCollabs, []string{"A1"}) || len(got.WriteCollabs) != 0 {
			t.Errorf("Get = %+v, want A1 as owner and the gone user left out", got)
		}
		var all []Repo
		listed[n] = count(func(ctx context.Context) { all, _ = s.ListByNamespace(ctx, "olivia") })
		if len(all) != n || !slices.Equal(all[1].WriteCollabs, []string{"A1"}) || !slices.Equal(all[1].ReadCollabs, []string{"B1"}) {
			t.Errorf("ListByNamespace = %+v", all)
		}
	}
	if listed[2] != 2 || listed[6] != 2 {
		t.Errorf("ListByNamespace made %d queries for 2 repos and %d for 6, want 2 each", listed[2], listed[6])
	}
}
