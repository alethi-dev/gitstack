//go:build mage

package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A run that finds every slot held waits, says who holds them, and gets a
// slot once one is released.
func TestTakeTestSlotWaitsForAFreeSlot(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	var out strings.Builder
	first, err := takeTestSlot(ctx, dir, 2, "run one", &out, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	second, err := takeTestSlot(ctx, dir, 2, "run two", &out, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("a free slot printed %q", out.String())
	}

	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := takeTestSlot(short, dir, 2, "run three", &out, time.Millisecond); err == nil {
		t.Fatal("a third run got a slot while both were held")
	}
	for _, want := range []string{"waiting for a test slot", "run one", "run two"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("waiting message %q lacks %q", out.String(), want)
		}
	}

	out.Reset()
	got := make(chan func(), 1)
	go func() {
		release, err := takeTestSlot(ctx, dir, 2, "run four", &out, time.Millisecond)
		if err != nil {
			t.Error(err)
		}
		got <- release
	}()
	time.Sleep(20 * time.Millisecond)
	first()
	select {
	case release := <-got:
		release()
	case <-time.After(5 * time.Second):
		t.Fatal("a released slot was never taken")
	}
	second()
}
