package githubapp

import (
	"errors"
	"testing"
)

func TestSwapForwardsToTheProviderItHolds(t *testing.T) {
	s := NewSwap(disabledProvider{})
	if _, err := s.InstallURL("st"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled InstallURL = %v; want ErrDisabled", err)
	}
	local := &localProvider{root: t.TempDir(), setupURL: "https://gitstack.test/github/install/callback"}
	s.Set(local)
	if _, err := s.InstallURL("st"); err != nil {
		t.Fatalf("after Set, InstallURL = %v; want the local provider's answer", err)
	}
	if Current(s) != Provider(local) || Current(local) != Provider(local) {
		t.Errorf("Current does not unwrap to the held provider")
	}
}
