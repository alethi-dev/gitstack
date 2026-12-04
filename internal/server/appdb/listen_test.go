package appdb

import (
	"context"
	"errors"
	"net"
	neturl "net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/entitycache"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// cacheEvents is an EntityCache that reports each call on a channel:
// "wrote <table>", "suspend" or "resume".
type cacheEvents chan string

func (c cacheEvents) Wrote(table string) { c <- "wrote " + table }
func (c cacheEvents) Suspend()           { c <- "suspend" }
func (c cacheEvents) Resume()            { c <- "resume" }

// next is the next call, failing t if none comes within a few seconds.
func (c cacheEvents) next(t *testing.T) string {
	t.Helper()
	select {
	case e := <-c:
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("no call on the cache")
		return ""
	}
}

func (c cacheEvents) expect(t *testing.T, want ...string) {
	t.Helper()
	for _, w := range want {
		if got := c.next(t); got != w {
			t.Fatalf("cache call %q; want %q", got, w)
		}
	}
}

// quiet fails t if the cache hears anything for a moment.
func (c cacheEvents) quiet(t *testing.T) {
	t.Helper()
	select {
	case e := <-c:
		t.Fatalf("unexpected cache call %q", e)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestListenEntityCache runs the listener against the baseline on the
// local Postgres: it starts suspended and resumes once it listens; a
// committed write to a cached table drops that table, once a statement,
// and a rolled back one drops nothing; a table the cache does not read
// sends no notice; and when its connection is cut it suspends at once,
// reconnects, and resumes with an empty cache.
func TestListenEntityCache(t *testing.T) {
	ctx := context.Background()
	url := pgtest.Fresh(t)
	pg, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close(ctx)
	up, err := baselineUp()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(ctx, up); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pg.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	events := make(cacheEvents, 64)
	pids := make(chan uint32, 4)
	lctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- ListenEntityCache(lctx, url, events, ListenOptions{
			MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
			// Pings between every step: the connection keeps working
			// across the waits that time out.
			Keepalive: 20 * time.Millisecond,
			Listening: func(pid uint32) { pids <- pid },
		})
	}()
	events.expect(t, "suspend", "resume")
	pid := <-pids

	exec(`INSERT INTO users (ulid, handle) VALUES ('U1', 'alice'), ('U2', 'bob')`)
	events.expect(t, "wrote users")
	exec(`UPDATE users SET display_name = 'x'`)
	events.expect(t, "wrote users")
	// One notice a table a transaction, however many statements.
	exec(`BEGIN; UPDATE users SET display_name = 'y'; UPDATE users SET display_name = 'z'; INSERT INTO org_namespaces (handle, github_owner, created_by_ulid) VALUES ('acme', 'acme', 'U1'); COMMIT`)
	got := map[string]bool{events.next(t): true, events.next(t): true}
	if !got["wrote users"] || !got["wrote org_namespaces"] {
		t.Fatalf("a transaction writing two tables: %v", got)
	}
	exec(`BEGIN; DELETE FROM users WHERE ulid = 'U2'; ROLLBACK`)
	exec(`INSERT INTO feedback (id, kind, title) VALUES ('F1', 'bug', 'b')`)
	events.quiet(t)

	// The notices are the trigger's only effect: it writes no row.
	var versions int
	if err := pg.QueryRow(ctx, `SELECT count(*) FROM entity_cache_versions`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 0 {
		t.Errorf("entity_cache_versions holds %d rows; the trigger should write none", versions)
	}

	// Cut the listen connection: the cache stops serving at once, and
	// serves again, emptied, once a new connection listens.
	var cut bool
	if err := pg.QueryRow(ctx, `SELECT pg_terminate_backend($1)`, int32(pid)).Scan(&cut); err != nil || !cut {
		t.Fatalf("terminate the listener's backend: %v, %v", cut, err)
	}
	events.expect(t, "suspend", "resume")
	if again := <-pids; again == pid {
		t.Fatalf("listening on the same backend %d after it was cut", pid)
	}
	exec(`DELETE FROM users WHERE ulid = 'U2'`)
	events.expect(t, "wrote users")

	stop()
	events.expect(t, "suspend")
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("ListenEntityCache returned %v; want context.Canceled", err)
	}
}

// TestListenChannels: the listen connection also listens on the channels
// in ListenOptions, hands each only its own notices, and calls Listening
// after the cache resumes, the first time and again after the connection
// was cut.
func TestListenChannels(t *testing.T) {
	ctx := context.Background()
	url := pgtest.Fresh(t)
	pg, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close(ctx)

	// One channel for the cache and both channels' calls, so their order
	// shows.
	calls := make(cacheEvents, 64)
	pids := make(chan uint32, 4)
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_ = ListenEntityCache(lctx, url, calls, ListenOptions{
			MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
			Channels: []Channel{
				{Name: "first", Notified: func(p string) { calls <- "first " + p }, Listening: func() { calls <- "first listening" }},
				{Name: "second", Notified: func(p string) { calls <- "second " + p }},
			},
			Listening: func(pid uint32) { pids <- pid },
		})
	}()
	calls.expect(t, "suspend", "resume", "first listening")
	pid := <-pids

	notify := func(channel, payload string) {
		t.Helper()
		if _, err := pg.Exec(ctx, `SELECT pg_notify($1, $2)`, channel, payload); err != nil {
			t.Fatal(err)
		}
	}
	notify("first", "a")
	calls.expect(t, "first a")
	notify("second", "b")
	calls.expect(t, "second b")
	notify(EntityCacheChannel, "users")
	calls.expect(t, "wrote users")
	notify("nobody", "c")
	calls.quiet(t)

	if _, err := pg.Exec(ctx, `SELECT pg_terminate_backend($1)`, int32(pid)); err != nil {
		t.Fatal(err)
	}
	calls.expect(t, "suspend", "resume", "first listening")
	<-pids
	notify("first", "d")
	calls.expect(t, "first d")
}

// TestListenEntityCacheWaitsForPostgres: while Postgres cannot be reached
// the cache stays suspended, and the listener keeps trying until ctx ends.
func TestListenEntityCacheWaitsForPostgres(t *testing.T) {
	events := make(cacheEvents, 64)
	ctx, stop := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer stop()
	err := ListenEntityCache(ctx, "postgres://nobody@127.0.0.1:1/none?connect_timeout=1", events,
		ListenOptions{MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ListenEntityCache = %v; want the deadline", err)
	}
	close(events)
	for e := range events {
		if e != "suspend" {
			t.Fatalf("cache call %q while Postgres was unreachable; want only suspends", e)
		}
	}
}

// freezer is a TCP proxy to Postgres that can stop passing bytes, as a
// connection does when its peer vanishes without a reset.
type freezer struct {
	ln     net.Listener
	frozen atomic.Bool
}

func newFreezer(t *testing.T, upstream string) *freezer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	f := &freezer{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", upstream)
			if err != nil {
				_ = c.Close()
				continue
			}
			go f.pipe(c, u)
			go f.pipe(u, c)
		}
	}()
	return f
}

