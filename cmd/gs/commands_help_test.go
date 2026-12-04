package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func runCommandForHelpTest(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newCommand()
	cmd.Writer = &out
	cmd.ErrWriter = &out
	err := cmd.Run(context.Background(), append([]string{"gs"}, args...))
	return out.String(), err
}

func TestHelpTopicsAreReachable(t *testing.T) {
	tests := []struct {
		topic string
		want  string
	}{
		{topic: "workflow", want: "GitStack workflow"},
		{topic: "refs", want: "GitStack refs"},
	}
	for _, tc := range tests {
		t.Run(tc.topic, func(t *testing.T) {
			got, err := runCommandForHelpTest(t, "help", tc.topic)
			if err != nil {
				t.Fatalf("gs help %s: %v", tc.topic, err)
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("gs help %s missing %q:\n%s", tc.topic, tc.want, got)
			}
		})
	}
}

func TestNestedCommandLongHelp(t *testing.T) {
	got, err := runCommandForHelpTest(t, "repo", "create", "--help")
	if err != nil {
		t.Fatalf("gs repo create --help: %v", err)
	}
	for _, want := range []string{"gs repo create", "--github", "--visibility"} {
		if !strings.Contains(got, want) {
			t.Fatalf("gs repo create --help missing %q:\n%s", want, got)
		}
	}
}

func TestWorktreeAddHelpDocumentsBase(t *testing.T) {
	got, err := runCommandForHelpTest(t, "worktree", "add", "--help")
	if err != nil {
		t.Fatalf("gs worktree add --help: %v", err)
	}
	for _, want := range []string{"remote trunk", "--base", "instead of remote trunk"} {
		if !strings.Contains(got, want) {
			t.Fatalf("gs worktree add --help missing %q:\n%s", want, got)
		}
	}
}

func TestRefsHelpDefinesCommitNumbersAcrossFullBranch(t *testing.T) {
	got, err := runCommandForHelpTest(t, "help", "refs")
	if err != nil {
		t.Fatalf("gs help refs: %v", err)
	}
	if want := "nth commit on the branch after its merge-base, covered or uncovered"; !strings.Contains(got, want) {
		t.Fatalf("refs help missing %q:\n%s", want, got)
	}
	if strings.Contains(got, "Uncovered commit number") {
		t.Fatalf("refs help still defines c<n> as uncovered-only:\n%s", got)
	}
}
