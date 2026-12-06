package policyscript

import (
	"context"
	"os"
	"slices"
	"testing"
)

// GitStack's own .gitstack/policy.star asks what policy.toml asked (the
// three required checks, from the gha builder, the CLA on a lane, no LGTM,
// owners may land past the rules) and adds its rules on migrations and
// query files: a stack touching a migration also runs migration-compat. A rule broken outside a lane is a warning, since an owner
// lands past a block without seeing it; in a lane it blocks. r.stack_files
// holds the review's own files too, as the server's change facts do.
func TestRepoPolicyStar(t *testing.T) {
	src, err := os.ReadFile("../../.gitstack/policy.star")
	if err != nil {
		t.Fatal(err)
	}
	checks := []string{`check("build-and-test", by = "gha")`, `check("integration", by = "gha")`, `check("lint", by = "gha")`}
	const queries = "internal/server/db/queries/repos.sql"
	const migration = "internal/server/db/migrations/00041_x.sql"
	const changed = `"Migration changed", path = "` + migration + `", detail = "Migrations are append-only: add a new one instead."`
	const notASCII = `"Query file not ASCII", path = "` + queries + `", detail = "sqlc counts comment offsets in bytes, so multibyte text breaks its generated code."`
	const compat = `check("migration-compat", by = "gha")`
	edited := []File{{Path: migration, Status: StatusModified}}
	multibyte := map[string]Diff{queries: {Added: []string{"-- the repo’s rows"}}}
	for _, tt := range []struct {
		name  string
		in    Input
		extra []string
	}{
		{"a plain change", Input{Change: Change{Files: []File{{Path: "main.go", Status: StatusModified}}}}, nil},
		{"a lane", Input{IsLane: true}, []string{`signed("CLA.md")`}},
		{"an agent's change asks no LGTM yet", Input{Agent: true}, nil},
		{"a new migration", Input{Change: Change{Files: []File{{Path: migration, Status: StatusAdded}}, StackFiles: []File{{Path: migration, Status: StatusAdded}}}}, []string{compat}},
		{"an edited migration", Input{Change: Change{Files: edited, StackFiles: edited}}, []string{compat, `warn(` + changed + `)`}},
		{"an edited migration in a lane", Input{IsLane: true, Change: Change{Files: edited, StackFiles: edited}}, []string{compat, `signed("CLA.md")`, `block(` + changed + `)`}},
		{"a renamed migration", Input{Change: Change{
			Files:      []File{{Path: "internal/storage/refstore/migrations/0003_b.sql", OldPath: "internal/storage/refstore/migrations/0003_a.sql", Status: StatusRenamed}},
			StackFiles: []File{{Path: "internal/storage/refstore/migrations/0003_b.sql", OldPath: "internal/storage/refstore/migrations/0003_a.sql", Status: StatusRenamed}}}},
			[]string{compat, `warn("Migration changed", path = "internal/storage/refstore/migrations/0003_a.sql", detail = "Migrations are append-only: add a new one instead.")`}},
		{"a deleted migration", Input{Change: Change{Files: []File{{Path: migration, Status: StatusDeleted}}, StackFiles: []File{{Path: migration, Status: StatusDeleted}}}},
			[]string{compat, `warn(` + changed + `)`}},
		{"a fix to a migration lower in the stack", Input{Change: Change{Files: edited, StackFiles: []File{{Path: migration, Status: StatusAdded}}}}, []string{compat}},
		{"a query change", Input{Change: Change{
			Files: []File{{Path: queries, Status: StatusModified}},
			Diffs: map[string]Diff{queries: {Added: []string{"SELECT 1;"}}}}}, nil},
		{"a query comment with multibyte text", Input{Change: Change{Files: []File{{Path: queries, Status: StatusModified}}, Diffs: multibyte}},
			[]string{`warn(` + notASCII + `)`}},
		{"a query comment with multibyte text in a lane", Input{IsLane: true, Change: Change{Files: []File{{Path: queries, Status: StatusModified}}, Diffs: multibyte}},
			[]string{`signed("CLA.md")`, `block(` + notASCII + `)`}},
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
			if res.OwnersBypass == nil || !*res.OwnersBypass {
				t.Fatalf("OwnersBypass = %v, want true", res.OwnersBypass)
			}
		})
	}
}

// Main after a land asks gha for the three pre-land checks again, each
// reverting the land when red (policy.toml's on_red default), and for the
// main-only git-probes and e2e, which gate the deploy without reverting.
// Other branches and tags run nothing.
func TestRepoPolicyStarPush(t *testing.T) {
	src, err := os.ReadFile("../../.gitstack/policy.star")
	if err != nil {
		t.Fatal(err)
	}
	p, err := Compile(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		kind, ref string
		want      []string
	}{
		{PushBase, "refs/heads/main", []string{
			`check("build-and-test", by = "gha", on_fail = "revert")`, `check("integration", by = "gha", on_fail = "revert")`,
			`check("lint", by = "gha", on_fail = "revert")`, `check("git-probes", by = "gha")`, `check("e2e", by = "gha")`}},
		{PushBranch, "refs/heads/staging", nil},
		{PushTag, "refs/tags/v1.0.0", nil},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			res, err := p.RunPush(context.Background(), PushInput{Ref: tt.ref, Kind: tt.kind, SHA: "c3d4"})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range res.Requirements {
				got = append(got, r.String())
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("push(p) = %q; want %q", got, tt.want)
			}
		})
	}
}
