package policyscript

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// docPages are the public docs pages whose policy.star examples must run.
var docPages = []string{
	"../../marketing/content/docs/10-writing-a-landing-policy.md",
	"../../marketing/content/docs/17-policy-star.md",
}

// policyBlock is a fenced starlark (or python) block: its highlighted
// line, if any (```starlark {4}), and its text.
var policyBlock = regexp.MustCompile("(?s)```(?:starlark|python)(?: \\{(\\d+)[^}]*\\})?\n(.*?)```")

// Every example in the docs that defines review(r) compiles and runs, on a
// review that takes each recipe's branches and on one that takes none, so
// the docs can't drift from the engine. An example that highlights a line
// shows a broken script: it must fail on the busy review at that line.
func TestDocsExamplesRun(t *testing.T) {
	inputs := map[string]Input{"busy": docsBusyInput(), "plain": {ID: "R2", Title: "docs: typo", Base: "main", Branch: "fix"}}
	n := 0
	for _, page := range docPages {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for i, m := range policyBlock.FindAllSubmatch(b, -1) {
			src := m[2]
			if !strings.Contains(string(src), "def review(") {
				continue
			}
			n++
			if len(m[1]) > 0 {
				_, err := Run(context.Background(), src, inputs["busy"])
				var e *Error
				if !errors.As(err, &e) {
					t.Errorf("%s example %d highlights line %s but runs: %v\n%s", page, i+1, m[1], err, src)
				} else if line, _, _ := e.Place(); strconv.Itoa(line) != string(m[1]) {
					t.Errorf("%s example %d highlights line %s but fails at %v\n%s", page, i+1, m[1], err, src)
				}
				continue
			}
			for name, in := range inputs {
				res, err := Run(context.Background(), src, in)
				if err != nil {
					t.Errorf("%s example %d on the %s review: %v\n%s", page, i+1, name, err, src)
					continue
				}
				if name == "busy" && len(res.Requirements) == 0 {
					t.Errorf("%s example %d returned nothing on the busy review\n%s", page, i+1, src)
				}
			}
		}
	}
	if n < 10 {
		t.Fatalf("found %d examples; the pages moved?", n)
	}
}

// docsBusyInput is a review that trips every recipe in the guide: an
// agent's lane review editing a migration, auth, billing, UI and query
// files, with a TODO, a large binary and a commit without a ticket.
func docsBusyInput() Input {
	files := []File{
		{Path: "db/migrations/00012_repos.sql", Status: "modified", Added: 2, Removed: 1, Size: 300},
		{Path: "internal/server/db/migrations/00040_tagline.sql", Status: "modified", Added: 1, Size: 80},
		{Path: "db/queries/repos.sql", Status: "modified", Added: 3, Size: 900},
		{Path: "internal/server/db/queries/repos.sql", Status: "modified", Added: 1, Size: 900},
		{Path: "internal/auth/session.go", Status: "modified", Added: 400, Removed: 20, Size: 9000},
		{Path: "billing/charge.go", Status: "added", Added: 500, Size: 12000},
		{Path: "ui/repo_header.go", Status: "renamed", OldPath: "ui/header.go", Added: 4, Size: 2000},
		{Path: "assets/demo.mp4", Status: "added", Binary: true, Size: 40 << 20},
	}
	return Input{
		ID: "R41", Title: "schema: add the repos.tagline column", Base: "main", Branch: "@dana/tagline",
		IsLane: true, Agent: true,
		Author:  Author{Handle: "dana", Agent: true},
		Authors: []Author{{Handle: "dana", Agent: true}},
		Change: Change{
			Files:      files,
			StackFiles: files,
			Commits: []Commit{
				{SHA: "a1", Subject: "schema: tagline", Message: "schema: tagline\n\nTicket: ENG-1", Trailers: map[string][]string{"Ticket": {"ENG-1"}}},
				{SHA: "b2", Subject: "ui: show the tagline", Message: "ui: show the tagline"},
			},
			Diffs: map[string]Diff{
				"ui/repo_header.go":                    {Added: []string{"// TODO: wrap long taglines"}},
				"internal/server/db/queries/repos.sql": {Added: []string{"-- name: Tagline (café)"}},
			},
		},
	}
}
