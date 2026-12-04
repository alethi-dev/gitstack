package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// onCore runs the rest of t under a storage core of its own, as the
// server runs: repolock's backend for the git side's operations. The
// package wires its review data straight to reviewdb, which keys a repo's
// rows by its id as the server does, so it needs no reviewdbtest.KeyByID.
// The package's tests never run in parallel (Core.Use swaps a
// process-wide backend).
func onCore(t *testing.T) *repocachetest.Core {
	t.Helper()
	core := repocachetest.New(t, repocachetest.Options{})
	core.Use(t)
	return core
}

// storeOnCore copies the repo at bare (<root>/.../<id>.git), built with
// plain git, into the truth under core.
func storeOnCore(t *testing.T, core *repocachetest.Core, bare string) {
	t.Helper()
	core.Store(t, strings.TrimSuffix(filepath.Base(bare), ".git"), bare)
}
