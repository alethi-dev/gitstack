package githubapp

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestValidOwner(t *testing.T) {
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{"alice", true},
		{"Alice-Org", true},
		{"a", true},
		{"0day", true},
		{strings.Repeat("a", 39), true},
		{"", false},
		{"-alice", false},
		{"alice-", false},
		{"al--ice", false},
		{"al ice", false},
		{"alice/bob", false},
		{"..", false},
		{".", false},
		{"al.ice", false},
		{"al_ice", false},
		{strings.Repeat("a", 40), false},
	} {
		if got := ValidOwner(tc.in); got != tc.ok {
			t.Errorf("ValidOwner(%q) = %v; want %v", tc.in, got, tc.ok)
		}
	}
}

func TestValidRepoName(t *testing.T) {
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{"repo", true},
		{"my_repo-1", true},
		{".github", true},
		{"foo.js", true},
		{"...", true},
		{strings.Repeat("r", 100), true},
		{"", false},
		{".", false},
		{"..", false},
		{"a/b", false},
		{`a\b`, false},
		{"a b", false},
		{"../etc", false},
		{"/etc", false},
		{strings.Repeat("r", 101), false},
	} {
		if got := ValidRepoName(tc.in); got != tc.ok {
			t.Errorf("ValidRepoName(%q) = %v; want %v", tc.in, got, tc.ok)
		}
	}
}

// TestLocalProviderRejectsPathEscapes covers #260: every local-provider
// entry point that turns owner/repo into a filesystem path must refuse a
// pair that could leave the provider root, before touching the disk.
func TestLocalProviderRejectsPathEscapes(t *testing.T) {
	root := t.TempDir()
	p := &localProvider{root: root}
	ctx := context.Background()

	cases := []struct {
		name, owner, repo string
	}{
		{"dotdot owner", "..", "x"},
		{"traversal owner", "../../etc", "passwd"},
		{"absolute owner", "/etc", "passwd"},
		{"empty owner", "", "x"},
		{"separator in owner", "a/b", "x"},
		{"dotdot repo", "alice", ".."},
		{"traversal repo", "alice", "../../../etc/passwd"},
		{"absolute repo", "alice", "/etc/passwd"},
		{"empty repo", "alice", ""},
		{"separator in repo", "alice", "a/b"},
		{"backslash in repo", "alice", `a\b`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := p.FindRepo(ctx, nil, tc.owner, tc.repo); err == nil {
				t.Errorf("FindRepo(%q, %q) accepted", tc.owner, tc.repo)
			} else if tc.owner != "" && tc.repo != "" && !errors.Is(err, ErrInvalidRepoName) {
				t.Errorf("FindRepo(%q, %q) err = %v; want ErrInvalidRepoName", tc.owner, tc.repo, err)
			}
			if _, err := p.CreateRepo(ctx, "local", CreateRepoRequest{Owner: tc.owner, Name: tc.repo}); err == nil {
				t.Errorf("CreateRepo(%q, %q) accepted", tc.owner, tc.repo)
			}
			link := registry.GitHubLink{Owner: tc.owner, Repo: tc.repo, InstallationID: 1}
			if _, err := p.RemoteURL(ctx, link); err == nil {
				t.Errorf("RemoteURL(%q, %q) accepted", tc.owner, tc.repo)
			}
		})
	}
	// Nothing above may have created a directory outside or inside root.
	entries, err := filepath.Glob(filepath.Join(root, "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("rejected requests left entries under root: %v", entries)
	}
}

func TestLocalProviderValidPairResolvesUnderRoot(t *testing.T) {
	root := t.TempDir()
	p := &localProvider{root: root}
	ctx := context.Background()

	info, err := p.CreateRepo(ctx, "local", CreateRepoRequest{Owner: "Alice-Org", Name: "my.repo"})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "Alice-Org", "my.repo.git")
	if info.CloneURL != want {
		t.Errorf("CreateRepo CloneURL = %q; want %q", info.CloneURL, want)
	}
	found, err := p.FindRepo(ctx, nil, "Alice-Org", "my.repo")
	if err != nil {
		t.Fatal(err)
	}
	if found.CloneURL != want {
		t.Errorf("FindRepo CloneURL = %q; want %q", found.CloneURL, want)
	}
	remote, err := p.RemoteURL(ctx, registry.GitHubLink{Owner: "Alice-Org", Repo: "my.repo", InstallationID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if remote != want {
		t.Errorf("RemoteURL = %q; want %q", remote, want)
	}
	if !strings.HasPrefix(remote, root+string(filepath.Separator)) {
		t.Errorf("RemoteURL %q is not under root %q", remote, root)
	}
}
