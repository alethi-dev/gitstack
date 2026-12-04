package render

import (
	"bytes"
	"testing"
)

func TestResolve_PlainDisablesColorAndTruncation(t *testing.T) {
	r := New(&bytes.Buffer{}, Options{Plain: true})
	if r.ID("R1") != "R1" {
		t.Fatal("plain must disable color")
	}
	if r.Width() != 0 {
		t.Fatalf("plain must disable truncation (width 0), got %d", r.Width())
	}
}

func TestResolve_JSONBeatsPlain(t *testing.T) {
	r := New(&bytes.Buffer{}, Options{Plain: true, JSON: true})
	if !r.JSON() {
		t.Fatal("json mode must win")
	}
}

func TestResolve_NonTTYBufferIsPlain(t *testing.T) {
	// a *bytes.Buffer is never a TTY → no color, no truncation
	r := New(&bytes.Buffer{}, Options{})
	if r.ID("R1") != "R1" {
		t.Fatal("non-tty must not color")
	}
}
