package views

import "testing"

func TestSourceHref(t *testing.T) {
	const sha = "a8ed4ad0b167add0c59c6cda6603fc615a42270e"
	for _, tc := range []struct{ commit, want string }{
		{sha, SourceRepo + "/tree/" + sha},
		{"unknown", SourceRepo},
		{"a8ed4ad", SourceRepo},
		{"", SourceRepo},
	} {
		if got := sourceHref(tc.commit); got != tc.want {
			t.Errorf("sourceHref(%q) = %q; want %q", tc.commit, got, tc.want)
		}
	}
}
