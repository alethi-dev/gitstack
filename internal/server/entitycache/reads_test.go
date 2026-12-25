package entitycache_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"regexp"
	"slices"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// recorder is a pool that records the statements it runs, so a test
// can see which tables a cached lookup reads.
type recorder struct {
	mu      sync.Mutex
	queries []string
}

func (r *recorder) record(q string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queries = append(r.queries, q)
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.queries
	r.queries = nil
	return out
}

type recConnector struct {
	dsn string
	drv driver.Driver
	rec *recorder
}

// conn is the driver interfaces database/sql uses that the app pools'
// driver's (pgx's) connections implement.
type conn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.NamedValueChecker
}

func (c recConnector) Connect(context.Context) (driver.Conn, error) {
	cn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return recConn{conn: cn.(conn), rec: c.rec}, nil
}

func (c recConnector) Driver() driver.Driver { return c.drv }

type recConn struct {
	conn
	rec *recorder
}

func (c recConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.rec.record(q)
	return c.conn.QueryContext(ctx, q, args)
}

func (c recConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	c.rec.record(q)
	return c.conn.PrepareContext(ctx, q)
}

// openRecorder is a recording pool on the database of w's pools, through
// their driver.
func openRecorder(t *testing.T, w *world) (*sql.DB, *recorder) {
	t.Helper()
	rec := &recorder{}
	sqlDB := sql.OpenDB(recConnector{dsn: dbtest.URL(t, w.write), drv: w.write.Driver(), rec: rec})
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB, rec
}

var fromTable = regexp.MustCompile(`(?i)\b(?:from|join)\s+"?([a-z_]+)`)

// tablesRead are the tables the statements name after FROM or JOIN.
func tablesRead(queries []string) []string {
	var out []string
	for _, q := range queries {
		for _, m := range fromTable.FindAllStringSubmatch(q, -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
	slices.Sort(out)
	return out
}

// TestLookupsDeclareTheTablesTheyRead runs each cached lookup on a pool
// that records its statements and checks the lookup is dropped by a write
// to every table those statements read: a lookup whose store comes to read
// another table (a join added to a query) fails here until it names it.
func TestLookupsDeclareTheTablesTheyRead(t *testing.T) {
	w := newWorld(t)
	rec, r := openRecorder(t, w)
	c := entitycache.New(entitycache.Options{})
	us := users.Cached(users.NewPostgresStoreRW(rec, w.write), c)
	repos := registry.Cached(registry.NewPostgresStoreRW(rec, w.write), c)
	members := registry.CachedOrgMembers(registry.NewOrgMemberPostgresStoreRW(rec, w.write), c)
	orgs := registry.CachedOrgNamespaces(registry.NewOrgNamespacePostgresStoreRW(rec, w.write), c)
	resolver := billing.NewResolver(billing.NewStore(rec), true).Cached(c)

	for name, lookup := range map[string]func(context.Context){
		"users.ByULID":   func(ctx context.Context) { us.ByULID(ctx, w.bob) },
		"users.ByHandle": func(ctx context.Context) { us.ByHandle(ctx, "bob") },
		"users.ByULIDs": func(ctx context.Context) {
			_, _ = us.ByULIDs(ctx, []string{w.alice, w.bob, "01NOSUCHUSER0000000000000"})
		},
		"users.ByHandle, a miss":          func(ctx context.Context) { us.ByHandle(ctx, "nobody") },
		"registry.Get":                    func(ctx context.Context) { repos.Get(ctx, "acme", "app") },
		"registry.ByGitHubRepoID":         func(ctx context.Context) { repos.ByGitHubRepoID(ctx, 77) },
		"registry.MembershipsFor":         func(ctx context.Context) { members.MembershipsFor(ctx, w.bob) },
		"registry.ListByOrg":              func(ctx context.Context) { members.ListByOrg(ctx, "acme") },
		"registry.OrgNamespace.ByHandle":  func(ctx context.Context) { orgs.ByHandle(ctx, "acme") },
		"billing.Effective, an org":       func(ctx context.Context) { resolver.Effective(ctx, "acme") },
		"billing.Effective, a user":       func(ctx context.Context) { resolver.Effective(ctx, "alice") },
		"billing.Effective, no namespace": func(ctx context.Context) { resolver.Effective(ctx, "nobody") },
	} {
		c.Flush()
		r.take()
		lookup(request())
		tables := tablesRead(r.take())
		if len(tables) == 0 {
			t.Errorf("%s read nothing on a cold cache", name)
			continue
		}
		lookup(request())
		if q := r.take(); len(q) != 0 {
			t.Errorf("%s read again on a warm cache: %v", name, q)
		}
		for _, table := range tables {
			if !slices.Contains(entitycache.Tables, table) {
				t.Errorf("%s reads %s, which is not a cached table (entitycache.Tables)", name, table)
				continue
			}
			c.Wrote(table)
			lookup(request())
			if q := r.take(); len(q) == 0 {
				t.Errorf("%s reads %s, but a write to it left the lookup cached: add it to the lookup's Reads", name, table)
			}
		}
	}
}
