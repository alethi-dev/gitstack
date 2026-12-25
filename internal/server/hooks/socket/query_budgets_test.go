package socket

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/entitycache/entitycachetest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/internal/tally"
	"github.com/alethi-dev/gitstack/internal/tally/tallytest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// pushBudgets are the queries a push of a two-review stack makes in its
// hooks, wired as the hook node wires them (the user, repo and org member
// stores and the plan resolver memoized per hook, over the entity cache),
// and with the lookups memoized only (GITSTACK_ENTITY_CACHE=off).
//
// THE BUDGETS MAY ONLY GO DOWN. Each is the count measured once the
// per-request memo was in, lowered with the batched reads of fixes 3 to 7,
// then with the entity cache (docs/design/2026-10-24-storage-performance.md,
// fixes 1 and 2, fixes 3 to 7 and the entity cache as built). They were
// raised once, on 2026-11-16, when the test moved from the volume to the
// storage core (Joel's one-time re-baseline; that design's "The query
// budgets on the core"). A change that needs one higher comes with a note
// in that design saying why.
//
// On the core, pre-receive compares the pushed refs' old values with the
// truth's rows (+1, repo_refs), and post-receive deletes the push's
// pending-push row under the lease (+4: begin, the lease's repo_state row,
// the delete, commit) while its meter write moves after the push's write,
// out of the hook (-1).
const (
	preReceiveBudget  = 10
	postReceiveBudget = 18

	// With the cache: the process's first push, on a cold cache, then the
	// pusher's next push. Each is one lower than before the app tables
	// moved to Postgres: the cache's version read went.
	preReceiveColdBudget  = 10
	postReceiveColdBudget = 17
	preReceiveWarmBudget  = 7
	postReceiveWarmBudget = 17
)

// pushWiring is how countPush's hooks read the app lookups.
type pushWiring int

const (
	pushPlain pushWiring = iota
	pushMemo
	// pushCached is the hook node's: the memo over the entity cache.
	pushCached
)

func (w pushWiring) String() string { return [...]string{"plain", "memo", "memo and cache"}[w] }

