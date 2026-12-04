package push

import "testing"

// A push refused for an issue reference names the reference to take out,
// carries the server's code, and latches nothing: no sync repairs it, and
// the next push carries the fix.
func TestDiagnoseFixesRefused(t *testing.T) {
	for _, tc := range []struct {
		line, code string
	}{
		{"remote: error: --fixes X9: no issue tracker of this repo uses that prefix (its prefixes: #, I)", "issue_prefix_unknown"},
		{"remote: error: --fixes X9: this repo has no issue tracker", "issue_prefix_unknown"},
		{"remote: error: --fixes X9 is not a GitStack issue reference", "issue_ref_invalid"},
	} {
		stderr := tc.line + "\n" +
			"To https://gitstack.test/acme/site.git\n" +
			" ! [remote rejected] feat -> feat (pre-receive hook declined)\n" +
			"error: failed to push some refs to 'https://gitstack.test/acme/site.git'"
		d := Diagnose(stderr, "")
		if d == nil || d.Code != tc.code || !d.Transient {
			t.Fatalf("Diagnose(%q) = %+v; want code %s, transient", tc.line, d, tc.code)
		}
		if d.Next != "gs stack fixes remove X9   (then name the issue with a prefix the repo uses)" {
			t.Errorf("next = %q", d.Next)
		}
	}
}
