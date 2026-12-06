package pushpolicy

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestUpdates(t *testing.T) {
	rec := registry.Repo{ID: "01REPO", Namespace: "acme", Name: "api", DefaultBranch: "main"}
	sha := func(c string) string { return strings.Repeat(c, 40) }
	describe := func(us []Evaluation) string {
		var out []string
		for _, u := range us {
			out = append(out, u.Kind+" "+u.Ref+" "+u.Cause+" "+u.Before[:min(len(u.Before), 1)]+">"+u.SHA[:1])
		}
		return strings.Join(out, ", ")
	}
	for _, tt := range []struct {
		name string
		e    gitserver.BranchesMoved
		want string
	}{
		{"a land moves the base, not its stack's branch",
			gitserver.BranchesMoved{Cause: gitserver.CauseLand, Moves: []gitserver.BranchMove{
				{Branch: "main", Old: sha("a"), New: sha("b")}, {Branch: "dana/x", Old: sha("a"), New: sha("b")}}},
			"base refs/heads/main land a>b"},
		{"a direct push of the base, another branch and a new tag",
			gitserver.BranchesMoved{Cause: gitserver.CausePush, Moves: []gitserver.BranchMove{
				{Branch: "main", Old: sha("a"), New: sha("b")}, {Branch: "release/1", Old: zeroCommit, New: sha("c")}},
				Tags: []gitserver.TagMove{{Name: "v1", New: sha("d")}}},
			"base refs/heads/main push a>b, branch refs/heads/release/1 push >c, tag refs/tags/v1 push >d"},
		{"a stack push's branch runs nothing", gitserver.BranchesMoved{Cause: gitserver.CausePush, StackPush: true,
			Moves: []gitserver.BranchMove{{Branch: "dana/x", Old: sha("a"), New: sha("b")}}}, ""},
		{"deletes run nothing", gitserver.BranchesMoved{Cause: gitserver.CausePush,
			Moves: []gitserver.BranchMove{{Branch: "old", Old: sha("a"), New: zeroCommit}},
			Tags:  []gitserver.TagMove{{Name: "v0", Old: sha("a")}}}, ""},
		{"restacks, reverts and pulls run nothing", gitserver.BranchesMoved{Cause: gitserver.CauseRestack,
			Moves: []gitserver.BranchMove{{Branch: "main", Old: sha("a"), New: sha("b")}}}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := describe(Updates(rec, tt.e)); got != tt.want {
				t.Fatalf("Updates = %q, want %q", got, tt.want)
			}
		})
	}
	us := Updates(rec, gitserver.BranchesMoved{Cause: gitserver.CausePush, ActorULID: "01ME", ActorAgent: true,
		Moves: []gitserver.BranchMove{{Branch: "main", Old: sha("a"), New: sha("b")}}})
	if len(us) != 1 || us[0].Actor != "01ME" || !us[0].Agent || us[0].Kind != policyscript.PushBase || us[0].RepoID != rec.ID {
		t.Fatalf("pusher = %+v", us)
	}
}

func TestBrokenLineNumber(t *testing.T) {
	for pos, want := range map[string]int{"12:5": 12, "": 0, "x:1": 0, "3": 3} {
		if got := (Broken{Pos: pos}).LineNumber(); got != want {
			t.Errorf("LineNumber(%q) = %d, want %d", pos, got, want)
		}
	}
}
