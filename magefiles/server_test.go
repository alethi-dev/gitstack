//go:build mage

package main

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestWaitHealthyOK(t *testing.T) {
	srv := httptest.NewServer(nil) // returns 404 but the port is listening
	defer srv.Close()
	port, _ := portFromListen(srv.Listener.Addr().String())
	if err := waitHealthy(context.Background(), port, "", 5*time.Second); err != nil {
		t.Fatalf("waitHealthy: %v", err)
	}
}

func TestWaitHealthyTimeout(t *testing.T) {
	// Port 1 is privileged and not listening in tests.
	err := waitHealthy(context.Background(), 1, "", 300*time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestPIDFileRoundTrip(t *testing.T) {
	f := filepath.Join(t.TempDir(), "server.pid")
	if err := writePID(f, 4321); err != nil {
		t.Fatal(err)
	}
	got, err := readPID(f)
	if err != nil {
		t.Fatal(err)
	}
	if got != 4321 {
		t.Errorf("pid = %d; want 4321", got)
	}
}
