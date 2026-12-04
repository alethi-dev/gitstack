//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// Review data in Postgres (docs/design/2026-10-20-review-data-in-postgres.md):
// Postgres is required for local runs, so every sandbox keeps its review
// data in the database named by its port on gitstack-pg
// (GITSTACK_DATABASE_URL), the one the storage core uses too. `mage
// sandbox up` and `reload` start
// gitstack-pg if it is down, create the database, and write these lines
// into sandbox.env; `destroy` and `reset` drop the database.

// reviewDataEnvMarker heads the review data lines in sandbox.env.
const reviewDataEnvMarker = "# review data in Postgres (every sandbox, on its own database on gitstack-pg)"

// reviewDataEnvKeys are the sandbox.env lines the review data block owns:
// the database URL.
var reviewDataEnvKeys = []string{"GITSTACK_DATABASE_URL"}

// sandboxReviewDataEnv is the review data block's lines.
func sandboxReviewDataEnv(p Profile) [][2]string {
	return [][2]string{
		{"GITSTACK_DATABASE_URL", sandboxStorageURL(p)},
	}
}

// sandboxReviewDataOn reports whether sandbox.env holds the review data
// block: the sandbox has its review database.
func sandboxReviewDataOn(p Profile) bool {
	b, err := os.ReadFile(p.EnvFile)
	return err == nil && strings.Contains(string(b), reviewDataEnvMarker+"\n")
}

// sandboxReviewDataCurrent reports whether sandbox.env holds the review
// data lines as sandboxReviewDataEnv writes them.
func sandboxReviewDataCurrent(p Profile) bool {
	if !sandboxReviewDataOn(p) {
		return false
	}
	for _, kv := range sandboxReviewDataEnv(p) {
		if v, err := readEnvValue(p.EnvFile, kv[0]); err != nil || v != kv[1] {
			return false
		}
	}
	return true
}

// applySandboxReviewData makes sure gitstack-pg is up and holds the
// sandbox's database, and writes the review data lines into sandbox.env.
// Run before the server starts.
func applySandboxReviewData(ctx context.Context, p Profile) error {
	if err := dbUp(ctx); err != nil {
		return err
	}
	if err := ensureSandboxDB(ctx, p); err != nil {
		return err
	}
	if sandboxReviewDataCurrent(p) {
		return nil
	}
	if err := setEnvBlock(p.EnvFile, reviewDataEnvMarker, reviewDataEnvKeys, sandboxReviewDataEnv(p)); err != nil {
		return err
	}
	fmt.Printf("sandbox: review data in Postgres (database %s on %s)\n", sandboxStorageDB(p), dbContainer)
	return nil
}
