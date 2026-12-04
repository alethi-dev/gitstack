package githubapp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The local stand-in's issue writes fail while the repo's .issues folder
// holds an "unavailable" file, and work again once it is gone.
func TestLocalIssueWritesCanBeUnavailable(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	p := &localProvider{root: root}
	link := registry.GitHubLink{Owner: "dev", Repo: "upstream", InstallationID: 1}
	if _, err := p.SetIssueState(ctx, link, 3, "closed", "completed", ""); err != nil {
		t.Fatalf("SetIssueState: %v", err)
	}
	dir := filepath.Join(root, "dev", "upstream.issues")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unavailable"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreateIssueComment(ctx, link, 3, "hi", ""); err == nil {
		t.Fatal("a comment went through while unavailable")
	}
	if _, err := p.SetIssueState(ctx, link, 3, "closed", "completed", ""); err == nil {
		t.Fatal("a close went through while unavailable")
	}
	if err := os.Remove(filepath.Join(dir, "unavailable")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreateIssueComment(ctx, link, 3, "hi", ""); err != nil {
		t.Fatalf("after the outage: %v", err)
	}
}
