package views

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"
)

// TestOrgMembersList_FilterThreshold pins that the filter field appears
// only once the list is longer than orgMemberFilterMin.
func TestOrgMembersList_FilterThreshold(t *testing.T) {
	render := func(n int) string {
		t.Helper()
		d := OrgMembersData{Org: "acme"}
		for i := 0; i < n; i++ {
			d.Rows = append(d.Rows, OrgSettingsMember{Handle: "user" + strconv.Itoa(i), Role: "member", RoleOptions: []string{"admin", "member"}})
		}
		var buf bytes.Buffer
		if err := OrgMembersList(d).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		return buf.String()
	}
	if html := render(orgMemberFilterMin); strings.Contains(html, "data-settings-filter ") || strings.Contains(html, `aria-label="Filter members"`) {
		t.Errorf("%d members rendered the filter", orgMemberFilterMin)
	}
	html := render(orgMemberFilterMin + 1)
	for _, want := range []string{`aria-label="Filter members"`, `data-settings-filter-list="org-members"`, `hx-preserve="true"`, `>11 members</span>`} {
		if !strings.Contains(html, want) {
			t.Errorf("%d members missing %q", orgMemberFilterMin+1, want)
		}
	}
	// Every row carries the lowercased handle the filter matches on.
	if !strings.Contains(html, `data-settings-filter-key="user3"`) {
		t.Error("rows missing their filter key")
	}
}
