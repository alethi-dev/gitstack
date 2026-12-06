package policy

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// Render's output parses strictly back to the settings it was given, its
// header ASCII, and a value that needs escaping survives.
func TestRenderRoundTrips(t *testing.T) {
	for _, tt := range []struct {
		name string
		kept Kept
	}{
		{name: "nothing", kept: Kept{}},
		{name: "fixes required", kept: Kept{RequireFixes: true}},
		{name: "names that need escaping", kept: Kept{PruneKeep: []string{`say "hi"`, `c:\ci`, "tab\there", "caf\u00e9", "bell\u0007"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := Render(tt.kept)
			for _, r := range string(body[:len(renderHeader)]) {
				if r > 0x7f {
					t.Fatalf("header is not ASCII: %q", body)
				}
			}
			cfg, err := parsePolicy(body)
			if err != nil {
				t.Fatalf("parsePolicy(%q): %v", body, err)
			}
			if cfg.Checks != nil || cfg.CI != nil {
				t.Fatalf("unexpected [checks] or [ci] table:\n%s", body)
			}
			if len(tt.kept.PruneKeep) > 0 && (cfg.Prune == nil || !reflect.DeepEqual(cfg.Prune.Keep, tt.kept.PruneKeep)) {
				t.Fatalf("prune = %+v; want %q", cfg.Prune, tt.kept.PruneKeep)
			}
		})
	}
}

// The [prune] table round-trips, and an empty keep list writes no table.
func TestRenderPruneKeep(t *testing.T) {
	keep := []string{"staging", "release/*", `odd"name`}
	cfg, err := parsePolicy(Render(Kept{PruneKeep: keep}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Prune == nil || !reflect.DeepEqual(cfg.Prune.Keep, keep) {
		t.Fatalf("prune = %+v; want keep %q", cfg.Prune, keep)
	}
	for _, empty := range [][]string{nil, {}} {
		if body := Render(Kept{PruneKeep: empty}); strings.Contains(string(body), "[prune]") {
			t.Fatalf("Render with keep %#v wrote a [prune] table:\n%s", empty, body)
		}
	}
}

func TestRenderShape(t *testing.T) {
	got := string(Render(Kept{PruneKeep: []string{"staging", "release/*"}, RequireFixes: true}))
	want := renderHeader + `
[prune]
keep = ["staging", "release/*"]

[issues]
require_fixes = true
`
	if got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
}

// LoadFileAt reads any revision.
func TestLoadFileAtRevision(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, "README.md", "hi\n")
	first := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, PolicyPath, string(Render(Kept{RequireFixes: true})))

	f, err := LoadFileAt(context.Background(), bare, unlinkedRepo, first)
	if err != nil || f.PolicyExists || f.RequireFixes {
		t.Fatalf("at first commit = %+v, %v", f, err)
	}
	f, err = LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil || !f.PolicyExists || f.Invalid != nil || !f.RequireFixes {
		t.Fatalf("at main = %+v, %v", f, err)
	}
}

// The [mirror] table round-trips (so a rewrite keeps it), and an empty
// list writes no table.
func TestRenderGitHubManaged(t *testing.T) {
	managed := []string{"production", "deploy/*"}
	cfg, err := parsePolicy(Render(Kept{GitHubManaged: managed}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mirror == nil || !reflect.DeepEqual(cfg.Mirror.GitHubManaged, managed) {
		t.Fatalf("mirror = %+v; want github_managed %q", cfg.Mirror, managed)
	}
	if body := Render(Kept{}); strings.Contains(string(body), "[mirror]") {
		t.Fatalf("Render with no managed branches wrote a [mirror] table:\n%s", body)
	}
}

// [mirror] pull_requests round-trips alone and beside github_managed, so a
// rewrite never turns a repo's PR closing on or off.
func TestRenderPullRequests(t *testing.T) {
	for _, k := range []Kept{
		{PullRequests: PullRequestsClose},
		{PullRequests: PullRequestsImport, GitHubManaged: []string{"production"}},
	} {
		body := Render(k)
		f := FileFromBodies(body, nil, unlinkedRepo)
		if f.Invalid != nil {
			t.Fatalf("rendered policy does not parse: %v\n%s", f.Invalid, body)
		}
		if !f.HasPullRequests || f.PullRequests != k.PullRequests || !reflect.DeepEqual(f.GitHubManagedGlobs, k.GitHubManaged) {
			t.Fatalf("round trip = %q (set %v), managed %q\n%s", f.PullRequests, f.HasPullRequests, f.GitHubManagedGlobs, body)
		}
	}
}

// Beside a policy.star, what Render writes stays valid.
func TestRenderBesideScript(t *testing.T) {
	body := Render(Kept{PruneKeep: []string{"staging"}, RequireFixes: true})
	f := FileFromConfig(map[string][]byte{PolicyPath: body, ".gitstack/policy.star": []byte(scriptOf("lgtms(1)"))}, unlinkedRepo)
	if f.Invalid != nil || !f.HasScript() {
		t.Fatalf("rendered policy beside a script: %v\n%s", f.Invalid, body)
	}
	if len(f.PruneKeep) != 1 || !f.RequireFixes {
		t.Fatalf("round trip = %+v\n%s", f, body)
	}
}
