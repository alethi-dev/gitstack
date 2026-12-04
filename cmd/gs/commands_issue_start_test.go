package main

import "testing"

func TestIssueBranchName(t *testing.T) {
	for _, tc := range []struct{ ref, title, want string }{
		{"I3", "Refund webhook sends the original amount, not the refunded part", "i3-refund-webhook-sends-the-original-amount-not"},
		{"#12", "Login: 403 on retry!", "12-login-403-on-retry"},
		{"ENG-7", "Café crème", "eng-7-caf-cr-me"},
		{"I9", "", "i9"},
	} {
		if got := issueBranchName(tc.ref, tc.title); got != tc.want {
			t.Errorf("issueBranchName(%q, %q) = %q, want %q", tc.ref, tc.title, got, tc.want)
		}
		if got := issueBranchName(tc.ref, tc.title); len(got) > issueBranchMaxLen {
			t.Errorf("%q is longer than %d", got, issueBranchMaxLen)
		}
	}
}
