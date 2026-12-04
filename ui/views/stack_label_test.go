package views

import (
	"context"
	"testing"
)

// A lane reads @handle/branch by the request's lane owners, and by the
// ULID when its owner is gone or the request names no owners.
func TestStackLabel(t *testing.T) {
	const owner = "01HPABCDEFGHJKMNPQRSTVWXYZ"
	asked := 0
	ctx := WithLaneOwners(context.Background(), func(ulid string) string {
		asked++
		if ulid == owner {
			return "eve"
		}
		return ""
	})
	for key, want := range map[string]string{
		"feature/x":                       "feature/x",
		"@" + owner + "/fix-typo":         "@eve/fix-typo",
		"@" + owner + "/other":            "@eve/other",
		"@01HPZZZZZZZZZZZZZZZZZZZZZZ/fix": "@01HPZZZZZZZZZZZZZZZZZZZZZZ/fix",
		"@not-a-lane":                     "@not-a-lane",
	} {
		if got := StackLabel(ctx, key); got != want {
			t.Errorf("StackLabel(%q) = %q; want %q", key, got, want)
		}
	}
	if asked != 2 {
		t.Errorf("owners looked up %d times; want once each, 2", asked)
	}
	if got := StackLabel(context.Background(), "@"+owner+"/fix"); got != "@"+owner+"/fix" {
		t.Errorf("without lane owners = %q; want the ULID", got)
	}
}
