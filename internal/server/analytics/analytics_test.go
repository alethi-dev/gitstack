package analytics

import (
	"testing"

	"github.com/posthog/posthog-go"
)

// fakeEnqueuer records messages. It implements the package's narrow
// enqueuer interface, not the full posthog.Client.
type fakeEnqueuer struct {
	msgs   []posthog.Message
	closed bool
}

func (f *fakeEnqueuer) Enqueue(m posthog.Message) error { f.msgs = append(f.msgs, m); return nil }
func (f *fakeEnqueuer) Close() error                    { f.closed = true; return nil }

func TestDisabledClientIsSafe(t *testing.T) {
	var c *Client // nil receiver must not panic
	c.Capture("u1", "evt", nil)
	if c.Enabled() {
		t.Error("nil client reports Enabled")
	}
	if err := c.Close(); err != nil {
		t.Error(err)
	}

	c = New("", "https://us.i.posthog.com") // empty key → disabled
	if c.Enabled() {
		t.Error("empty-key client reports Enabled")
	}
	c.Capture("u1", "evt", map[string]any{"k": "v"})
}

func TestCaptureEnqueues(t *testing.T) {
	f := &fakeEnqueuer{}
	c := &Client{ph: f, key: "phc_x", host: "https://us.i.posthog.com"}
	c.Capture("u1", "repo_created", map[string]any{"ns": "joel"})
	if len(f.msgs) != 1 {
		t.Fatalf("msgs = %d, want 1", len(f.msgs))
	}
	cap, ok := f.msgs[0].(posthog.Capture)
	if !ok {
		t.Fatalf("msg type %T", f.msgs[0])
	}
	if cap.DistinctId != "u1" || cap.Event != "repo_created" {
		t.Errorf("got %+v", cap)
	}
}

func TestCaptureSkipsEmptyDistinctID(t *testing.T) {
	f := &fakeEnqueuer{}
	c := &Client{ph: f, key: "phc_x"}
	c.Capture("", "evt", nil)
	if len(f.msgs) != 0 {
		t.Errorf("captured with empty distinct id")
	}
}

func TestCloseClosesEnqueuer(t *testing.T) {
	f := &fakeEnqueuer{}
	c := &Client{ph: f, key: "phc_x"}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if !f.closed {
		t.Error("Close did not reach the enqueuer")
	}
}

func TestGetters(t *testing.T) {
	c := New("phc_x", "https://us.i.posthog.com")
	if !c.Enabled() || c.Key() != "phc_x" || c.Host() != "https://us.i.posthog.com" {
		t.Errorf("getters: enabled=%v key=%q host=%q", c.Enabled(), c.Key(), c.Host())
	}
	if err := c.Close(); err != nil {
		t.Error(err)
	}
}
