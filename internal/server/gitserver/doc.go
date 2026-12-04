// Package gitserver is the boundary between the app (pages, API, accounts,
// billing, GitHub projections) and the git side that owns repos on disk
// (issue #303, docs/design/2026-09-30-scale-out.md).
//
// Calls run in-process today. Wave 3 puts the same interfaces on the
// network, so everything that crosses obeys one rule in both directions:
// plain data only. No file paths, *exec.Cmd, go-git types or Go closures.
// Repos are named by a RepoID, never a path: the repo's stable id (#304),
// which alone places it, plus its current name for records and logs. File, pack and diff
// bodies cross as streams (io.Reader / io.Writer).
//
// Two directions:
//
//   - Operations (app to git side) are user-level actions grouped by area:
//     Reads, History, Diffs, Search, Reviews, Land, Transport, Lifecycle,
//     Settings and GitHub. They never expose raw git commands, ref names
//     or a lock; the git side takes its own per-repo lock inside each
//     operation.
//   - Callbacks (git side to app) are the narrow questions the git side
//     asks mid-operation (may this push land, may this land plan proceed,
//     who is this user, which credentials mirror this repo) plus Publish
//     for the events that replace today's direct post-push and post-land
//     calls.
//
// Record types reuse the git side's existing plain-data structs
// (store.Review, manifest.Manifest, projection.Comment, codesearch.Result)
// rather than copying them here.
//
// Every interface has its in-process implementation in package
// gitserver/local, and app code reaches repos through nothing else: `mage
// lint` refuses a repo path, lock or git command in app code
// (.golangci.yml).
package gitserver