// countPush pushes a new branch with a two-review manifest through both
// hooks and returns each hook's total queries. The push runs as the
// transport runs one on the storage core: under the repo's write, its
// objects in the write's cache, pre-receive, receive-pack's ref
// transaction through the commit step, then post-receive. Memoized, it
// runs strict: a query a hook repeats with the same arguments fails t.
// With the cache, the same pusher then pushes a second branch, whose
// hooks' counts are warmPre and warmPost. It swaps the process's repolock
// backend, so t must not be parallel.
func countPush(t *testing.T, wiring pushWiring) (pre, post, warmPre, warmPost int64) {
	t.Helper()
	f := newMeterFixture(t, 0, false)
	pusher, _ := ulid.New()
	if err := f.deps.users.Add(context.Background(), users.User{ULID: pusher, Handle: "pat", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.SetGrant(context.Background(), "acme", "proj", pusher, registry.RoleWrite, pusher); err != nil {
		t.Fatal(err)
	}
	memoized := wiring != pushPlain
	f.rewire(func(d *pushPathDeps) {
		d.orgMembers = registry.NewOrgMemberPostgresStore(f.db)
		if wiring == pushCached {
			cache := entitycachetest.Start(t, f.db)
			d.repos, d.users, d.resolver = registry.Cached(d.repos, cache), users.Cached(d.users, cache), d.resolver.Cached(cache)
			d.orgMembers = registry.CachedOrgMembers(d.orgMembers, cache)
		}
		if memoized {
			d.repos, d.users, d.resolver = registry.Memoized(d.repos), users.Memoized(d.users), d.resolver.Memoized()
			d.orgMembers = registry.MemoizedOrgMembers(d.orgMembers)
		}
	})
	repo := repotest.RepoID("acme", "proj")
	core := repocachetest.New(t, repocachetest.Options{})
	core.Store(t, repo.ID, f.bare)
	core.Use(t)
	rp := "git -c core.hooksPath=" + refTxHooks(t, core) + " -c receive.autogc=false -c gc.auto=0 -c maintenance.auto=false receive-pack"

	hook := func(name string, run func(context.Context) Response) int64 {
		ctx, totals := tally.With(context.Background())
		if memoized {
			ctx, totals = tallytest.Strict(context.Background())
		}
		if out := run(ctx); out.ExitCode != 0 {
			t.Fatalf("%s exit %d: %s", name, out.ExitCode, out.Stderr)
		}
		if memoized {
			tallytest.NoRepeats(t, name, totals)
		}
		n := totals.Count(tally.Postgres)
		t.Logf("%s, %s: %d queries", wiring, name, n)
		return n
	}
	git := func(cmd *exec.Cmd) string {
		t.Helper()
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", cmd.Args, err)
		}
		return strings.TrimSpace(string(out))
	}
	// push pushes branch, a new history of one commit a review.
	push := func(branch string, reviews ...string) (pre, post int64) {
		ctx := context.Background()
		w, err := core.Manager.BeginWrite(ctx, repo.ID, repocache.WriteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		dir := w.Dir()
		f.git("checkout", "--orphan", branch)
		var rows []manifest.ManifestRow
		var tip string
		for _, id := range reviews {
			tip = f.commit(t, branch+"-"+id+".txt", id)
			rows = append(rows, manifest.ManifestRow{ReviewID: id, TipSHA: tip})
			storetest.HandOut(t, dir, id)
		}
		// The push's objects reach the cache, as receive-pack's quarantine
		// holds them for the hooks.
		fetch := exec.Command("git", "--git-dir", dir, "fetch", "--quiet", "--no-tags", f.work, branch)
		fetch.Env = gitcmd.BaseEnv()
		git(fetch)
		body, err := json.Marshal(&manifest.Manifest{Branch: branch, BranchTip: tip, Reviews: rows})
		if err != nil {
			t.Fatal(err)
		}
		var blob string
		for _, gitDir := range []string{dir, filepath.Join(f.work, ".git")} {
			hash := exec.Command("git", "--git-dir", gitDir, "hash-object", "-w", "--stdin")
			hash.Stdin = bytes.NewReader(body)
			blob = git(hash)
		}
		manifestRef := "refs/gitstack/branches/" + branch + "/manifest"
		env := map[string]string{gitcmd.LeaseTokenEnv: w.Token(), PusherULIDEnv: pusher, PushTokenEnv: newULID(t)}
		for _, kv := range RepoEnv(repo) {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		req := Request{RepoPath: dir, GitEnv: env, Updates: []Update{
			{Old: zeroSHA, New: tip, Ref: "refs/heads/" + branch},
			{Old: zeroSHA, New: blob, Ref: manifestRef},
		}}
		pre = hook(branch+" pre-receive", func(ctx context.Context) Response { return f.preReceive(t, ctx, req) })
		// receive-pack's ref transaction, through the commit step.
		rpush := exec.Command("git", "-C", f.work, "push", "--atomic", "--porcelain", "--receive-pack="+rp, dir,
			branch+":refs/heads/"+branch, blob+":"+manifestRef)
		rpush.Env = append(gitcmd.BaseEnv(), repocache.ReceivePackEnv+"=1")
		for k, v := range env {
			rpush.Env = append(rpush.Env, k+"="+v)
		}
		git(rpush)
		post = hook(branch+" post-receive", func(ctx context.Context) Response { return f.postReceive(t, ctx, req) })
		if err := w.End(ctx); err != nil {
			t.Fatal(err)
		}
		PublishAfterWrite(ctx, w.Token())
		return pre, post
	}
	pre, post = push("feature", "R1", "R2")
	if wiring == pushCached {
		// The pusher's next push, with the lookups the first one made
		// kept: the steady state.
		warmPre, warmPost = push("second", "R3", "R4")
	}
	return pre, post, warmPre, warmPost
}

// TestQueryBudgetsPush holds a push's hooks to their query budgets, memo
// only and with the entity cache under it. The same push with neither is
// logged beside them, for the design's before and after.
func TestQueryBudgetsPush(t *testing.T) {
	// Each wiring's push in a test of its own: its core's repo, acme/proj
	// by its fixed id, is gone when it ends.
	var plainPre, plainPost, pre, post, cachedPre, cachedPost, warmPre, warmPost int64
	t.Run("plain", func(t *testing.T) { plainPre, plainPost, _, _ = countPush(t, pushPlain) })
	t.Run("memo", func(t *testing.T) { pre, post, _, _ = countPush(t, pushMemo) })
	t.Run("cached", func(t *testing.T) { cachedPre, cachedPost, warmPre, warmPost = countPush(t, pushCached) })
	if t.Failed() {
		return
	}
	for _, c := range []struct {
		name             string
		got, was, budget int64
	}{
		{"pre-receive", pre, plainPre, preReceiveBudget},
		{"post-receive", post, plainPost, postReceiveBudget},
		// The cache takes the lookups it serves and adds no read.
		{"pre-receive, cold cache", cachedPre, pre, preReceiveColdBudget},
		{"post-receive, cold cache", cachedPost, post, postReceiveColdBudget},
		{"pre-receive, warm cache", warmPre, pre, preReceiveWarmBudget},
		{"post-receive, warm cache", warmPost, post, postReceiveWarmBudget},
	} {
		if c.got > c.budget {
			t.Errorf("%s: %d queries; the budget is %d", c.name, c.got, c.budget)
		}
		if c.got > c.was {
			t.Errorf("%s: %d queries, more than %d", c.name, c.got, c.was)
		}
	}
}
