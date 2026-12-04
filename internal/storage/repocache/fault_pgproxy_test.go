package repocache

import (
	"bytes"
	"context"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// pgProxy stands between a server's refstore and Postgres, so a scenario
// can take Postgres away at a chosen moment: refuse every connection (an
// outage), or drop one connection when it sends a chosen message, either
// before Postgres sees the message or after Postgres has answered it.
// Only refstore talks to Postgres (the storage-postgres lint rule), so
// the fault is injected on the wire, where a real outage happens.
type pgProxy struct {
	ln     net.Listener
	target string

	mu    sync.Mutex
	down  bool
	conns map[net.Conn]bool
	// drop is the armed fault, if any.
	drop *pgDrop
}

// pgDrop drops the connection that sends messages containing each of seq
// in turn: the drop fires on the one that contains the last.
type pgDrop struct {
	seq [][]byte
	// answered lets the message reach Postgres and waits for Postgres's
	// answer, which the client never gets: for a COMMIT, the transaction
	// committed and the client cannot know. Otherwise the connection is
	// cut before Postgres sees the message, and Postgres rolls the
	// transaction back.
	answered bool
	// thenDown takes Postgres away as the drop fires, until setDown(false):
	// the client's next connection is refused too.
	thenDown bool
	fired    chan struct{}
}

// pgCommit is the message pgx sends for tx.Commit (a simple-protocol
// query; its BEGIN reads "... read committed", which this does not
// match).
var pgCommit = []byte("commit\x00")

// pgRefWrite is the first statement of refstore.Commit's batch, sent
// after the version bump inside its transaction. The proxied store sends
// every statement's text (default_query_exec_mode=exec), where pgx would
// otherwise send a cached statement's text only once per connection.
var pgRefWrite = []byte("INSERT INTO repo_refs")

// pgMatchMax bounds the length of a message a drop matches.
const pgMatchMax = 64

// newPGProxy starts a proxy to the package's database and returns it
// with a refstore opened through it.
func newPGProxy(t *testing.T) (*pgProxy, *refstore.Store) {
	t.Helper()
	u, err := url.Parse(pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &pgProxy{ln: ln, target: u.Host, conns: map[net.Conn]bool{}}
	go p.serve()
	t.Cleanup(func() {
		ln.Close()
		p.cutAll()
	})
	u.Host = ln.Addr().String()
	q := u.Query()
	q.Set("default_query_exec_mode", "exec")
	u.RawQuery = q.Encode()
	refs, err := refstore.Open(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(refs.Close)
	return p, refs
}

func (p *pgProxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		down := p.down
		p.mu.Unlock()
		if down {
			c.Close()
			continue
		}
		go p.pipe(c)
	}
}

func (p *pgProxy) pipe(client net.Conn) {
	server, err := net.DialTimeout("tcp", p.target, 5*time.Second)
	if err != nil {
		client.Close()
		return
	}
	p.mu.Lock()
	p.conns[client], p.conns[server] = true, true
	p.mu.Unlock()
	var cutOnce sync.Once
	cut := func() {
		cutOnce.Do(func() {
			client.Close()
			server.Close()
			p.mu.Lock()
			delete(p.conns, client)
			delete(p.conns, server)
			p.mu.Unlock()
		})
	}
	// swallowing is set once an answered drop forwarded its message: the
	// next bytes Postgres sends are its answer, which the client never
	// gets. answer is closed when they arrive.
	var swallowing atomic.Bool
	answer := make(chan struct{})
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := server.Read(buf)
			if n > 0 && swallowing.Load() {
				close(answer)
				cut()
				return
			}
			if n > 0 {
				if _, werr := client.Write(buf[:n]); werr != nil {
					cut()
					return
				}
			}
			if err != nil {
				cut()
				return
			}
		}
	}()
	buf := make([]byte, 32<<10)
	// matched is how far along the armed drop's sequence this connection
	// is. tail keeps the end of what it sent since, so a message split
	// across two reads still matches.
	var (
		armed   *pgDrop
		matched int
		tail    []byte
	)
	for {
		n, err := client.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			var fire *pgDrop
			p.mu.Lock()
			if p.drop != armed {
				armed, matched, tail = p.drop, 0, nil
			}
			if armed != nil {
				window := append(tail, chunk...)
				want := armed.seq[matched]
				if i := bytes.Index(window, want); i >= 0 {
					window = window[i+len(want):]
					matched++
					if matched == len(armed.seq) {
						fire, p.drop = armed, nil
						if fire.thenDown {
							p.down = true
						}
					}
				}
				if keep := pgMatchMax - 1; len(window) > keep {
					window = window[len(window)-keep:]
				}
				tail = append([]byte(nil), window...)
			}
			p.mu.Unlock()
			switch {
			case fire != nil && !fire.answered:
				cut()
				if fire.thenDown {
					p.cutAll()
				}
				close(fire.fired)
				return
			case fire != nil:
				swallowing.Store(true)
				if _, werr := server.Write(chunk); werr == nil {
					select {
					case <-answer:
					case <-time.After(10 * time.Second):
					}
				}
				if fire.thenDown {
					p.cutAll()
				}
				cut()
				close(fire.fired)
				return
			}
			if _, werr := server.Write(chunk); werr != nil {
				cut()
				return
			}
		}
		if err != nil {
			cut()
			return
		}
	}
}

// dropOn arms a drop of the next connection that sends seq's messages in
// turn, and returns a channel closed once it fired.
func (p *pgProxy) dropOn(answered bool, seq ...[]byte) <-chan struct{} {
	return p.arm(&pgDrop{seq: seq, answered: answered})
}

// downOn is dropOn with Postgres then staying away (pgDrop.thenDown).
func (p *pgProxy) downOn(answered bool, seq ...[]byte) <-chan struct{} {
	return p.arm(&pgDrop{seq: seq, answered: answered, thenDown: true})
}

func (p *pgProxy) arm(d *pgDrop) <-chan struct{} {
	d.fired = make(chan struct{})
	p.mu.Lock()
	p.drop = d
	p.mu.Unlock()
	return d.fired
}

// setDown takes Postgres away (every open connection cut, every new one
// refused) or brings it back.
func (p *pgProxy) setDown(down bool) {
	p.mu.Lock()
	p.down = down
	p.mu.Unlock()
	if down {
		p.cutAll()
	}
}

func (p *pgProxy) cutAll() {
	p.mu.Lock()
	conns := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		conns = append(conns, c)
	}
	p.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

// awaitDrop waits for an armed drop to fire.
func awaitDrop(t *testing.T, fired <-chan struct{}) {
	t.Helper()
	select {
	case <-fired:
	case <-time.After(10 * time.Second):
		t.Fatal("the armed Postgres fault never fired")
	}
}
