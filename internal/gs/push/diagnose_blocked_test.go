package push

import "testing"

// A push refused because the repo's maintainers blocked the pusher says so
// and sends them nowhere: no sync can repair it.
func TestDiagnoseBlocked(t *testing.T) {
	stderr := "remote: error: the maintainers of acme/site blocked you\n" +
		"To https://gitstack.test/acme/site.git\n" +
		" ! [remote rejected] fix -> refs/lanes/01HPABCDEFGHJKMNPQRSTVWXYZ/fix (pre-receive hook declined)\n" +
		"error: failed to push some refs to 'https://gitstack.test/acme/site.git'"
	d := Diagnose(stderr, "")
	if d == nil || d.Code != "blocked" || d.Msg != "the maintainers of acme/site blocked you" || d.Next != "" || d.Transient {
		t.Fatalf("Diagnose = %+v; want the block, code blocked, no next", d)
	}
}
