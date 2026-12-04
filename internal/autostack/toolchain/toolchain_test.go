package toolchain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestClaudeResolverParsesSpec(t *testing.T) {
	reply := "Sure:\n```json\n" +
		`{"build":["go","build","./..."],"test":["go","test","./..."],"format":["gofmt","-w","."]}` +
		"\n```\n"
	r := ClaudeResolver{run: func(_ context.Context, _ string) (string, error) { return reply, nil }}
	got, err := r.Resolve(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !reflect.DeepEqual(got.Build, []string{"go", "build", "./..."}) ||
		!reflect.DeepEqual(got.Test, []string{"go", "test", "./..."}) ||
		!reflect.DeepEqual(got.Format, []string{"gofmt", "-w", "."}) {
		t.Fatalf("unexpected spec: %+v", got)
	}
}

func TestClaudeResolverEmptyArraysOK(t *testing.T) {
	r := ClaudeResolver{run: func(_ context.Context, _ string) (string, error) {
		return `{"build":[],"test":[],"format":[]}`, nil
	}}
	got, err := r.Resolve(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(got.Build) != 0 || len(got.Test) != 0 || len(got.Format) != 0 {
		t.Fatalf("expected all-empty spec, got %+v", got)
	}
}

func TestClaudeResolverRetriesThenSucceeds(t *testing.T) {
	calls := 0
	r := ClaudeResolver{run: func(_ context.Context, _ string) (string, error) {
		calls++
		if calls == 1 {
			return "no json", nil
		}
		return `{"build":["make"],"test":["make","test"]}`, nil
	}}
	got, err := r.Resolve(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if calls != 2 || !reflect.DeepEqual(got.Build, []string{"make"}) {
		t.Fatalf("calls=%d spec=%+v", calls, got)
	}
}

func TestRepoContextIncludesManifestsAndListing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/x\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := repoContext(dir)
	if !strings.Contains(ctx, "go.mod") || !strings.Contains(ctx, "module example.com/x") {
		t.Fatalf("repoContext missing go.mod content:\n%s", ctx)
	}
	if !strings.Contains(ctx, "main.go") {
		t.Fatalf("repoContext missing top-level listing:\n%s", ctx)
	}
}
