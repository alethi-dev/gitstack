package socket

import (
	"context"
	"strings"
	"testing"
)

// TestPatchsetCommitBase: a bottom review's slice starts at its merge base
// with the base branch. A base branch that does not exist yet, or shares no
// history with the tip, means the slice is the tip's whole history; git
// failing to answer is an error, never read as that.
func TestPatchsetCommitBase(t *testing.T) {
	tr := newTestRepo(t)
	seed := tr.revParse("HEAD")
	tr.git("checkout", "-q", "-b", "feat")
	tip := tr.commit("feature", "1")
	tr.git("push", "-q", "origin", "feat")
	tr.git("checkout", "-q", "--orphan", "island")
	island := tr.commit("island", "1")
	tr.git("push", "-q", "origin", "island")

	for _, tt := range []struct {
		name       string
		baseBranch string
		baseSHA    string
		tip        string
		want       string
		wantErr    bool
	}{
		{name: "a recorded base is kept", baseBranch: "main", baseSHA: tip, tip: tip, want: tip},
		{name: "merge base with the base branch", baseBranch: "main", tip: tip, want: seed},
		{name: "no base branch named means main", tip: tip, want: seed},
		{name: "a base branch that does not exist falls back to main", baseBranch: "release", tip: tip, want: seed},
		{name: "no shared history", baseBranch: "main", tip: island, want: ""},
		{name: "a tip git cannot read", baseBranch: "main", tip: strings.Repeat("1", 40), wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := patchsetCommitBase(context.Background(), tr.bare, nil, tt.baseBranch, tt.baseSHA, tt.tip)
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("commit base = %q, %v; want %q (error %v)", got, err, tt.want, tt.wantErr)
			}
		})
	}

	t.Run("no main yet", func(t *testing.T) {
		tr.git("push", "-q", "origin", "HEAD:refs/heads/other")
		cmd := gitCmd(context.Background(), tr.bare, nil, "update-ref", "-d", "refs/heads/main")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("delete main: %v\n%s", err, out)
		}
		got, err := patchsetCommitBase(context.Background(), tr.bare, nil, "main", "", tip)
		if got != "" || err != nil {
			t.Errorf("commit base = %q, %v; want none", got, err)
		}
	})
}
