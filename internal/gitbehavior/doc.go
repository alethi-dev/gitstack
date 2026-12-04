// Package gitbehavior holds probes of git's own behavior that the cloud
// storage design (docs/design/2026-10-17-cloud-storage.md) depends on: what
// the reference-transaction hook sees from gc, pack-refs, deletes, forced
// updates, symrefs, receive-pack and rebase, and what rev-list and
// update-ref --stdin accept.
//
// The package is tests only. Each probe runs real git in a throwaway repo
// and pins what production's git does: the Debian bookworm package the
// Dockerfile pins (ARG GIT_VERSION, git 2.39.5). CI runs the probes on
// exactly that package (.github/git-probes.sh), so a git upgrade that
// changes an assumption fails here instead of in production. Elsewhere they
// run on any 2.39 git and skip on other releases.
package gitbehavior
