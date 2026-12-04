package storageview

import (
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/health"
)

// noteReading: the streak counts from the first down reading and starts
// over after an up one; the window counts down readings of the last
// StorageDownWindow, in a row or not, so flapping storage reaches the
// alarm and an old outage leaves the window.
func TestNoteReading(t *testing.T) {
	var sh View
	t0 := time.Now()
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	if s, n := sh.noteReading(false, at(0)); s != 0 || n != 0 {
		t.Fatalf("up: %s %d", s, n)
	}
	if s, n := sh.noteReading(true, at(1)); s != 0 || n != 1 {
		t.Fatalf("first down reading: %s %d", s, n)
	}
	if s, n := sh.noteReading(true, at(4)); s != 3*time.Minute || n != 2 {
		t.Fatalf("still down: %s %d", s, n)
	}
	if s, n := sh.noteReading(false, at(5)); s != 0 || n != 2 {
		t.Fatalf("back up: %s %d", s, n)
	}

	// Down every other minute: never five in a row, five in the window.
	var flap View
	n := 0
	for m := range 10 {
		_, n = flap.noteReading(m%2 == 0, at(m))
	}
	alarms := health.Storage{DownReadings: n}.Alarms()
	if n != 5 || len(alarms) != 1 || alarms[0] != health.AlarmStorageDown {
		t.Fatalf("flapping: %d down readings, alarms %v", n, alarms)
	}
	// Fifteen minutes of up readings later, the window is clear.
	for m := 10; m <= 25; m++ {
		_, n = flap.noteReading(false, at(m))
	}
	if n != 0 {
		t.Fatalf("after 15 minutes up: %d", n)
	}
}
