package githubapp

import "testing"

func TestMirrorDepthNilSafe(t *testing.T) {
	var m *Mirror
	if got := m.Depth(); got != 0 {
		t.Errorf("nil Mirror Depth() = %d, want 0", got)
	}
}

func TestMirrorDepthSumsPendingAcrossQueues(t *testing.T) {
	m := &Mirror{queues: map[string]*mirrorQueue{
		"a/x": {pending: []*queuedPush{{}, {}}},
		"a/y": {pending: []*queuedPush{{}}},
		"a/z": {}, // idle queue, no pending
	}}
	if got := m.Depth(); got != 3 {
		t.Errorf("Depth() = %d, want 3", got)
	}
}
