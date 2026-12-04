package httpapi

import (
	"context"
	"net/http"
	"time"

	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// Repo create/import admission (#199). Repo creation and GitHub import spawn
// git subprocesses entirely outside the smart-HTTP transport governor: create
// runs `git init --bare` plus mktree/commit-tree/update-ref when seeding, and
// a GitHub import runs a full `git clone --mirror` that can hold a core, pack
// memory, and network for minutes on a large repository. A signup surge is
// exactly a burst of first-repo creates and imports, so without a gate that
// load is bounded only by fork/exec and disk throughput and can push the host
// far past the envelope the transport path is carefully held to.
//
// The pool is deliberately separate from gitGov: a heavy import must not
// occupy a transport slot that clones and pushes are waiting on, and the
// transport's per-repo axis (hot public repo) does not translate to repos
// that do not exist yet. The caps mirror the transport governor's posture:
// they bound abuse and surges, not legitimate concurrency, sized for the
// same roughly 4-core / 8 GiB reference host
// (docs/operations/reverse-proxy.md).
const (
	// defaultCreateImportMaxProcesses caps concurrent create/import
	// operations process-wide. An import saturates a core (and the disk)
	// while clone --mirror packs and writes objects, so this is roughly
	// "how many cores may create/import consume".
	defaultCreateImportMaxProcesses = 4
	// defaultCreateImportMaxPerRepo bounds concurrent operations targeting
	// one namespace/name. Correctness against duplicates lives in the
	// registry (409 already_exists); this only keeps a retry storm on a
	// single name from wasting multiple full clones.
	defaultCreateImportMaxPerRepo = 2
	// defaultCreateImportMaxPerPrincipal keeps one user from consuming the
	// whole pool with a burst of creates or imports.
	defaultCreateImportMaxPerPrincipal = 2
	// defaultCreateImportMaxQueued bounds how many creates/imports may wait
	// for a slot before new arrivals are rejected outright.
	defaultCreateImportMaxQueued = 32
	// defaultCreateImportQueueWait is how long a queued create/import waits
	// for capacity before 503. Matches the transport governor: long enough
	// to absorb a burst, short enough that clients get a clear overload
	// signal instead of a hung request.
	defaultCreateImportQueueWait = 10 * time.Second
)

func defaultCreateImportLimits() gitLimits {
	return gitLimits{
		MaxProcesses:    defaultCreateImportMaxProcesses,
		MaxPerRepo:      defaultCreateImportMaxPerRepo,
		MaxPerPrincipal: defaultCreateImportMaxPerPrincipal,
		MaxQueued:       defaultCreateImportMaxQueued,
		QueueWait:       defaultCreateImportQueueWait,
	}
}

// createImportOverloadedMsg is the overload refusal for a create or import
// the pool turned away.
const createImportOverloadedMsg = "Too many repository creates or imports are in flight; retry shortly."

// admitCreateImport admits one repo create or GitHub import through the
// bounded create/import pool. On success the caller must invoke the returned
// release func when the git-subprocess work finishes (idempotent). On
// overload the refusal is the 503 envelope with Retry-After, so
// well-behaved clients back off. The creates run outside a handler of this
// package too (the web forms call them), so the refusal comes back instead
// of being written. Mirrors acquireGitSlot's contract on the transport path.
func (s *Server) admitCreateImport(ctx context.Context, ns, name, principal string) (func(), *uiserver.GitHubRepoError) {
	release, err := s.createImportGov.acquire(ctx, ns+"/"+name, principal)
	if err != nil {
		return nil, &uiserver.GitHubRepoError{
			Status: http.StatusServiceUnavailable, Code: "create_import_overloaded",
			Message: createImportOverloadedMsg, RetryAfter: "10",
		}
	}
	return release, nil
}
