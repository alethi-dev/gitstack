package main

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

// delayProxy forwards TCP connections to upstream and holds every chunk
// it reads for delay before writing it on, in each direction, so a round
// trip through it costs about two delays more, as a network hop would.
// Chunks are queued, not slept on one at a time: a burst of chunks is
// delayed once, the way a link's latency works, not once per chunk.
type delayProxy struct {
	upstream string
	delay    time.Duration
	ln       net.Listener
	wg       sync.WaitGroup
}

// listenProxy starts a proxy on addr ("127.0.0.1:0" picks a port).
func listenProxy(addr, upstream string, delay time.Duration) (*delayProxy, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	p := &delayProxy{upstream: upstream, delay: delay, ln: ln}
	p.wg.Add(1)
	go p.serve()
	return p, nil
}

// Addr is the address the proxy listens on.
func (p *delayProxy) Addr() string { return p.ln.Addr().String() }

// Close stops accepting and waits for the open connections to finish.
func (p *delayProxy) Close() error {
	err := p.ln.Close()
	p.wg.Wait()
	return err
}

func (p *delayProxy) serve() {
	defer p.wg.Done()
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			p.handle(c)
		}()
	}
}

func (p *delayProxy) handle(client net.Conn) {
	defer client.Close()
	up, err := net.Dial("tcp", p.upstream)
	if err != nil {
		return
	}
	defer up.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{}, 2)
	go func() { delayCopy(ctx, up, client, p.delay); done <- struct{}{} }()
	go func() { delayCopy(ctx, client, up, p.delay); done <- struct{}{} }()
	// Either side closing ends the connection: Postgres clients do not
	// half-close.
	<-done
	cancel()
	_ = client.Close()
	_ = up.Close()
	<-done
}

type chunk struct {
	b   []byte
	due time.Time
}

// delayCopy copies src to dst, writing each chunk delay after it was
// read. It returns when src ends, a write fails or ctx is done.
func delayCopy(ctx context.Context, dst io.Writer, src io.Reader, delay time.Duration) {
	q := make(chan chunk, 256)
	go func() {
		defer close(q)
		for {
			buf := make([]byte, 32<<10)
			n, err := src.Read(buf)
			if n > 0 {
				select {
				case q <- chunk{buf[:n], time.Now().Add(delay)}:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	for c := range q {
		if wait := time.Until(c.due); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return
			}
		}
		if _, err := dst.Write(c.b); err != nil {
			return
		}
	}
}
