package gitserver

import (
	"context"
	"io"
)

// Transport serves git's smart-HTTP protocol. The app keeps
// authentication, plan gates, request decoding and concurrency limits;
// the git side runs upload-pack and receive-pack, including the hooks,
// the push gate and the push-state repair that precedes a push.
type Transport interface {
	// AdvertiseRefs writes the ref advertisement for req.Service.
	AdvertiseRefs(ctx context.Context, req TransportRequest, w io.Writer) error
	// UploadPack answers a fetch or clone: wants and haves in, pack out.
	UploadPack(ctx context.Context, req TransportRequest, in io.Reader, out io.Writer) error
	// ReceivePack applies a push. Before accepting it the git side calls
	// Callbacks.AuthorizePush with the branch moves.
	ReceivePack(ctx context.Context, req ReceivePackRequest, in io.Reader, out io.Writer) (PushResult, error)
	// RepoExists answers ErrRepoNotFound when the git side holds no repo by
	// that ID, so the app can refuse a clone or push before it waits for a
	// concurrency slot.
	RepoExists(ctx context.Context, repo RepoID) error
}

// TransportRequest identifies one protocol exchange.
type TransportRequest struct {
	Repo RepoID
	// Service is "git-upload-pack" or "git-receive-pack".
	Service string
	// Protocol is the client's Git-Protocol header.
	Protocol  string
	ActorULID string
	// ActorAgent is set when ActorULID authenticated with an agent's
	// token (gs login --agent): the patchsets the push allocates are
	// recorded as pushed by an agent (store.Patchset.PushedByAgent).
	ActorAgent bool
	// ActorToken is the id of the scoped token ActorULID authenticated
	// with (docs/design/2026-12-24-scoped-tokens.md), "" for any other
	// credential. Pre-receive holds the push to the token's branches
	// (PushAuthorization.TokenID). It reaches the hooks only through the
	// environment the transport sets, never from anything the client sends.
	ActorToken string
}

// ReceivePackRequest is a push. MaxPackBytes caps the incoming pack: the
// app sets it from the plan and the repo sizes the git side reported, and
// shrinks it to a delete-only allowance for a repo over its cap.
type ReceivePackRequest struct {
	TransportRequest
	MaxPackBytes int64
}

// PushResult is an accepted push.
type PushResult struct {
	Moves        []BranchMove
	Patchsets    []PatchsetAllocated
	StackChanged bool
}

// PatchsetAllocated is a patchset a push created.
type PatchsetAllocated struct {
	ReviewID string
	Num      int
	// Kind is initial, fast_forward, rebase or force_push.
	Kind string
}
