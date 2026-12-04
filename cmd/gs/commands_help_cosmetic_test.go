package main

import (
	"errors"
	"strings"
	"testing"
)

func TestStrategyFlagsRenderOnce(t *testing.T) {
	for _, args := range [][]string{{"commit", "--help"}, {"review", "create", "--help"}, {"submit", "--help"}} {
		got, err := runCommandForHelpTest(t, args...)
		if err != nil {
			t.Fatalf("gs %s: %v", strings.Join(args, " "), err)
		}
		for flag, want := range map[string]int{"--squash": 1, "--rebase": 1, "--merge": 0} {
			if count := strings.Count(got, flag); count != want {
				t.Fatalf("gs %s renders %s %d times, want %d:\n%s", strings.Join(args, " "), flag, count, want, got)
			}
		}
	}
}

// --merge is retired (history is linear) but still parses, so asking for it
// says why and names the two kinds left, before any other work.
func TestMergeFlagIsRefused(t *testing.T) {
	for _, args := range [][]string{
		{"submit", "--merge"},
		{"submit", "R1", "--merge", "-m", "Merge R1"},
		{"review", "create", "--merge"},
		{"commit", "--review", "--merge", "-m", "x"},
	} {
		_, err := runCommandForHelpTest(t, args...)
		if !errors.Is(err, errMergeRetired) {
			t.Errorf("gs %s: err = %v; want the retired-merge refusal", strings.Join(args, " "), err)
		}
	}
	for _, want := range []string{"linear", "--squash", "--rebase"} {
		if !strings.Contains(errMergeRetired.Error(), want) {
			t.Errorf("refusal %q does not mention %q", errMergeRetired, want)
		}
	}
}

// -m names the squash commit of the review submitted; a rebase land keeps
// each commit's message and a whole-stack land has no one review for it.
func TestSubmitMessageRefusedWithRebaseOrStack(t *testing.T) {
	for _, args := range [][]string{
		{"submit", "R1", "--rebase", "-m", "x"},
		{"submit", "--stack", "-m", "x"},
	} {
		_, err := runCommandForHelpTest(t, args...)
		if err == nil || !strings.Contains(err.Error(), "-m/--message") {
			t.Errorf("gs %s: err = %v; want the -m refusal", strings.Join(args, " "), err)
		}
	}
}

func TestHelpFlagWording(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{
			args: []string{"amend", "--help"},
			want: "thread id/prefix (repeatable) to mark resolved on next push",
		},
		{
			args: []string{"review", "comments", "--help"},
			want: "patchset number (0 means latest)",
		},
	}
	for _, tc := range tests {
		got, err := runCommandForHelpTest(t, tc.args...)
		if err != nil {
			t.Fatalf("gs %s: %v", strings.Join(tc.args, " "), err)
		}
		if !strings.Contains(got, tc.want) {
			t.Fatalf("gs %s missing %q:\n%s", strings.Join(tc.args, " "), tc.want, got)
		}
	}
}

func TestRemoteLongHelp(t *testing.T) {
	got, err := runCommandForHelpTest(t, "remote", "--help")
	if err != nil {
		t.Fatalf("gs remote --help: %v", err)
	}
	for _, want := range []string{"gs remote", "read-only git remote forms"} {
		if !strings.Contains(got, want) {
			t.Fatalf("gs remote --help missing %q:\n%s", want, got)
		}
	}
}
