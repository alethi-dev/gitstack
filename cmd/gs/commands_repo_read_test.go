package main

import (
	"strings"
	"testing"
)

// The read commands hang off `gs repo` next to the management commands,
// and each documents its argument shape.
func TestRepoReadCommandsHelp(t *testing.T) {
	got, err := runCommandForHelpTest(t, "repo", "--help")
	if err != nil {
		t.Fatalf("gs repo --help: %v", err)
	}
	for _, want := range []string{"create", "mirror-status", "cat", "ls", "search", "symbols", "refs", "log", "diff"} {
		if !strings.Contains(got, want) {
			t.Errorf("gs repo --help missing %q:\n%s", want, got)
		}
	}
	for _, tc := range []struct {
		cmd  string
		want []string
	}{
		{"cat", []string{"<ns>/<name> <rev>:<path>"}},
		{"ls", []string{"<ns>/<name> <rev>[:<path>]"}},
		{"search", []string{"<ns>/<name> <query>", "--rev", "--case", "--word", "--regex", "--path", "--limit"}},
		{"symbols", []string{"<ns>/<name> <query>", "--limit"}},
		{"refs", []string{"<ns>/<name> <identifier>", "--from", "--line"}},
		{"log", []string{"<ns>/<name> [<rev> [[--] <path>]]", "--limit"}},
		{"diff", []string{"<ns>/<name> <base>...<head>", "--stat", "--name-only"}},
	} {
		got, err := runCommandForHelpTest(t, "repo", tc.cmd, "--help")
		if err != nil {
			t.Fatalf("gs repo %s --help: %v", tc.cmd, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("gs repo %s --help missing %q:\n%s", tc.cmd, want, got)
			}
		}
	}
}
