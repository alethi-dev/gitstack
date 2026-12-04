package gitcmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
)

// LeaseTokenEnv is the variable that carries an operation's write lease
// token to the reference-transaction hook. Command sets it on every git
// process started under a context that holds a lease (WithLease); BaseEnv
// drops any inherited copy, so a token reaches the hook only that way.
// The hook refuses a ref transaction without one (rule 6 of
// docs/design/2026-10-17-cloud-storage.md).
const LeaseTokenEnv = "GITSTACK_LEASE_TOKEN"

// CommandIDEnv carries a fresh id per git command started under a write
// lease. Its child processes and hooks inherit it, so the commit step can
// tell which transactions one git process made: gc and pack-refs send one
// transaction per ref they touch, and the delete cap counts per process.
const CommandIDEnv = "GITSTACK_GIT_COMMAND"

func newCommandID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// Lease is an operation's hold on a repo's write lease, as the git runner
// sees it.
type Lease interface {
	// Token names the holding to the hook handler.
	Token() string
	// Err is non-nil once the lease is lost. Command then builds a command
	// that fails to start with this error: the operation stops at its
	// next git command instead of being killed in the middle of one.
	Err() error
	// HooksDir is the folder whose reference-transaction hook hands the
	// operation's ref changes to the commit step, and which holds every
	// other stub the write paths run (pre-receive, post-receive). Command
	// points core.hooksPath at it, and at nothing else: an explicit
	// HooksDir that differs fails the command, and only HooksOff turns
	// hooks off.
	HooksDir() string
}

type leaseKey struct{}

// WithLease returns ctx carrying l, so every git process Command starts
// under it carries l's token.
func WithLease(ctx context.Context, l Lease) context.Context {
	return context.WithValue(ctx, leaseKey{}, l)
}

// LeaseFrom returns the lease ctx carries, or nil.
func LeaseFrom(ctx context.Context) Lease {
	l, _ := ctx.Value(leaseKey{}).(Lease)
	return l
}

// refuser is a Lease that keeps why the commit step refused one of its
// ref transactions (repocache.Write).
type refuser interface{ Refusal() error }

// HookRefusal returns, and forgets, the reason the commit step gave for
// the last ref transaction it refused under the write lease ctx carries:
// nil with no lease, or with no refusal since the last call. git reports
// every refusal only as "ref updates aborted by hook"; this says which
// (it matches refstore.ErrRefMoved for a compare-and-swap the truth
// refused). A caller that reads it after a git command calls it once
// before too, so an earlier command's refusal is not taken for its own.
func HookRefusal(ctx context.Context) error {
	if r, ok := LeaseFrom(ctx).(refuser); ok {
		return r.Refusal()
	}
	return nil
}
