package repostate

import (
	"errors"
	"testing"
)

func TestRecoveryErrFormat(t *testing.T) {
	err := RecoveryErr("rebase in progress at R2", "gs commit --continue")
	got := err.Error()
	want := "rebase in progress at R2\n  next: gs commit --continue"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRecoveryErrIsTypeAssertable(t *testing.T) {
	err := RecoveryErr("x", "y")
	var re *Recovery
	if !errors.As(err, &re) {
		t.Fatal("RecoveryErr should be type-assertable to *Recovery via errors.As")
	}
	if re.Next != "y" {
		t.Fatalf("Next = %q want %q", re.Next, "y")
	}
}

func TestRecoveryErrNoNext(t *testing.T) {
	err := RecoveryErr("something broke", "")
	if got := err.Error(); got != "something broke" {
		t.Fatalf("got %q want %q", got, "something broke")
	}
}
