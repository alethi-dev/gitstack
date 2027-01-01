package gitcaches

import "testing"

func TestClearRunsEveryRegisteredCache(t *testing.T) {
	var a, b int
	Register(func() { a++ })
	Register(func() { b++ })
	Clear()
	Clear()
	if a != 2 || b != 2 {
		t.Fatalf("cleared %d and %d times, want 2 and 2", a, b)
	}
}
