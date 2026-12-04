package config

import (
	"slices"
	"testing"
)

func TestParseAdminAccounts(t *testing.T) {
	ids, ulids, err := ParseAdminAccounts([]string{
		"github:42", "user:01ARZ3NDEKTSV4RRFFQ69G5FAV", "github:7", "user:01bx5zzkbkactav9wevgemmvrz",
	})
	if err != nil {
		t.Fatalf("ParseAdminAccounts: %v", err)
	}
	if !slices.Equal(ids, []int64{42, 7}) {
		t.Errorf("github ids = %v; want [42 7]", ids)
	}
	// A ULID is case-insensitive; users store it uppercase.
	if want := []string{"01ARZ3NDEKTSV4RRFFQ69G5FAV", "01BX5ZZKBKACTAV9WEVGEMMVRZ"}; !slices.Equal(ulids, want) {
		t.Errorf("user ulids = %v; want %v", ulids, want)
	}
	for _, bad := range []string{
		"joel", "github:", "github:joel", "github:0", "github:-3", "google:123",
		"user:", "user:joel", "user:01ARZ3NDEKTSV4RRFFQ69G5FA", "user:01ARZ3NDEKTSV4RRFFQ69G5FAVX",
		"user:01ARZ3NDEKTSV4RRFFQ69G5FAU", // U is not Crockford base32
		"handle:joel", "ulid:01ARZ3NDEKTSV4RRFFQ69G5FAV",
	} {
		if _, _, err := ParseAdminAccounts([]string{bad}); err == nil {
			t.Errorf("ParseAdminAccounts(%q) accepted a malformed entry", bad)
		}
	}
}
