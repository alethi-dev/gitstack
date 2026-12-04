package gitcmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type fakeLease struct {
	token string
	err   error
	hooks string
}

func (l fakeLease) Token() string    { return l.token }
func (l fakeLease) Err() error       { return l.err }
func (l fakeLease) HooksDir() string { return l.hooks }

func leaseEnv(cmdEnv []string) []string {
	var out []string
	for _, kv := range cmdEnv {
		if len(kv) >= len(LeaseTokenEnv) && kv[:len(LeaseTokenEnv)] == LeaseTokenEnv {
			out = append(out, kv)
		}
	}
	return out
}

// The token reaches git only through the context: an inherited copy is
// dropped, a context without a lease adds none.
func TestLeaseTokenRidesInTheContext(t *testing.T) {
	t.Setenv(LeaseTokenEnv, "ambient")
	plain := Command(context.Background(), Options{}, "version")
	if got := leaseEnv(plain.Env); len(got) != 0 {
		t.Fatalf("no lease in the context, env carries %v", got)
	}
	ctx := WithLease(context.Background(), fakeLease{token: "tok-1", hooks: t.TempDir()})
	cmd := Command(ctx, Options{}, "version")
	if got := leaseEnv(cmd.Env); !slices.Equal(got, []string{LeaseTokenEnv + "=tok-1"}) {
		t.Fatalf("lease env %v", got)
	}
	if err := cmd.Run(); err != nil {
		t.Fatalf("git with a live lease: %v", err)
	}
}

// A lost lease stops the operation at its next git command, which then
// never starts.
func TestLostLeaseStopsTheNextCommand(t *testing.T) {
	t.Parallel()
	lost := errors.New("lease lost")
	ctx := WithLease(context.Background(), fakeLease{token: "tok", err: lost, hooks: "/srv/hooks"})
	cmd := Command(ctx, Options{}, "version")
	if err := cmd.Run(); !errors.Is(err, lost) {
		t.Fatalf("run: %v, want the lease error", err)
	}
	if cmd.Process != nil {
		t.Fatal("git started under a lost lease")
	}
}

// hooksPath is the core.hooksPath a command was built with.
func hooksPath(t *testing.T, args []string) string {
	t.Helper()
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, "core.hooksPath="); ok && i > 0 && args[i-1] == "-c" {
			return v
		}
	}
	t.Fatalf("no core.hooksPath in %v", args)
	return ""
}

// Rule 6 by default: under a lease, hooks run from the lease's folder and
// no other. HooksOff opts out; an explicit folder that differs fails the
// command, since its ref changes would reach only the cache. gc,
// pack-refs, repack and maintenance never run a hook (rule 7), however
// the command line spells them.
func TestHooksUnderALease(t *testing.T) {
	t.Parallel()
	leased := WithLease(context.Background(), fakeLease{token: "tok", hooks: "/srv/commit-step"})
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		opts    Options
		args    []string
		want    string
		wantErr string
	}{
		{"no lease", context.Background(), Options{}, []string{"update-ref", "refs/heads/x", "HEAD"}, os.DevNull, ""},
		{"no lease, explicit dir", context.Background(), Options{Hooks: HooksEnabled, HooksDir: "/srv/receive"}, []string{"receive-pack", "."}, "/srv/receive", ""},
		{"lease default", leased, Options{}, []string{"update-ref", "refs/heads/x", "HEAD"}, "/srv/commit-step", ""},
		{"lease opt-out", leased, Options{Hooks: HooksOff}, []string{"update-ref", "--stdin"}, os.DevNull, ""},
		{"lease, its own dir", leased, Options{Hooks: HooksEnabled, HooksDir: "/srv/commit-step/"}, []string{"receive-pack", "."}, "/srv/commit-step", ""},
		{"lease, another dir", leased, Options{Hooks: HooksEnabled, HooksDir: "/srv/receive"}, []string{"receive-pack", "."}, os.DevNull, "only the lease's"},
		{"gc under a lease", leased, Options{}, []string{"gc"}, os.DevNull, ""},
		{"gc past global options", leased, Options{}, []string{"--no-pager", "-C", "/x", "-c", "a.b=c", "--git-dir=/y", "gc", "--auto"}, os.DevNull, ""},
		{"pack-refs enabled", leased, Options{Hooks: HooksEnabled, HooksDir: "/srv/receive"}, []string{"pack-refs", "--all"}, os.DevNull, ""},
		{"repack", leased, Options{}, []string{"repack", "-d"}, os.DevNull, ""},
		{"maintenance", context.Background(), Options{Hooks: HooksEnabled, HooksDir: "/srv/x"}, []string{"maintenance", "run"}, os.DevNull, ""},
		{"unknown option under a lease", leased, Options{}, []string{"--frobnicate", "gc"}, os.DevNull, "cannot tell the git subcommand"},
		{"no subcommand under a lease", leased, Options{}, []string{"-c", "a.b=c"}, os.DevNull, "cannot tell the git subcommand"},
	} {
		cmd := Command(tc.ctx, tc.opts, tc.args...)
		if got := hooksPath(t, cmd.Args); got != tc.want {
			t.Errorf("%s: core.hooksPath=%s, want %s", tc.name, got, tc.want)
		}
		switch {
		case tc.wantErr == "" && cmd.Err != nil:
			t.Errorf("%s: command error %v", tc.name, cmd.Err)
		case tc.wantErr != "" && (cmd.Err == nil || !strings.Contains(cmd.Err.Error(), tc.wantErr)):
			t.Errorf("%s: command error %v, want %q", tc.name, cmd.Err, tc.wantErr)
		}
	}
	// A lease with no hooks folder fails closed.
	cmd := Command(WithLease(context.Background(), fakeLease{token: "tok"}), Options{}, "version")
	if err := cmd.Run(); err == nil || !strings.Contains(err.Error(), "no hooks folder") {
		t.Fatalf("lease without a hooks folder: %v", err)
	}
}

func TestSubcommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
		ok   bool
	}{
		{[]string{"gc"}, "gc", true},
		{[]string{"--no-pager", "gc"}, "gc", true},
		{[]string{"-C", "/x", "pack-refs", "--all"}, "pack-refs", true},
		{[]string{"-c", "k=v", "--git-dir", "/r", "update-ref", "-d", "x"}, "update-ref", true},
		{[]string{"--git-dir=/r", "--work-tree=/w", "-P", "log"}, "log", true},
		{[]string{"--exec-path=/bin", "repack"}, "repack", true},
		{[]string{"--frobnicate", "gc"}, "", false},
		{[]string{"--frob=1", "gc"}, "", false},
		{[]string{"-c"}, "", false},
		{nil, "", false},
	} {
		got, ok := Subcommand(tc.args)
		if got != tc.want || ok != tc.ok {
			t.Errorf("Subcommand(%q) = %q %v, want %q %v", tc.args, got, ok, tc.want, tc.ok)
		}
	}
}

// Every leased git command gets its own command id; an unleased one none.
func TestLeasedCommandsGetAnID(t *testing.T) {
	t.Parallel()
	ids := func(env []string) []string {
		var out []string
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, CommandIDEnv+"="); ok {
				out = append(out, v)
			}
		}
		return out
	}
	if got := ids(Command(context.Background(), Options{}, "version").Env); len(got) != 0 {
		t.Fatalf("unleased command ids %v", got)
	}
	leased := WithLease(context.Background(), fakeLease{token: "tok", hooks: "/h"})
	a, b := ids(Command(leased, Options{}, "version").Env), ids(Command(leased, Options{}, "version").Env)
	if len(a) != 1 || len(b) != 1 || a[0] == b[0] || a[0] == "" {
		t.Fatalf("leased command ids %v %v, want one fresh id each", a, b)
	}
}

// Rule 7, against real git: gc and pack-refs run through Command with a
// reference-transaction hook configured, under a lease, and the hook never
// runs. Run with the hook, the same gc would send a delete line for every
// loose ref (internal/gitbehavior TestGCSendsPackedRefsThenADeletePerLooseRef).
func TestHousekeepingNeverRunsTheHook(t *testing.T) {
	t.Parallel()
	hooks := t.TempDir()
	log := filepath.Join(t.TempDir(), "log")
	script := "#!/bin/sh\necho \"$1\" >> " + log + "\ncat >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(t.TempDir(), "r.git")
	rawGit(t, "", "init", "--quiet", "--bare", bare)
	blob := rawGit(t, "x\n", "--git-dir", bare, "hash-object", "-w", "--stdin")
	tree := rawGit(t, "100644 blob "+blob+"\tx\n", "--git-dir", bare, "mktree")
	c := rawGit(t, "", "--git-dir", bare, "commit-tree", tree, "-m", "x")
	for _, ref := range []string{"refs/heads/main", "refs/heads/a", "refs/gitstack/x"} {
		rawGit(t, "", "--git-dir", bare, "update-ref", ref, c)
	}
	ctx := WithLease(context.Background(), fakeLease{token: "tok", hooks: hooks})
	for _, args := range [][]string{{"pack-refs", "--all"}, {"gc", "--quiet"}, {"repack", "-adq"}} {
		if out, err := Command(ctx, Options{GitDir: bare, Hooks: HooksEnabled, HooksDir: hooks}, args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	if b, err := os.ReadFile(log); err == nil {
		t.Fatalf("housekeeping ran the hook:\n%s", b)
	}
	// The control: an ordinary leased write does run it.
	if out, err := Command(ctx, Options{GitDir: bare}, "update-ref", "refs/heads/b", c).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "refs/heads/b") {
		t.Fatalf("a leased update-ref did not reach the hook: %q", b)
	}
}
