package ops

import (
	"context"
	"errors"
	"testing"
)

type fakeOpIDsLookup []string

func (f fakeOpIDsLookup) Recent(_ context.Context) ([]string, error) { return []string(f), nil }

func TestCheckUniqueAcceptsNewIDs(t *testing.T) {
	err := CheckUnique(context.Background(), []string{"01HV0000000000000000000003"}, fakeOpIDsLookup{
		"01HV0000000000000000000001",
		"01HV0000000000000000000002",
	})
	if err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestCheckUniqueRejectsCollision(t *testing.T) {
	err := CheckUnique(context.Background(), []string{"01HV0000000000000000000002"}, fakeOpIDsLookup{
		"01HV0000000000000000000001",
		"01HV0000000000000000000002",
	})
	if !errors.Is(err, ErrOpIDCollision) {
		t.Errorf("err = %v want ErrOpIDCollision", err)
	}
}

func TestCheckUniqueRejectsCollisionWithinIncoming(t *testing.T) {
	err := CheckUnique(context.Background(), []string{
		"01HV0000000000000000000001",
		"01HV0000000000000000000001",
	}, fakeOpIDsLookup{})
	if !errors.Is(err, ErrOpIDCollision) {
		t.Errorf("err = %v", err)
	}
}
