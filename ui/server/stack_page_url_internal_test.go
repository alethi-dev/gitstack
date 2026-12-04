package server

import "testing"

func TestStackPageURL(t *testing.T) {
	t.Parallel()
	if got := stackPageURL("dev", "sandbox", "feature/x", "feature/x"); got != "/dev/sandbox/branches/feature%2Fx" {
		t.Errorf("owner branch = %q", got)
	}
	if got := stackPageURL("dev", "sandbox", "@01HPABCDEFGHJKMNPQRSTVWXYZ/fix", "@eve/fix"); got != "/dev/sandbox/stacks?q=%40eve%2Ffix" {
		t.Errorf("lane = %q; want the stacks page searched for it", got)
	}
}
