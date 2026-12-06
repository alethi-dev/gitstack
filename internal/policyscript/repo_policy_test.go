package policyscript

import (
	"context"
	"os"
	"slices"
	"testing"
)

// GitStack's own .gitstack/policy.star asks what policy.toml asked (the
// three required checks, the CLA on a lane, no LGTM) and adds its rules on
// migrations and query files.
func TestRepoPolicyStar(t *testing.T) {
	src, err := os.ReadFile("../../.gitstack/policy.star")
	if err != nil {
		t.Fatal(err)
	}
	checks := []string{`check("build-and-test")`, `check("integration")`, `check("lint")`}
	const queries = "internal/server/db/queries/repos.sql"
	const migration = "internal/server/db/migrations/00041_x.sql"
	for _, tt := range []struct {
		name  string
		in    Input
		extra []string
	}{
		{"a plain change", Input{Change: Change{Files: []File{{Path: "main.go", Status: StatusModified}}}}, nil},
		{"a lane", Input{IsLane: true}, []string{`signed("CLA.md")`}},
		{"an agent's change asks no LGTM yet", Input{Agent: true}, nil},
		{"a new migration", Input{Change: Change{Files: []File{{Path: migration, Status: StatusAdded}}}}, nil},
		{"an edited migration", Input{Change: Change{Files: []File{{Path: "internal/server/review/reviewdb/migrations/00007_pushed_by_agent.sql", Status: StatusModified}}}},
			[]string{`block("Migration changed", path = "internal/server/review/reviewdb/migrations/00007_pushed_by_agent.sql", detail = "Migrations are append-only: add a new one instead.")`}},
		{"a renamed migration", Input{Change: Change{Files: []File{{Path: "internal/storage/refstore/migrations/0003_b.sql", OldPath: "internal/storage/refstore/migrations/0003_a.sql", Status: StatusRenamed}}}},
			[]string{`block("Migration changed", path = "internal/storage/refstore/migrations/0003_a.sql", detail = "Migrations are append-only: add a new one instead.")`}},
		{"a deleted migration", Input{Change: Change{Files: []File{{Path: migration, Status: StatusDeleted}}}},
			[]string{`block("Migration changed", path = "` + migration + `", detail = "Migrations are append-only: add a new one instead.")`}},
		{"a query beside a new migration", Input{Change: Change{
			Files: []File{{Path: queries, Status: StatusModified}, {Path: migration, Status: StatusAdded}},
			Diffs: map[string]Diff{queries: {Added: []string{"-- name: ListRepos :many"}}}}}, nil},
		{"a query above a migration lower in the stack", Input{Change: Change{
			Files:      []File{{Path: queries, Status: StatusModified}},
			StackFiles: []File{{Path: migration, Status: StatusAdded}, {Path: queries, Status: StatusModified}},
			Diffs:      map[string]Diff{queries: {Added: []string{"SELECT 1;"}}}}}, nil},
		{"a query with no migration", Input{Change: Change{
			Files: []File{{Path: queries, Status: StatusModified}},
			Diffs: map[string]Diff{queries: {Added: []string{"SELECT 1;"}}}}},
			[]string{`warn("Queries changed, no new migration", detail = "No migration in this stack: check the schema already has what the queries need.")`}},
		{"a query comment with multibyte text", Input{Change: Change{
			Files: []File{{Path: queries, Status: StatusModified}, {Path: migration, Status: StatusAdded}},
			Diffs: map[string]Diff{queries: {Added: []string{"-- the repo’s rows"}}}}},
			[]string{`block("Query file not ASCII", path = "` + queries + `", detail = "sqlc counts comment offsets in bytes, so multibyte text breaks its generated code.")`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, err := Compile(src)
			if err != nil {
				t.Fatal(err)
			}
			res, err := p.Run(context.Background(), tt.in)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range res.Requirements {
				got = append(got, r.String())
			}
			want := slices.Concat(checks, tt.extra)
			if !slices.Equal(got, want) {
				t.Fatalf("requirements = %q; want %q", got, want)
			}
		})
	}
}
