package refstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/tally"
	"github.com/oklog/ulid/v2"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

var (
	storeOnce sync.Once
	shared    *Store
	storeErr  error
)

// store is the package's Store, opened (and migrated) once.
func store(t *testing.T) *Store {
	t.Helper()
	url := pgtest.URL(t)
	storeOnce.Do(func() { shared, storeErr = Open(context.Background(), url) })
	if storeErr != nil {
		t.Fatal(storeErr)
	}
	return shared
}

// newRepo creates a fresh repo and returns its id.
func newRepo(t *testing.T, s *Store) string {
	t.Helper()
	id := ulid.Make().String()
	if err := s.CreateRepo(context.Background(), id, "main"); err != nil {
		t.Fatal(err)
	}
	return id
}

func lease(t *testing.T, s *Store, repo string) Lease {
	t.Helper()
	l, err := s.AcquireLease(context.Background(), repo, "server-a", DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func oid() string {
	var b [20]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func commit(t *testing.T, s *Store, l Lease, updates ...Update) CommitResult {
	t.Helper()
	res, err := s.Commit(context.Background(), CommitRequest{Lease: l, Updates: updates})
	if err != nil {
		t.Fatalf("commit %v: %v", updates, err)
	}
	return res
}

// rows reads every ref row of repo, tombstones included, as name=target@version.
func rows(t *testing.T, s *Store, repo string) []string {
	t.Helper()
	sn, err := s.Snapshot(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(context.Background())
	refs, err := sn.RefsSince(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range refs {
		out = append(out, fmt.Sprintf("%s=%s@%d", r.Name, short(r.Target), r.Version))
	}
	return out
}

func short(s string) string {
	if s == "" {
		return "-"
	}
	return s[:7]
}

func version(t *testing.T, s *Store, repo string) int64 {
	t.Helper()
	st, err := s.State(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	return st.Version
}

func TestMigrateIsIdempotent(t *testing.T) {
	s := store(t)
	for range 2 {
		if err := s.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCreateRepo(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	st, err := s.State(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != 0 || st.DefaultBranch != "main" || st.TombstoneHorizon != 0 || st.Deleted {
		t.Fatalf("new repo state %+v", st)
	}
	if err := s.CreateRepo(ctx, repo, "main"); !errors.Is(err, ErrRepoExists) {
		t.Fatalf("second create: %v", err)
	}
	if _, err := s.State(ctx, "no-such-repo"); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("missing repo: %v", err)
	}
	if err := s.CreateRepo(ctx, ulid.Make().String(), "refs/heads/main"); err == nil {
		t.Fatal("a full ref name was accepted as the default branch")
	}
}

// Rule 4 and the design's upsert: create, update and delete are
// compare-and-swaps, a delete leaves a tombstone, and a deleted ref can be
// created again (IS NOT DISTINCT FROM matches the tombstone's null).
func TestCommitCreateUpdateDeleteRecreate(t *testing.T) {
	s := store(t)
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a, b, c := oid(), oid(), oid()

	if r := commit(t, s, l, Update{Name: "refs/heads/main", New: a}); r.Version != 1 || !r.Changed {
		t.Fatalf("create: %+v", r)
	}
	commit(t, s, l, Update{Name: "refs/heads/main", Old: a, New: b})
	commit(t, s, l, Update{Name: "refs/heads/main", Old: b})
	if got, want := rows(t, s, repo), []string{"refs/heads/main=-@3"}; !slices.Equal(got, want) {
		t.Fatalf("after delete %v, want %v", got, want)
	}
	if r := commit(t, s, l, Update{Name: "refs/heads/main", New: c}); r.Version != 4 {
		t.Fatalf("recreate: %+v", r)
	}
	if got, want := rows(t, s, repo), []string{"refs/heads/main=" + c[:7] + "@4"}; !slices.Equal(got, want) {
		t.Fatalf("after recreate %v, want %v", got, want)
	}
	targets, err := s.StoredTargets(context.Background(), repo)
	if err != nil || !slices.Equal(targets, []string{c}) {
		t.Fatalf("stored targets %v %v", targets, err)
	}
}

// A stale old value is refused, never applied, and a refused transaction
// writes nothing at all: not the other refs, not its packs, not its
// pending row, and not the version bump.
func TestCommitRefusalWritesNothing(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a, b := oid(), oid()
	commit(t, s, l, Update{Name: "refs/heads/main", New: a})

	cases := map[string]Update{
		"stale old":           {Name: "refs/heads/main", Old: b, New: oid()},
		"create over a ref":   {Name: "refs/heads/main", New: b},
		"delete with old":     {Name: "refs/heads/main", Old: b},
		"update of a deleted": {Name: "refs/heads/gone", Old: a, New: b},
	}
	commit(t, s, l, Update{Name: "refs/heads/gone", New: a}, Update{Name: "refs/heads/x", New: a})
	commit(t, s, l, Update{Name: "refs/heads/gone", Old: a})
	before := rows(t, s, repo)
	v := version(t, s, repo)
	for name, bad := range cases {
		_, err := s.Commit(ctx, CommitRequest{
			Lease:   l,
			Updates: []Update{{Name: "refs/heads/other", New: a}, bad},
			Packs:   []Pack{{File: "p-" + name, Bytes: 1, Objects: 1}},
			Pending: &PendingPush{ID: ulid.Make().String(), Refs: []Update{bad}},
		})
		var moved *RefMovedError
		if !errors.As(err, &moved) || !errors.Is(err, ErrRefMoved) || moved.Name != bad.Name {
			t.Fatalf("%s: %v, want a RefMovedError for %s", name, err, bad.Name)
		}
	}
	if got := rows(t, s, repo); !slices.Equal(got, before) {
		t.Fatalf("refused commits changed rows\n got %v\nwant %v", got, before)
	}
	if got := version(t, s, repo); got != v {
		t.Fatalf("refused commits moved the version %d -> %d", v, got)
	}
	sn, _ := s.Snapshot(ctx, repo)
	defer sn.Close(ctx)
	if packs, _ := sn.LivePacks(ctx); len(packs) != 0 {
		t.Fatalf("refused commits recorded packs %v", packs)
	}
	if p, _ := s.PendingPushes(ctx, repo, -time.Hour); len(p) != 0 {
		t.Fatalf("refused commits recorded pending pushes %v", p)
	}
}

// Rule 4 when there is no row: an update that expects a value is refused
// (the upsert alone would insert), a create from absent goes through, and
// the answer is the same before and after the ref's tombstone is dropped.
func TestCommitAbsentRowNeedsAnAbsentOld(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a, b := oid(), oid()
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/never", Old: a, New: b}}}); !errors.Is(err, ErrRefMoved) {
		t.Fatalf("update of a ref with no row: %v, want ErrRefMoved", err)
	}
	if got := rows(t, s, repo); len(got) != 0 {
		t.Fatalf("refused update wrote %v", got)
	}
	if r := commit(t, s, l, Update{Name: "refs/heads/never", New: a}); !r.Changed {
		t.Fatalf("create from absent: %+v", r)
	}

	commit(t, s, l, Update{Name: "refs/heads/gone", New: a})
	commit(t, s, l, Update{Name: "refs/heads/gone", Old: a})
	stale := Update{Name: "refs/heads/gone", Old: a, New: b}
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{stale}}); !errors.Is(err, ErrRefMoved) {
		t.Fatalf("update of a tombstone: %v", err)
	}
	if _, err := s.DropTombstones(ctx, repo, version(t, s, repo)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{stale}}); !errors.Is(err, ErrRefMoved) {
		t.Fatalf("update of a dropped tombstone: %v", err)
	}
}

// Rule 5's fencing: only the repo's current, unexpired lease commits.
func TestCommitFencing(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	up := Update{Name: "refs/heads/main", New: oid()}

	if _, err := s.Commit(ctx, CommitRequest{Lease: Lease{RepoID: repo, Holder: "server-a", Epoch: 0}, Updates: []Update{up}}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("no lease held: %v", err)
	}
	old, err := s.AcquireLease(ctx, repo, "server-a", 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(ctx, CommitRequest{Lease: Lease{RepoID: repo, Holder: "server-b", Epoch: old.Epoch}, Updates: []Update{up}}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("another holder's name: %v", err)
	}
	// A server that paused past its expiry cannot commit, even before
	// anybody else takes the lease.
	time.Sleep(400 * time.Millisecond)
	if _, err := s.Commit(ctx, CommitRequest{Lease: old, Updates: []Update{up}}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("expired lease: %v", err)
	}
	// Once the lease is re-taken, even by the same server, the old
	// holding's epoch is stale.
	cur, err := s.AcquireLease(ctx, repo, "server-a", DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Epoch != old.Epoch+1 {
		t.Fatalf("epoch %d after %d", cur.Epoch, old.Epoch)
	}
	if _, err := s.Commit(ctx, CommitRequest{Lease: old, Updates: []Update{up}}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("old epoch: %v", err)
	}
	commit(t, s, cur, up)
}

// The Risks table: a line whose ref already holds its new value is done.
// git sends a packed ref's delete twice; the second must not fail.
func TestCommitDuplicateLineIsDone(t *testing.T) {
	s := store(t)
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a := oid()
	commit(t, s, l, Update{Name: "refs/heads/topic", New: a})
	first := commit(t, s, l, Update{Name: "refs/heads/topic", Old: a})
	again := commit(t, s, l, Update{Name: "refs/heads/topic", Old: a})
	if !first.Changed || again.Changed || again.Version != first.Version {
		t.Fatalf("first %+v, again %+v", first, again)
	}
	// A delete of a ref that never existed is done too.
	if r := commit(t, s, l, Update{Name: "refs/heads/never"}); r.Changed {
		t.Fatalf("delete of a missing ref: %+v", r)
	}
	// In a mixed transaction only the done line is dropped.
	r := commit(t, s, l, Update{Name: "refs/heads/topic", Old: a}, Update{Name: "refs/heads/new", New: a})
	if !r.Changed || r.Version != first.Version+1 {
		t.Fatalf("mixed: %+v", r)
	}
}

func TestCommitRecordsPacksAndPending(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a := oid()
	pushID := ulid.Make().String()
	res, err := s.Commit(ctx, CommitRequest{
		Lease:   l,
		Updates: []Update{{Name: "refs/heads/main", New: a}},
		Packs:   []Pack{{File: "abc-1", Bytes: 100, Objects: 3}, {File: "abc-2", Bytes: 50, Objects: 1}},
		Pending: &PendingPush{ID: pushID, Refs: []Update{{Name: "refs/heads/main", New: a}},
			Env: map[string]string{"GITSTACK_PUSHER_ULID": "01HZY3K7Q8W9X0V1T2S3R4P5N6"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sn, err := s.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	packs, err := sn.LivePacks(ctx)
	sn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []PackFile{{File: "abc-1", Seq: res.Version, Bytes: 100, Objects: 3}, {File: "abc-2", Seq: res.Version, Bytes: 50, Objects: 1}}
	if !slices.Equal(packs, want) {
		t.Fatalf("packs %v, want %v", packs, want)
	}
	pending, err := s.PendingPushes(ctx, repo, -time.Hour)
	if err != nil || len(pending) != 1 || pending[0].ID != pushID || pending[0].Refs[0].New != a ||
		pending[0].Env["GITSTACK_PUSHER_ULID"] != "01HZY3K7Q8W9X0V1T2S3R4P5N6" {
		t.Fatalf("pending %+v %v", pending, err)
	}
	if fresh, _ := s.PendingPushes(ctx, repo, time.Minute); len(fresh) != 0 {
		t.Fatalf("pending younger than a minute listed as old: %v", fresh)
	}
	if repos, err := s.PendingPushRepos(ctx, -time.Hour); err != nil || !slices.Contains(repos, repo) {
		t.Fatalf("repos with pending pushes %v %v, want %s among them", repos, err, repo)
	}
	if repos, _ := s.PendingPushRepos(ctx, time.Minute); slices.Contains(repos, repo) {
		t.Fatalf("a repo whose pending push is younger than a minute listed: %v", repos)
	}
	if err := s.DeletePendingPushes(ctx, Lease{RepoID: repo, Holder: "server-b", Epoch: l.Epoch}, []string{pushID}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("delete without the lease: %v", err)
	}
	if err := s.DeletePendingPushes(ctx, l, []string{pushID}); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.PendingPushes(ctx, repo, -time.Hour); len(left) != 0 {
		t.Fatalf("pending after delete: %v", left)
	}
}

func TestCommitRejectsBadInput(t *testing.T) {
	s := store(t)
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	for name, ups := range map[string][]Update{
		"empty":      nil,
		"HEAD":       {{Name: "HEAD", New: oid()}},
		"symref":     {{Name: "refs/remotes/origin/HEAD", New: "ref:refs/heads/main"}},
		"short oid":  {{Name: "refs/heads/x", New: "abc"}},
		"upper case": {{Name: "refs/heads/x", New: "ABCDEF0123456789ABCDEF0123456789ABCDEF01"}},
		"twice":      {{Name: "refs/heads/x", New: oid()}, {Name: "refs/heads/x", New: oid()}},
	} {
		if _, err := s.Commit(context.Background(), CommitRequest{Lease: l, Updates: ups}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDeletedRepoRefusesReadsAndWrites(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	commit(t, s, l, Update{Name: "refs/heads/main", New: oid()})
	if err := s.MarkDeleted(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/x", New: oid()}}}); !errors.Is(err, ErrRepoDeleted) {
		t.Fatalf("commit: %v", err)
	}
	if _, err := s.Snapshot(ctx, repo); !errors.Is(err, ErrRepoDeleted) {
		t.Fatalf("snapshot: %v", err)
	}
	if err := s.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcquireLease(ctx, repo, "server-a", DefaultLeaseTTL); !errors.Is(err, ErrRepoDeleted) {
		t.Fatalf("acquire: %v", err)
	}
	if err := s.Restore(ctx, repo); err != nil {
		t.Fatal(err)
	}
	l = lease(t, s, repo)
	commit(t, s, l, Update{Name: "refs/heads/x", New: oid()})
}

// Many goroutines sharing one lease race compare-and-swaps on one ref: the
// row lock serializes them, exactly one wins each value, and the version
// rises by one per winning commit.
func TestConcurrentCommitsSerialize(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	head := oid()
	commit(t, s, l, Update{Name: "refs/heads/main", New: head})

	var mu sync.Mutex
	chain := []string{head}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				mu.Lock()
				old := chain[len(chain)-1]
				mu.Unlock()
				next := oid()
				_, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/main", Old: old, New: next}}})
				if errors.Is(err, ErrRefMoved) {
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				chain = append(chain, next)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	got := rows(t, s, repo)
	want := fmt.Sprintf("refs/heads/main=%s@%d", chain[len(chain)-1][:7], len(chain))
	if len(got) != 1 || got[0] != want {
		t.Fatalf("after the race %v, want %s", got, want)
	}
}

// Sync step 2: a snapshot reads one moment even while commits land.
func TestSnapshotIsOneMoment(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a := oid()
	commit(t, s, l, Update{Name: "refs/heads/main", New: a})

	sn, err := s.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(ctx)
	// Lands after the snapshot began.
	if _, err := s.Commit(ctx, CommitRequest{Lease: l,
		Updates: []Update{{Name: "refs/heads/main", Old: a, New: oid()}, {Name: "refs/heads/new", New: oid()}},
		Packs:   []Pack{{File: "late", Bytes: 1, Objects: 1}}}); err != nil {
		t.Fatal(err)
	}
	if sn.State.Version != 1 {
		t.Fatalf("snapshot version %d", sn.State.Version)
	}
	refs, err := sn.LiveRefs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].Target != a {
		t.Fatalf("snapshot saw the later commit: %+v", refs)
	}
	if since, _ := sn.RefsSince(ctx, 1); len(since) != 0 {
		t.Fatalf("refs since 1 in the snapshot: %+v", since)
	}
	if packs, _ := sn.PacksSince(ctx, 0); len(packs) != 0 {
		t.Fatalf("snapshot saw the later pack: %+v", packs)
	}
}

func TestRefsSinceIncludesTombstones(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a, b := oid(), oid()
	commit(t, s, l, Update{Name: "refs/heads/a", New: a}, Update{Name: "refs/heads/b", New: b}) // v1
	commit(t, s, l, Update{Name: "refs/heads/a", Old: a})                                       // v2
	commit(t, s, l, Update{Name: "refs/heads/c", New: a})                                       // v3
	sn, err := s.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(ctx)
	since, _ := sn.RefsSince(ctx, 1)
	if len(since) != 2 || since[0] != (Ref{Name: "refs/heads/a", Version: 2}) || since[1].Name != "refs/heads/c" {
		t.Fatalf("since 1: %+v", since)
	}
	live, _ := sn.LiveRefs(ctx)
	if len(live) != 2 || live[0].Name != "refs/heads/b" || live[1].Name != "refs/heads/c" {
		t.Fatalf("live: %+v", live)
	}
}

// Compaction swaps packs for one that holds them all; a sync that needs a
// replaced pack downloads the replacement instead, once.
func TestPacksSinceFollowsReplacements(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	for i := range 4 { // v1..v4, one pack each: p1..p4
		if _, err := s.Commit(ctx, CommitRequest{Lease: l,
			Updates: []Update{{Name: fmt.Sprintf("refs/heads/b%d", i), New: oid()}},
			Packs:   []Pack{{File: fmt.Sprintf("p%d", i+1), Bytes: 1, Objects: 1}}}); err != nil {
			t.Fatal(err)
		}
	}
	// Compaction is a later stack; write its result by hand: p1+p2 into
	// c12 (seq 2), then c12+p3 into c123 (seq 3).
	for _, q := range []string{
		`INSERT INTO repo_packs (repo_id, file, seq, bytes, objects) VALUES ($1, 'c12', 2, 2, 2)`,
		`UPDATE repo_packs SET replaced_by = 'c12' WHERE repo_id = $1 AND file IN ('p1', 'p2')`,
		`INSERT INTO repo_packs (repo_id, file, seq, bytes, objects) VALUES ($1, 'c123', 3, 3, 3)`,
		`UPDATE repo_packs SET replaced_by = 'c123' WHERE repo_id = $1 AND file IN ('c12', 'p3')`,
	} {
		if _, err := s.pool.Exec(ctx, q, repo); err != nil {
			t.Fatal(err)
		}
	}
	sn, err := s.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(ctx)
	files := func(ps []PackFile, err error) []string {
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range ps {
			out = append(out, p.File)
		}
		return out
	}
	for after, want := range map[int64][]string{
		0: {"c123", "p4"},
		1: {"c123", "p4"},
		3: {"p4"},
		4: nil,
	} {
		if got := files(sn.PacksSince(ctx, after)); !slices.Equal(got, want) {
			t.Errorf("packs since %d = %v, want %v", after, got, want)
		}
	}
	if got := files(sn.LivePacks(ctx)); !slices.Equal(got, []string{"c123", "p4"}) {
		t.Errorf("live packs = %v", got)
	}
}

func TestDropTombstonesRaisesTheHorizon(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a := oid()
	commit(t, s, l, Update{Name: "refs/heads/a", New: a}, Update{Name: "refs/heads/b", New: a}) // v1
	commit(t, s, l, Update{Name: "refs/heads/a", Old: a})                                       // v2
	commit(t, s, l, Update{Name: "refs/heads/b", Old: a})                                       // v3
	if _, err := s.DropTombstones(ctx, repo, 4); err == nil {
		t.Fatal("drop past the repo's version accepted")
	}
	n, err := s.DropTombstones(ctx, repo, 2)
	if err != nil || n != 1 {
		t.Fatalf("drop: %d %v", n, err)
	}
	if got, want := rows(t, s, repo), []string{"refs/heads/b=-@3"}; !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
	st, _ := s.State(ctx, repo)
	if st.TombstoneHorizon != 2 || st.Version != 3 {
		t.Fatalf("state %+v", st)
	}
	// The horizon never moves back.
	if _, err := s.DropTombstones(ctx, repo, 1); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.State(ctx, repo); st.TombstoneHorizon != 2 {
		t.Fatalf("horizon moved back to %d", st.TombstoneHorizon)
	}
}

func TestSetDefaultBranch(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	v, err := s.SetDefaultBranch(ctx, l, "trunk")
	if err != nil || v != 1 {
		t.Fatalf("set: %d %v", v, err)
	}
	if st, _ := s.State(ctx, repo); st.DefaultBranch != "trunk" {
		t.Fatalf("state %+v", st)
	}
	if _, err := s.SetDefaultBranch(ctx, Lease{RepoID: repo, Holder: "server-b", Epoch: l.Epoch}, "x"); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("without the lease: %v", err)
	}
}

// A commit is four round trips to Postgres: BEGIN with the fencing lock,
// the compare with the sweep check, the version bump with the writes, and
// COMMIT. One that finds every update in place already is three. The
// budget may only go down.
func TestCommitRoundTrips(t *testing.T) {
	s := store(t)
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a := oid()
	req := CommitRequest{
		Lease:   l,
		Updates: []Update{{Name: "refs/heads/main", New: a}},
		Packs:   []Pack{{File: "rt-" + ulid.Make().String(), Bytes: 10, Objects: 1}},
		Pending: &PendingPush{ID: ulid.Make().String(), Refs: []Update{{Name: "refs/heads/main", New: a}}},
	}
	for _, want := range []struct {
		changed bool
		trips   int
	}{{true, 4}, {false, 3}} {
		ctx, totals := tally.With(context.Background())
		res, err := s.Commit(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if res.Changed != want.changed {
			t.Fatalf("Changed = %v, want %v", res.Changed, want.changed)
		}
		if n := totals.Count(tally.Postgres); n != int64(want.trips) {
			t.Errorf("a commit (changed %v) made %d round trips to Postgres, want %d", want.changed, n, want.trips)
		}
	}
	if got := rows(t, s, repo); len(got) != 1 {
		t.Fatalf("rows %v", got)
	}
}

// The state a lease's acquire returns is what State reads, a pending push
// included: a write's first sync takes it from there.
func TestAcquireLeaseStateIsTheRepoState(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a := oid()
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/main", New: a}},
		Pending: &PendingPush{ID: ulid.Make().String(), Refs: []Update{{Name: "refs/heads/main", New: a}}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}
	_, got, err := s.AcquireLeaseState(ctx, repo, "server-a", DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	want, err := s.State(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if got != want || !got.PendingPushes || got.Version == 0 {
		t.Fatalf("acquire's state %+v, State %+v", got, want)
	}
}

// LiveBytes is the live packs' bytes of a live repo (PackBytes), in one
// round trip with the repo's state: a deleted or unknown repo is refused
// as for State.
func TestLiveBytes(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/main", New: oid()}},
		Packs: []Pack{{File: "lb-1", Bytes: 100, Objects: 1}, {File: "lb-2", Bytes: 20, Objects: 1}}}); err != nil {
		t.Fatal(err)
	}
	tctx, totals := tally.With(ctx)
	n, err := s.LiveBytes(tctx, repo)
	if err != nil || n != 120 {
		t.Fatalf("LiveBytes = %d, %v; want 120", n, err)
	}
	if trips := totals.Count(tally.Postgres); trips != 1 {
		t.Errorf("LiveBytes made %d round trips, want 1", trips)
	}
	if want, err := s.PackBytes(ctx, repo); err != nil || want != n {
		t.Errorf("PackBytes = %d, %v; LiveBytes %d", want, err, n)
	}
	if _, err := s.LiveBytes(ctx, ulid.Make().String()); !errors.Is(err, ErrRepoNotFound) {
		t.Errorf("an unknown repo: %v, want ErrRepoNotFound", err)
	}
	if err := s.MarkDeleted(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LiveBytes(ctx, repo); !errors.Is(err, ErrRepoDeleted) {
		t.Errorf("a deleted repo: %v, want ErrRepoDeleted", err)
	}
}

// States is State for many repos in one round trip: a pending push
// included, a deleted repo as Deleted, and a repo the truth has no row
// for left out.
func TestStatesReadsManyReposInOneRoundTrip(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	plain, pending, deleted := newRepo(t, s), newRepo(t, s), newRepo(t, s)
	l := lease(t, s, pending)
	a := oid()
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/main", New: a}},
		Pending: &PendingPush{ID: ulid.Make().String(), Refs: []Update{{Name: "refs/heads/main", New: a}}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeleted(ctx, deleted); err != nil {
		t.Fatal(err)
	}
	unknown := ulid.Make().String()
	tctx, totals := tally.With(ctx)
	got, err := s.States(tctx, []string{plain, pending, deleted, unknown})
	if err != nil {
		t.Fatal(err)
	}
	if trips := totals.Count(tally.Postgres); trips != 1 {
		t.Errorf("States made %d round trips, want 1", trips)
	}
	if _, ok := got[unknown]; ok || len(got) != 3 {
		t.Errorf("States = %+v; want the three repos with rows", got)
	}
	for _, repo := range []string{plain, pending} {
		want, err := s.State(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		if got[repo] != want {
			t.Errorf("States[%s] = %+v, State %+v", repo, got[repo], want)
		}
	}
	if !got[pending].PendingPushes || got[plain].PendingPushes {
		t.Errorf("pending pushes: %+v, %+v", got[pending], got[plain])
	}
	if !got[deleted].Deleted || got[deleted].RepoID != deleted {
		t.Errorf("a deleted repo: %+v", got[deleted])
	}
	if none, err := s.States(tctx, nil); err != nil || len(none) != 0 {
		t.Errorf("States(nil) = %v, %v", none, err)
	}
}
