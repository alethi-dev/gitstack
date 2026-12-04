// Package appdb is the listener that keeps the entity cache and the
// session store current with the app tables on Postgres
// (docs/design/2026-10-30-app-tables-to-postgres.md): every write to a
// cached table notifies EntityCacheChannel, and every server hears it.
// The same connection listens on the other channels servers talk on
// (ListenOptions.Channels), such as the live-update events.
package appdb

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// listenConnectTimeout bounds each dial of the listen connection, as
// db.Connect bounds the pools'.
const listenConnectTimeout = 2 * time.Second

// EntityCacheChannel is the channel the baseline's entity_cache_bump
// trigger notifies, with the written table's name as the payload.
const EntityCacheChannel = "entity_cache"

// EntityCache is what the listener keeps current: entitycache.Cache, and
// the sessions store (sessions.Store), which drops its copies on a
// sessions notice.
type EntityCache interface {
	// Wrote drops what the cache holds from table.
	Wrote(table string)
	// Suspend drops everything and reads the database for every lookup
	// until Resume.
	Suspend()
	// Resume drops everything and serves from the cache again.
	Resume()
}

// Caches is several EntityCaches kept current by one listener, each told
// of every call in order.
type Caches []EntityCache

func (cs Caches) Wrote(table string) {
	for _, c := range cs {
		c.Wrote(table)
	}
}

func (cs Caches) Suspend() {
	for _, c := range cs {
		c.Suspend()
	}
}

func (cs Caches) Resume() {
	for _, c := range cs {
		c.Resume()
	}
}

// Channel is one more Postgres channel the listen connection listens on,
// beside EntityCacheChannel.
type Channel struct {
	// Name is the Postgres channel.
	Name string
	// Notified gets each notice's payload. The listener calls it inline,
	// between notices, so it must not wait on anything.
	Notified func(payload string)
	// Listening, when set, runs each time the connection starts listening,
	// the first time and after every reconnect: notices sent while it did
	// not listen were never heard, and this is the moment to make up for
	// them.
	Listening func()
}

// Notifier returns a function that sends a payload on channel through
// pool, with pg_notify outside any transaction, so every listener hears it
// at once.
func Notifier(pool *sql.DB, channel string) func(ctx context.Context, payload string) error {
	return func(ctx context.Context, payload string) error {
		_, err := pool.ExecContext(ctx, "SELECT pg_notify($1, $2)", channel, payload)
		return err
	}
}

// ListenOptions tune ListenEntityCache; the zero value is production's
// apart from Channels, which the caller fills.
type ListenOptions struct {
	// Channels are the other channels to listen on.
	Channels []Channel
	// MinBackoff and MaxBackoff bound the wait between reconnects, which
	// doubles from MinBackoff after each failure; 0 is 100ms and 5s.
	MinBackoff, MaxBackoff time.Duration
	// Keepalive is how long the listener waits for a notice before it
	// pings its connection, and PingTimeout how long the ping may take
	// before the connection counts as lost; 0 is 30s and 10s. A
	// connection that stops answering (a half-open TCP connection, a
	// proxy that dropped it) would otherwise wait forever while the cache
	// serves values it hears nothing about.
	Keepalive, PingTimeout time.Duration
	// Listening, when set, is called with the listen connection's backend
	// pid each time it starts listening, after the cache resumed (tests
	// terminate it to drop the connection).
	Listening func(pid uint32)
}

// ListenEntityCache keeps cache current with the app tables on Postgres,
// for as long as ctx lives, and returns ctx's error. It holds a connection
// of its own to databaseURL listening on EntityCacheChannel, where the
// baseline's triggers notify each write's table in the write's
// transaction, so every server hears every commit, made by any server or
// process, and drops what it held from that table.
//
// A notice missed is a stale value kept, so the cache serves only while
// the connection listens: it is suspended (emptied, and every lookup reads
// the database) from the start and whenever the connection drops, and
// resumed (emptied again, since writes made while nobody listened were not
// heard) once a new connection listens. Waiting for a notice, it pings the
// connection every Keepalive, and a ping that fails counts as a drop. A
// server's own writes clear its cache as they return (db.WatchWrites); the
// notices are for everyone else's, so with several servers a request sees
// every write this server finished before it started, and another
// server's write once its notice arrives.
//
// The same connection listens on each of o.Channels, hands each its
// notices, and calls each one's Listening every time it starts listening.
//
// Build the cache Suspended (entitycache.Options) when this will run, so
// no request is served from it before the listener first listens.
//
// The db node runs it for the process's life beside the cache it builds
// (entitycache.Open; docs/design/2026-10-30-app-tables-to-postgres.md, the
// switch).
func ListenEntityCache(ctx context.Context, databaseURL string, cache EntityCache, o ListenOptions) error {
	if o.MinBackoff <= 0 {
		o.MinBackoff = 100 * time.Millisecond
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = 5 * time.Second
	}
	if o.Keepalive <= 0 {
		o.Keepalive = 30 * time.Second
	}
	if o.PingTimeout <= 0 {
		o.PingTimeout = 10 * time.Second
	}
	cache.Suspend()
	backoff := o.MinBackoff
	for {
		err := listenOnce(ctx, databaseURL, cache, o, func() { backoff = o.MinBackoff })
		cache.Suspend()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.WarnContext(ctx, "entity cache: listen connection lost; reading the database until it is back",
			"err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, o.MaxBackoff)
	}
}

// listenOnce connects, listens, resumes the cache and applies notices until
// the connection fails or ctx ends. listening runs once it listens.
func listenOnce(ctx context.Context, databaseURL string, cache EntityCache, o ListenOptions, listening func()) error {
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		// pgx's parse errors leave the password out.
		return fmt.Errorf("database URL: %w", err)
	}
	// A dial that hangs must not hold the cache suspended past what the
	// pools allow a connection.
	if cfg.ConnectTimeout == 0 || cfg.ConnectTimeout > listenConnectTimeout {
		cfg.ConnectTimeout = listenConnectTimeout
	}
	// One such session a server: the usage ping counts the servers by it.
	cfg.RuntimeParams["application_name"] = db.AppNameListener
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{EntityCacheChannel}.Sanitize()); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	handlers := make(map[string]func(string), len(o.Channels))
	for _, ch := range o.Channels {
		if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{ch.Name}.Sanitize()); err != nil {
			return fmt.Errorf("listen %s: %w", ch.Name, err)
		}
		handlers[ch.Name] = ch.Notified
	}
	// Writes committed before LISTEN took effect were never notified to
	// this connection: drop everything, then serve. The other channels
	// missed theirs too.
	cache.Resume()
	for _, ch := range o.Channels {
		if ch.Listening != nil {
			ch.Listening()
		}
	}
	listening()
	if o.Listening != nil {
		o.Listening(conn.PgConn().PID())
	}
	for {
		wctx, cancel := context.WithTimeout(ctx, o.Keepalive)
		n, err := conn.WaitForNotification(wctx)
		cancel()
		switch {
		case err == nil && n.Channel == EntityCacheChannel:
			cache.Wrote(n.Payload)
		case err == nil:
			if h := handlers[n.Channel]; h != nil {
				h(n.Payload)
			}
		case ctx.Err() != nil:
			return ctx.Err()
		case pgconn.Timeout(err):
			// Quiet for a while: make sure the connection still answers.
			pctx, cancel := context.WithTimeout(ctx, o.PingTimeout)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				return fmt.Errorf("keepalive ping: %w", err)
			}
		default:
			return err
		}
	}
}
