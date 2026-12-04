package main

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
)

// gs commit/amend --continue and --abort must not settle a paused gs pick:
// they would drop the commits it has left to apply.
func TestCommitContinueRefusesPausedPick(t *testing.T) {
	dir := bisectRepo(t)
	if err := gsstate.Write(dir, &gsstate.State{
		Kind:      gsstate.KindRebaseInProgress,
		Operation: gsstate.OpCommitInsert,
		Pick:      &gsstate.PickSnapshot{Commits: []string{"a", "b"}, Done: 1},
	}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, args := range [][]string{
		{"gs", "commit", "--continue"},
		{"gs", "commit", "--abort"},
		{"gs", "amend", "--continue"},
		{"gs", "amend", "--abort"},
	} {
		err := newCommand().Run(context.Background(), args)
		if err == nil || !strings.Contains(err.Error(), "gs pick --continue") {
			t.Errorf("%v: err = %v; want the gs pick hint", args, err)
		}
	}
	if st, err := gsstate.Read(dir); err != nil || st.Pick == nil {
		t.Fatalf("pick state lost: %+v, %v", st, err)
	}
}

func TestCherryPickPointsAtPick(t *testing.T) {
	err := newCommand().Run(context.Background(), []string{"gs", "cherry-pick", "abc"})
	if err == nil || !strings.Contains(err.Error(), "gs pick") {
		t.Fatalf("cherry-pick guidance = %v; want it to name gs pick", err)
	}
}