// pipe copies from src to dst, dropping what it reads while frozen.
func (f *freezer) pipe(dst, src net.Conn) {
	defer dst.Close()
	defer src.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 && !f.frozen.Load() {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// TestListenEntityCacheKeepalive: a listen connection that stops
// answering, with no error to say so, fails its keepalive ping; the cache
// is suspended, and resumed once a new connection listens.
func TestListenEntityCacheKeepalive(t *testing.T) {
	ctx := context.Background()
	raw := pgtest.Fresh(t)
	u, err := neturl.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	f := newFreezer(t, u.Host)
	u.Host = f.ln.Addr().String()

	events := make(cacheEvents, 64)
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_ = ListenEntityCache(lctx, u.String(), events, ListenOptions{
			MinBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond,
			Keepalive: 50 * time.Millisecond, PingTimeout: 100 * time.Millisecond,
		})
	}()
	events.expect(t, "suspend", "resume")
	time.Sleep(200 * time.Millisecond) // a few keepalives that answer
	events.quiet(t)

	f.frozen.Store(true)
	events.expect(t, "suspend")
	f.frozen.Store(false)
	events.expect(t, "resume")
}

// TestListenerResumesASuspendedCache drives a real cache: built Suspended,
// as the db node builds it for the listener, it serves nothing until the
// listener listens, and then drops what a notified write changed.
func TestListenerResumesASuspendedCache(t *testing.T) {
	ctx := context.Background()
	url := pgtest.Fresh(t)
	pg, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close(ctx)
	up, err := baselineUp()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(ctx, up); err != nil {
		t.Fatal(err)
	}
	c := entitycache.New(entitycache.Options{Suspended: true})
	var loads atomic.Int32
	lookup := entitycache.Lookup[string]{
		Key: entitycache.Key{Kind: "test", ID: "u"}, Reads: entitycache.Of(entitycache.Users),
		Clone: func(s string) string { return s },
		Load:  func() (string, bool) { loads.Add(1); return "v", true },
	}
	read := func() { entitycache.Load(reqmemo.With(ctx), c, lookup) }
	read()
	read()
	if loads.Load() != 2 {
		t.Fatalf("loads = %d before the listener listened; want every read to load", loads.Load())
	}

	listening := make(chan uint32, 1)
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_ = ListenEntityCache(lctx, url, c, ListenOptions{Listening: func(pid uint32) { listening <- pid }})
	}()
	<-listening
	read()
	read()
	if loads.Load() != 3 {
		t.Fatalf("loads = %d once listening; want one more, then kept", loads.Load())
	}
	if _, err := pg.Exec(ctx, `INSERT INTO users (ulid, handle) VALUES ('U1', 'alice')`); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for loads.Load() == 3 && time.Now().Before(deadline) {
		read()
		time.Sleep(10 * time.Millisecond)
	}
	if loads.Load() != 4 {
		t.Fatalf("loads = %d after a write to users; want the value dropped by the notice", loads.Load())
	}
}
