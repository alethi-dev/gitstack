package main

import (
	"bytes"
	"crypto/rand"
	"io"
	"net"
	"testing"
	"time"
)

// echoServer accepts connections and writes back what it reads.
func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

func dialProxy(t *testing.T, delay time.Duration) net.Conn {
	t.Helper()
	p, err := listenProxy("127.0.0.1:0", echoServer(t), delay)
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		_ = p.Close()
	})
	return c
}

func TestProxyPassesBytesIntact(t *testing.T) {
	for _, delay := range []time.Duration{0, 2 * time.Millisecond} {
		c := dialProxy(t, delay)
		want := make([]byte, 4<<20)
		_, _ = rand.Read(want)
		go func() { _, _ = c.Write(want) }()
		got := make([]byte, len(want))
		if _, err := io.ReadFull(c, got); err != nil {
			t.Fatalf("delay %s: read: %v", delay, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("delay %s: the bytes came back changed", delay)
		}
	}
}

func TestProxyDelaysEachWay(t *testing.T) {
	const delay = 25 * time.Millisecond
	c := dialProxy(t, delay)
	buf := make([]byte, 4)
	start := time.Now()
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	// The request waits once on the way in and the echo once on the way out.
	if rtt := time.Since(start); rtt < 2*delay || rtt > 2*delay+250*time.Millisecond {
		t.Fatalf("round trip took %s, want about %s", rtt, 2*delay)
	}
}

// A burst of chunks is delayed once, like a link's latency, not once per
// chunk.
func TestProxyDelaysABurstOnce(t *testing.T) {
	const delay = 30 * time.Millisecond
	const n = 10
	c := dialProxy(t, delay)
	start := time.Now()
	go func() {
		for range n {
			_, _ = c.Write([]byte{'x'})
			time.Sleep(2 * time.Millisecond)
		}
	}()
	if _, err := io.ReadFull(c, make([]byte, n)); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > n*delay/2 {
		t.Fatalf("%d chunks took %s; a delay per chunk in turn would take %s", n, took, n*2*delay)
	}
}
