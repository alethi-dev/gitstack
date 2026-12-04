package server

import (
	"context"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestOrgSettingsErrCode pins the sentinel→code mapping the redirect carries
// in ?err=, and that every code renders a dedicated banner message (falling
// through to the generic message would hide what actually went wrong).
func TestOrgSettingsErrCode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{namespace.ErrLastOwner, "last_owner"},
		{namespace.ErrOwnerRoleRequired, "owner_required"},
		{namespace.ErrNotOrgManager, "owner_required"},
		{namespace.ErrInvalidOrgRole, "bad_role"},
		{namespace.ErrAlreadyOrgMember, "member_exists"},
		{registry.ErrOrgMemberNotFound, "member_not_found"},
		{namespace.ErrConcurrentModification, "concurrent_change"},
		{fmt.Errorf("wrapped: %w", namespace.ErrConcurrentModification), "concurrent_change"},
	}
	for _, tc := range cases {
		if got := orgSettingsErrCode(context.Background(), tc.err); got != tc.want {
			t.Errorf("orgSettingsErrCode(%v) = %q; want %q", tc.err, got, tc.want)
		}
	}

	generic := orgSettingsErrMessage("some_unknown_code")
	for _, tc := range cases {
		if tc.want == "" {
			continue
		}
		msg := orgSettingsErrMessage(tc.want)
		if msg == "" || msg == generic {
			t.Errorf("orgSettingsErrMessage(%q) = %q; want a dedicated banner message", tc.want, msg)
		}
	}
	if msg := orgSettingsErrMessage("concurrent_change"); msg != "Membership changed concurrently. Try again." {
		t.Errorf("concurrent_change banner = %q", msg)
	}
}
