package main

import (
	"strings"
	"testing"
)

// get and commit hang off `gs repo` and document their flags.
func TestRepoEditCommandsHelp(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		want []string
	}{
		{"get", []string{"<ns>/<name> <rev> <path>... --into <dir>", "--into", ".gs-repo.json"}},
		{"commit", []string{"<ns>/<name> --from <dir> --branch <branch> -m <message>", "--from", "--branch", "--message", "--review", "--title", "--add", "--delete", "branch_moved"}},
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
